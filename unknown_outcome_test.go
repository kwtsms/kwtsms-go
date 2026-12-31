package kwtsms

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const sampleNumber = "96550000001"

// redirect keeps the request context, so the connection trace works as it does in production.
type redirect struct {
	base http.RoundTripper
	host string
}

func (t redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.URL.Scheme, r.URL.Host, r.Host = "http", t.host, t.host
	return t.base.RoundTrip(r)
}

func clientFor(t *testing.T, h http.HandlerFunc) *KwtSMS {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	base := &http.Transport{}
	t.Cleanup(base.CloseIdleConnections)
	hc := &http.Client{Timeout: 300 * time.Millisecond, Transport: redirect{base, s.Listener.Addr().String()}}
	c, err := New("u", "p", WithTestMode(true), WithHTTPClient(hc))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// hangUp reads the request, writes raw bytes and closes the connection.
func hangUp(raw string, reset bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		if tcp, ok := conn.(*net.TCPConn); ok && reset {
			_ = tcp.SetLinger(0)
		}
		_, _ = io.WriteString(conn, raw)
		_ = conn.Close()
	}
}

const okBody = `{"result":"OK","msg-id":"abc","numbers":1,"points-charged":1,"balance-after":9}`

func TestUnknownOutcomeCases(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"read timeout":       func(w http.ResponseWriter, r *http.Request) { time.Sleep(600 * time.Millisecond) },
		"closed":             hangUp("", false),
		"reset":              hangUp("", true),
		"closed mid body":    hangUp("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n{\"res", false),
		"500 html":           reply(500, "<html>"),
		"503 json no result": reply(503, `{"message":"busy"}`),
		"502 error no code":  reply(502, `{"result":"ERROR"}`),
		"empty":              reply(200, ""),
		"non-JSON":           reply(200, "OK"),
		"null":               reply(200, "null"),
		"array":              reply(200, "[]"),
		"result-less":        reply(200, `{}`),
		"403 non-JSON":       reply(403, "Forbidden"),
		"temporary redirect": reply(307, ""),
	}
	for name, h := range cases {
		r, err := clientFor(t, h).Send(sampleNumber, "hi", "")
		if err != nil || r.Result != "ERROR" || r.Code != "UNKNOWN_OUTCOME" ||
			r.Action != APIErrors["UNKNOWN_OUTCOME"] || r.Description == "" {
			t.Errorf("%s: %+v %v", name, r, err)
		}
	}
}

func TestNeverSentStaysNetwork(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := closed.Addr().String()
	_ = closed.Close()
	plain := httptest.NewServer(reply(200, okBody))
	defer plain.Close()

	dialFail := func(e error) http.RoundTripper {
		return &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, e }}
	}
	slowDial := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	cases := map[string]http.RoundTripper{
		"refused":         redirect{&http.Transport{}, refused},
		"DNS":             redirect{dialFail(&net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host"}}), "x.invalid"},
		"connect timeout": redirect{slowDial, refused},
		// https against a plain server: the handshake fails.
		"TLS": tlsTo{plain.Listener.Addr().String()},
		// A transport that drops the context still reports a dial error.
		"untraced dial": &rewriteTransport{base: &http.Transport{}, fromURL: baseURL, toURL: "http://" + refused + "/"},
	}
	for name, rt := range cases {
		c, _ := New("u", "p", WithHTTPClient(&http.Client{Timeout: 300 * time.Millisecond, Transport: rt}))
		r, _ := c.SendWithRef(sampleNumber, "hi", "", "ref")
		if r.Code != "NETWORK" || !strings.HasPrefix(r.Description, "network error: ") {
			t.Errorf("%s: %+v", name, r)
		}
		if again, _ := c.SendWithRef(sampleNumber, "hi", "", "ref"); again.Code != "NETWORK" {
			t.Errorf("%s: reference not freed: %+v", name, again)
		}
	}
}

type tlsTo struct{ host string }

func (t tlsTo) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.URL.Host, r.Host = t.host, t.host
	return (&http.Transport{}).RoundTrip(r)
}

