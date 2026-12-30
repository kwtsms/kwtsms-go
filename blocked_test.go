package kwtsms

import (
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAllBlockedIsFinal(t *testing.T) {
	var hits int32
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(406)
		_, _ = io.WriteString(w, `{"result":"ERROR","code":"ERR038","description":"Blocked."}`)
	})
	r, err := c.SendWithRef(sampleNumber, "hi", "", "ref-1")
	if err != nil {
		t.Fatal(err)
	}
	want := "The number does not accept SMS from kwtSMS. Nothing was charged. Do not send to this number again."
	if r.Result != "ERROR" || r.Code != "ERR038" || r.Description != "Blocked." || r.Action != want {
		t.Fatalf("%+v", r)
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("server saw %d requests", n)
	}
	// The reference is free: other content with it is sent, not refused as reused.
	if r, _ = c.SendWithRef(sampleNumber, "other", "", "ref-1"); r.Code != "ERR038" || atomic.LoadInt32(&hits) != 2 {
		t.Fatalf("%+v", r)
	}
}

func TestBlockedNumbersOfOKAnswer(t *testing.T) {
	c := clientFor(t, reply(200, `{"result":"OK","msg-id":"abc","numbers":1,"points-charged":1,"balance-after":9,"blocked-numbers":["96550000002"],"new-field":{"a":1}}`))
	r, err := c.Send(sampleNumber+",96550000002", "hi", "")
	if err != nil {
		t.Fatal(err)
	}
	if r.Result != "OK" || r.MsgID != "abc" || !reflect.DeepEqual(r.BlockedNumbers, []string{"96550000002"}) {
		t.Fatalf("%+v", r)
	}
}

func TestNoBlockedNumbers(t *testing.T) {
	c := clientFor(t, reply(200, okBody))
	if r, _ := c.Send(sampleNumber, "hi", ""); r.Result != "OK" || r.BlockedNumbers != nil {
		t.Fatalf("%+v", r)
	}
}

func TestBlockedNumbersOfAllBatchesAreJoined(t *testing.T) {
	var hits int32
	c := clientFor(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := atomic.AddInt32(&hits, 1)
		_, _ = io.WriteString(w, `{"result":"OK","msg-id":"m","numbers":199,"points-charged":199,"balance-after":9,"blocked-numbers":["batch`+strconv.Itoa(int(n))+`"]}`)
	})
	numbers := make([]string, 201)
	for i := range numbers {
		numbers[i] = "96550000" + strconv.Itoa(100+i)
	}
	r, err := c.Send(strings.Join(numbers, ","), "hi", "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.BlockedNumbers, []string{"batch1", "batch2"}) {
		t.Fatalf("%+v", r.BlockedNumbers)
	}
}
