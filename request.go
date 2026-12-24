package kwtsms

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"time"
)

const baseURL = "https://www.kwtsms.com/API/"

var httpClient = &http.Client{
	Timeout: 15 * time.Second,
}

// BuildUserAgent returns the User-Agent "[app token ]kwtsms-go/<Version>". The app token is caller input:
// anything outside printable ASCII is removed (CR/LF would split the header), whitespace runs become '-',
// leading/trailing '-' are trimmed, and it is cut to 64 characters. Empty means the library token only.
// added so kwtSMS can count accounts per integration.
func BuildUserAgent(appName string) string {
	var b strings.Builder
	for _, r := range appName {
		if r >= 0x20 && r <= 0x7e {
			b.WriteRune(r)
		}
	}
	app := strings.Trim(strings.Join(strings.Fields(b.String()), "-"), "-")
	if len(app) > 64 {
		app = app[:64]
	}
	lib := "kwtsms-go/" + Version
	if app == "" {
		return lib
	}
	return app + " " + lib
}

// UserAgent returns the User-Agent this client sends on every API call.
// added for per-integration counts.
func (c *KwtSMS) UserAgent() string {
	if c.userAgent == "" {
		return BuildUserAgent("")
	}
	return c.userAgent
}

// unknownOutcomeError marks a send that failed after it may have reached kwtSMS.
type unknownOutcomeError struct{ err error }

func (e *unknownOutcomeError) Error() string { return e.err.Error() }
func (e *unknownOutcomeError) Unwrap() error { return e.err }

// outcomeError marks err as unknown for the send call; other calls keep the plain error.
func outcomeError(endpoint string, err error) error {
	if endpoint == "send" {
		return &unknownOutcomeError{err}
	}
	return err
}

// connTrace records how far a request got, to tell a failed connection from a lost answer.
type connTrace struct{ wanted, got int32 }

func (t *connTrace) attach(req *http.Request) *http.Request {
	return req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GetConn: func(string) { atomic.StoreInt32(&t.wanted, 1) },
		GotConn: func(httptrace.GotConnInfo) { atomic.StoreInt32(&t.got, 1) },
	}))
}

// neverSent is true only when the request cannot have left: no connection was ever obtained.
func (t *connTrace) neverSent(err error) bool {
	if atomic.LoadInt32(&t.got) == 1 {
		return false
	}
	if atomic.LoadInt32(&t.wanted) == 1 {
		return true
	}
	// A custom transport may not report to the trace; a dial error is still certain.
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// request POSTs JSON to a kwtSMS API endpoint and returns the parsed response.
// It reads 4xx/5xx response bodies (kwtSMS returns JSON error details in 403s).
// Logs every call to logFile if provided. Password is always masked in logs.
func (c *KwtSMS) request(endpoint string, payload map[string]any) (map[string]any, error) {
	url := baseURL + endpoint + "/"

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	entry := logEntry{
		Endpoint: endpoint,
		Request:  maskPassword(payload),
	}

	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		entry.Error = err.Error()
		writeLog(c.logFile, entry)
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	// kwtsms-go/<Version>, app token first when given.
	req.Header.Set("User-Agent", c.UserAgent())

	hc := httpClient
	if c.httpClient != nil {
		hc = c.httpClient
	}
	if endpoint == "send" {
		// A followed 307/308 would POST the message again. Copy: the caller's client stays as it is.
		noRedirect := *hc
		noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		hc = &noRedirect
	}

	var trace connTrace
	resp, err := hc.Do(trace.attach(req))
	if err != nil {
		entry.Error = fmt.Sprintf("Network error: %v", err)
		writeLog(c.logFile, entry)
		netErr := fmt.Errorf("network error: %w", err)
		if trace.neverSent(err) {
			return nil, netErr
		}
		return nil, outcomeError(endpoint, netErr)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		entry.Error = fmt.Sprintf("Failed to read response: %v", err)
		writeLog(c.logFile, entry)
		return nil, outcomeError(endpoint, fmt.Errorf("failed to read response: %w", err))
	}

	if endpoint == "send" && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		entry.Error = fmt.Sprintf("Redirect not followed (HTTP %d)", resp.StatusCode)
		writeLog(c.logFile, entry)
		return nil, outcomeError(endpoint, fmt.Errorf("redirect not followed (HTTP %d)", resp.StatusCode))
	}

	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		entry.Error = fmt.Sprintf("Invalid JSON response: %v", err)
		writeLog(c.logFile, entry)
		return nil, outcomeError(endpoint, fmt.Errorf("invalid JSON response (HTTP %d): %w", resp.StatusCode, err))
	}

	entry.Response = data
	result, _ := data["result"].(string)
	entry.OK = result == "OK"
	writeLog(c.logFile, entry)

	code, _ := data["code"].(string)
	// A null result, or OK from a server error, is no verdict on a send.
	raw2, present := data["result"]
	if endpoint == "send" && ((present && raw2 == nil) || (resp.StatusCode >= 500 && result == "OK")) {
		return nil, outcomeError(endpoint, fmt.Errorf("no clear result in response (HTTP %d)", resp.StatusCode))
	}

	// A send answer that says neither OK nor why it failed tells nothing about the message.
	if endpoint == "send" && result != "OK" && !strings.HasPrefix(code, "ERR") {
		if result != "ERROR" || resp.StatusCode >= 500 {
			return nil, outcomeError(endpoint, fmt.Errorf("no result in response (HTTP %d)", resp.StatusCode))
		}
	}
	if endpoint == "send" && result != "OK" && data != nil {
		data["result"] = "ERROR"
	}

	// prefer *-exact credit fields
	preferExactCredits(data)

	return data, nil
}

// preferExactCredits sets each plain credit key to its *-exact value when that
// is present and numeric; the *-exact keys stay. Answers without them are unchanged.
// prefer *-exact credit fields
func preferExactCredits(data map[string]any) {
	for _, k := range []string{"available", "purchased", "points-charged", "balance-after"} {
		switch data[k+"-exact"].(type) {
		case float64, float32, int, int64, json.Number:
			data[k] = data[k+"-exact"]
		}
	}
}