func TestAPIErrorStaysAndOtherCallsUnchanged(t *testing.T) {
	for _, status := range []int{200, 403, 500} {
		r, _ := clientFor(t, reply(status, `{"result":"ERROR","code":"ERR003","description":"bad"}`)).Send(sampleNumber, "hi", "")
		if r.Code != "ERR003" || r.Result != "ERROR" || r.Action != APIErrors["ERR003"] {
			t.Errorf("%d: %+v", status, r)
		}
	}
	c := clientFor(t, reply(500, "<html>"))
	for name, m := range map[string]map[string]any{"status": c.Status("1"), "dlr": c.DLR("1"), "senderid": c.SenderIDs(), "coverage": c.Coverage()} {
		if m["code"] != "NETWORK" {
			t.Errorf("%s: %v", name, m)
		}
	}
}

// A dropped kept-alive connection must not make the transport post the message twice.
func TestSendNotResent(t *testing.T) {
	var hits int32
	drop := hangUp("", false)
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 1 {
			reply(200, okBody)(w, r)
			return
		}
		drop(w, r)
	})
	if r, _ := c.Send(sampleNumber, "hi", ""); r.Result != "OK" {
		t.Fatalf("%+v", r)
	}
	if r, _ := c.Send(sampleNumber, "hi", ""); r.Code != "UNKNOWN_OUTCOME" {
		t.Fatalf("%+v", r)
	}
	if n := atomic.LoadInt32(&hits); n != 2 {
		t.Fatalf("server saw %d requests", n)
	}
}

func TestClientRef(t *testing.T) {
	var hits int32
	var body atomic.Value
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	mode := "ok"
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body.Store(string(b))
		atomic.AddInt32(&hits, 1)
		switch mode {
		case "block":
			started <- struct{}{}
			<-release
			_, _ = io.WriteString(w, okBody)
		case "lost":
			w.WriteHeader(502)
		case "err":
			_, _ = io.WriteString(w, `{"result":"ERROR","code":"ERR010"}`)
		default:
			_, _ = io.WriteString(w, okBody)
		}
	})
	c.httpClient.Timeout = 5 * time.Second
	send := func(ref string) *SendResult {
		r, err := c.SendWithRef(sampleNumber, "hi", "", ref)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	for _, ref := range []string{"", strings.Repeat("x", 129)} {
		if r := send(ref); r.Code != "ERR_INVALID_INPUT" {
			t.Errorf("bad ref: %+v", r)
		}
	}
	many := strings.Join(sampleNumbers(501), ",")
	if r, _ := c.SendWithRef(many, "hi", "", "big"); r.Code != "ERR_INVALID_INPUT" {
		t.Errorf("501 numbers: %+v", r)
	}
	if hits != 0 {
		t.Fatalf("refused calls sent %d requests", hits)
	}

	first := send(strings.Repeat("x", 128))
	again := send(strings.Repeat("x", 128))
	if first.Result != "OK" || first.AlreadySent || !again.AlreadySent || again.MsgID != "abc" || again.Note == "" || hits != 1 {
		t.Fatalf("%+v %+v %d", first, again, hits)
	}
	if strings.Contains(body.Load().(string), "xxxx") || strings.Contains(strings.ToLower(body.Load().(string)), "ref") {
		t.Errorf("reference sent to the API: %s", body.Load())
	}

	mode = "lost"
	send("lost")
	mode = "ok"
	if r := send("lost"); r.Code != "UNKNOWN_OUTCOME" || r.AlreadySent || hits != 2 {
		t.Fatalf("%+v %d", r, hits)
	}

	mode = "err"
	send("err")
	mode = "ok"
	if r := send("err"); r.Result != "OK" || r.AlreadySent || hits != 4 {
		t.Fatalf("%+v %d", r, hits)
	}

	mode = "block"
	done := make(chan *SendResult)
	go func() { r, _ := c.SendWithRef(sampleNumber, "hi", "", "slow"); done <- r }()
	<-started
	if r := send("slow"); r.Code != "SEND_IN_PROGRESS" {
		t.Errorf("%+v", r)
	}
	close(release)
	if r := <-done; r.Result != "OK" || hits != 5 {
		t.Errorf("%+v %d", r, hits)
	}
}

