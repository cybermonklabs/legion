package api

import (
	"net/http"
)

func init() {
	declareCapabilityJudge("POST /api/v2/atcall/nil-paired", (*server).judgeNilPaired)
	declareCapabilityJudge("POST /api/v2/atcall/two-unpaired", (*server).judgeTwoUnpaired)
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/nil-paired", Handler: s.handleNilPaired, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/two-unpaired", Handler: s.handleTwoUnpaired, Versions: onlyV2}
})

type namedInput struct{ named *string }

func namedOf(text string) namedInput {
	if text == "" {
		return namedInput{}
	}
	return namedInput{named: &text}
}

// handleNilPaired hands the ask on where the body names a person, and stamps it otherwise, as
// editAskV2 does.
// corpus+: atcall/admitted-a-nil-test-pairs-the-judges
func (s *server) handleNilPaired(w http.ResponseWriter, r *http.Request) {
	input := namedOf(r.Method)
	switch {
	case input.named != nil:
		s.writeEach(w, r, store.Hold(*input.named))
	default:
		s.writeEach(w, r, store.Stamp(r.URL.Path))
	}
}

// judgeNilPaired returns the hand-on judge's error where the body names a person, as judgeAskEdit
// does, and the plain judge otherwise.
// corpus: atcall/admitted-a-nil-test-pairs-the-judges
func (s *server) judgeNilPaired(input string) (*ruleAtCall, error) {
	body := namedOf(input)
	if body.named != nil {
		return nil, s.judgeNilPairedNamed(*body.named)
	}
	return s.judgeNilPairedPlain(input)
}

// corpus+: atcall/admitted-a-nil-test-pairs-the-judges
func (s *server) judgeNilPairedNamed(named string) error {
	return store.Hold(named)
}

// corpus+: atcall/admitted-a-nil-test-pairs-the-judges
func (s *server) judgeNilPairedPlain(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

// handleTwoUnpaired stamps the ask.
// corpus+: atcall/a-declared-judge-calls-two-judges-unpaired
func (s *server) handleTwoUnpaired(w http.ResponseWriter, r *http.Request) {
	s.writeEach(w, r, store.Stamp(r.URL.Path))
}

// judgeTwoUnpaired runs one judge for its error and returns the other, in no branch the census
// pairs with the write.
// corpus: atcall/a-declared-judge-calls-two-judges-unpaired
func (s *server) judgeTwoUnpaired(input string) (*ruleAtCall, error) {
	if held, err := s.judgeTwoUnpairedFirst(input); held != nil || err != nil {
		return held, err
	}
	return s.judgeTwoUnpairedSecond(input)
}

// corpus+: atcall/a-declared-judge-calls-two-judges-unpaired
func (s *server) judgeTwoUnpairedFirst(input string) (*ruleAtCall, error) {
	return nil, nil
}

// corpus+: atcall/a-declared-judge-calls-two-judges-unpaired
func (s *server) judgeTwoUnpairedSecond(input string) (*ruleAtCall, error) {
	return stampAtCall()
}
