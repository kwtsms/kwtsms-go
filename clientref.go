package kwtsms

import (
	"errors"
	"sync"
)

const (
	clientRefMaxLen     = 128
	clientRefMaxEntries = 1000
)

func isUnknownOutcome(err error) bool {
	var u *unknownOutcomeError
	return errors.As(err, &u)
}

// refStore remembers client references in this process only. The zero value is ready.
type refStore struct {
	mu    sync.Mutex
	m     map[string]*SendResult // nil value: the first send is still running
	order []string               // oldest first
}

// begin claims ref. A non-nil result is to be handed back and nothing sent.
func (s *refStore) begin(ref string) *SendResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, ok := s.m[ref]
	if !ok {
		if s.m == nil {
			s.m = make(map[string]*SendResult)
		}
		s.m[ref] = nil
		s.order = append(s.order, ref)
		if len(s.order) > clientRefMaxEntries {
			delete(s.m, s.order[0])
			s.order = s.order[1:]
		}
		return nil
	}
	if stored == nil {
		return &SendResult{
			Result:      "ERROR",
			Code:        "SEND_IN_PROGRESS",
			Description: "A send with this clientRef is still running. Nothing was sent.",
			Action:      APIErrors["SEND_IN_PROGRESS"],
		}
	}
	out := *stored
	if out.Result == "OK" {
		out.AlreadySent = true
		out.Note = "Already sent with this clientRef. Nothing was sent again."
	}
	return &out
}

// end keeps an OK or unknown result for ref and frees it after any other outcome.
func (s *refStore) end(ref string, result *SendResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.m[ref]; !ok {
		return
	}
	if result != nil && (result.Result == "OK" || result.Code == "UNKNOWN_OUTCOME") {
		kept := *result
		s.m[ref] = &kept
		return
	}
	delete(s.m, ref)
	for i, r := range s.order {
		if r == ref {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
}