func TestClientRefKeepsLast1000(t *testing.T) {
	var s refStore
	for i := 0; i <= clientRefMaxEntries; i++ {
		ref := strings.Repeat("a", 1+i/100) + string(rune('0'+i%10)) + string(rune('0'+i/10%10))
		if s.begin(ref, [32]byte{}) != nil {
			t.Fatal("duplicate test ref")
		}
		s.end(ref, &SendResult{Result: "OK"})
	}
	if len(s.m) != clientRefMaxEntries || len(s.order) != clientRefMaxEntries || s.m["a00"] != nil {
		t.Fatal(len(s.m), len(s.order))
	}
}

func sampleNumbers(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "9655" + string([]byte{'0' + byte(i/1000%10), '0' + byte(i/100%10), '0' + byte(i/10%10), '0' + byte(i%10)}) + "001"
	}
	return out
}

func TestBulkLostBatch(t *testing.T) {
	var hits int32
	lost := hangUp("", false)
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&hits, 1) == 2 {
			lost(w, r)
			return
		}
		reply(200, okBody)(w, r)
	})
	r, err := c.SendMulti(sampleNumbers(1050), "hi", "")
	if err != nil || r.Result != "PARTIAL" || hits != 3 || len(r.Errors) != 1 ||
		r.Errors[0].Batch != 2 || r.Errors[0].Code != "UNKNOWN_OUTCOME" || r.Code != "" {
		t.Fatalf("%+v %v %d", r, err, hits)
	}
}

func TestBulkNothingAccepted(t *testing.T) {
	var hits int32
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		// Batch 1 is refused by the API, batch 2 is lost.
		if atomic.AddInt32(&hits, 1) == 1 {
			reply(200, `{"result":"ERROR","code":"ERR010"}`)(w, r)
			return
		}
		reply(502, "")(w, r)
	})
	r, err := c.SendMulti(sampleNumbers(1050), "hi", "")
	if err != nil || r.Result != "ERROR" || r.Code != "UNKNOWN_OUTCOME" || r.Description == "" ||
		r.Action != APIErrors["UNKNOWN_OUTCOME"] || len(r.Errors) != 3 {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestClientRefOtherContent(t *testing.T) {
	var hits int32
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if atomic.AddInt32(&hits, 1) == 2 {
			started <- struct{}{}
			<-release
		}
		_, _ = io.WriteString(w, okBody)
	})
	c.httpClient.Timeout = 5 * time.Second
	const other = "96550000002"
	reused := func(mobile, message, sender, ref string) {
		t.Helper()
		r, err := c.SendWithRef(mobile, message, sender, ref)
		if err != nil || r.Result != "ERROR" || r.Code != "REFERENCE_REUSED" ||
			r.Description != "This client reference was already used for a different message." ||
			r.Action != "Use a new reference for each new message." {
			t.Errorf("%+v %v", r, err)
		}
	}

	_, _ = c.SendWithRef(sampleNumber+","+other, "hi", "", "done")
	reused(sampleNumber+","+other, "other code", "", "done")
	reused(sampleNumber, "hi", "", "done")
	reused(sampleNumber+","+other, "hi", "OTHER", "done")
	c.testMode = false
	reused(sampleNumber+","+other, "hi", "", "done")
	c.testMode = true
	// Order and duplicates of the numbers do not matter.
	if r, _ := c.SendWithRef(other+",+"+sampleNumber+","+other, "hi", "", "done"); !r.AlreadySent {
		t.Errorf("%+v", r)
	}

	done := make(chan *SendResult)
	go func() { r, _ := c.SendWithRef(sampleNumber, "hi", "", "slow"); done <- r }()
	<-started
	reused(sampleNumber, "other", "", "slow")
	close(release)
	if r := <-done; r.Result != "OK" || atomic.LoadInt32(&hits) != 2 {
		t.Errorf("%+v %d", r, hits)
	}
}

func TestClientRefLimitKeepsRunning(t *testing.T) {
	var s refStore
	var h [32]byte
	ok := &SendResult{Result: "OK"}
	s.begin("slow", h)
	for i := 0; i < clientRefMaxEntries+5; i++ {
		ref := fmt.Sprint("n", i)
		s.begin(ref, h)
		s.end(ref, ok)
	}
	if r := s.begin("slow", h); r == nil || r.Code != "SEND_IN_PROGRESS" {
		t.Fatalf("running reference dropped: %+v", r)
	}
	if len(s.m) != clientRefMaxEntries || len(s.order) != clientRefMaxEntries {
		t.Fatal(len(s.m), len(s.order))
	}
}

