package kwtsms

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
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
	m     map[string]*refEntry
	order []string // oldest first
}

type refEntry struct {
	content [sha256.Size]byte
	result  *SendResult // nil: the first send is still running
}

// contentHash fingerprints what a send would deliver; number order does not matter
// (numbers arrive without duplicates).
func contentHash(numbers []string, message, sender, test string) [sha256.Size]byte {
	sorted := append([]string(nil), numbers...)
	sort.Strings(sorted)
	return sha256.Sum256([]byte(fmt.Sprintf("%q %q %q %q", sorted, message, sender, test)))
}

// begin claims ref. A non-nil result is to be handed back and nothing sent.
func (s *refStore) begin(ref string, content [sha256.Size]byte) *SendResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, ok := s.m[ref]
	if !ok {
		if s.m == nil {
			s.m = make(map[string]*refEntry)
		}
		s.m[ref] = &refEntry{content: content}
		s.order = append(s.order, ref)
		// Drop the oldest finished ones only: a running send must keep its reference.
		for i := 0; len(s.order) > clientRefMaxEntries && i < len(s.order); {
			if s.m[s.order[i]].result == nil {
				i++
				continue
			}
			delete(s.m, s.order[i])
			s.order = append(s.order[:i], s.order[i+1:]...)
		}
		return nil
	}
	if stored.content != content {
		return &SendResult{
			Result:      "ERROR",
			Code:        "REFERENCE_REUSED",
			Description: "This client reference was already used for a different message.",
			Action:      APIErrors["REFERENCE_REUSED"],
		}
	}
	if stored.result == nil {
		return &SendResult{
			Result:      "ERROR",
			Code:        "SEND_IN_PROGRESS",
			Description: "A send with this clientRef is still running. Nothing was sent.",
			Action:      APIErrors["SEND_IN_PROGRESS"],
		}
	}
	out := *stored.result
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
	entry, ok := s.m[ref]
	if !ok {
		return
	}
	if result != nil && (result.Result == "OK" || result.Code == "UNKNOWN_OUTCOME") {
		kept := *result
		entry.result = &kept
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