func TestClientRefGrowsWhenNothingFinished(t *testing.T) {
	var s refStore
	var h [32]byte
	for i := 0; i < clientRefMaxEntries+2; i++ {
		s.begin(fmt.Sprint("p", i), h)
	}
	if r := s.begin("p0", h); r == nil || r.Code != "SEND_IN_PROGRESS" {
		t.Fatalf("running reference dropped: %+v", r)
	}
}

func TestSendRedirectNotFollowed(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		var hits int32
		h := func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if atomic.AddInt32(&hits, 1) == 1 {
				w.Header().Set("Location", "/again/")
				w.WriteHeader(status)
				return
			}
			_, _ = io.WriteString(w, okBody)
		}
		c := clientFor(t, h)
		var theirs int32
		c.httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
			atomic.AddInt32(&theirs, 1)
			return nil
		}
		r, _ := c.Send(sampleNumber, "hi", "")
		if r.Code != "UNKNOWN_OUTCOME" || atomic.LoadInt32(&hits) != 1 {
			t.Errorf("%d: %+v hits=%d", status, r, hits)
		}
		if c.httpClient.CheckRedirect == nil || theirs != 0 {
			t.Errorf("%d: caller's client was changed or its redirect func ran", status)
		}
		_ = c.httpClient.CheckRedirect(nil, nil)
		if theirs != 1 {
			t.Errorf("%d: caller's CheckRedirect was replaced", status)
		}

		// The built-in client must not follow either.
		atomic.StoreInt32(&hits, 0)
		was := httpClient.Transport
		httpClient.Transport = c.httpClient.Transport
		c.httpClient = nil
		r, _ = c.Send(sampleNumber, "hi", "")
		httpClient.Transport = was
		if r.Code != "UNKNOWN_OUTCOME" || atomic.LoadInt32(&hits) != 1 || httpClient.CheckRedirect != nil {
			t.Errorf("%d default client: %+v hits=%d", status, r, hits)
		}
	}
}

type panicTransport struct{ calls *int32 }

func (t panicTransport) RoundTrip(*http.Request) (*http.Response, error) {
	atomic.AddInt32(t.calls, 1)
	panic("boom")
}

func TestClientRefKeptAfterPanic(t *testing.T) {
	var calls int32
	c, err := New("u", "p", WithHTTPClient(&http.Client{Transport: panicTransport{&calls}}))
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if p := recover(); p != "boom" {
				t.Errorf("panic did not reach the caller: %v", p)
			}
		}()
		_, _ = c.SendWithRef(sampleNumber, "hi", "", "ref")
	}()
	r, err := c.SendWithRef(sampleNumber, "hi", "", "ref")
	if err != nil || r.Code != "UNKNOWN_OUTCOME" || r.Action != APIErrors["UNKNOWN_OUTCOME"] || calls != 1 {
		t.Fatalf("%+v %v calls=%d", r, err, calls)
	}
}

func TestSendRepliesThatAreNoVerdict(t *testing.T) {
	cases := []struct {
		status int
		body   string
	}{
		{300, `{"result":"ERROR","code":"ERR010","description":"x"}`},
		{307, `{"result":"ERROR","code":"ERR010","description":"x"}`},
		{307, `{"result":"OK","msg-id":"m1","numbers":1,"points-charged":1,"balance-after":9}`},
		{200, `{"result":null,"code":"ERR010"}`},
		{500, `{"result":null,"code":"ERR010"}`},
		{200, `{"result":null}`},
		{500, `{"result":"OK","msg-id":"m1","numbers":1,"points-charged":1,"balance-after":9}`},
		{503, `{"result":"ERROR","code":"X1"}`},
	}
	for _, c := range cases {
		r, err := clientFor(t, reply(c.status, c.body)).Send(sampleNumber, "hi", "")
		if err != nil || r.Code != "UNKNOWN_OUTCOME" {
			t.Errorf("%d %s: %+v %v", c.status, c.body, r, err)
		}
	}
}
