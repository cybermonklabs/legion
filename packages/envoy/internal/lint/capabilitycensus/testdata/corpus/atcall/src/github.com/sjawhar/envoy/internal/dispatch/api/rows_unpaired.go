package api

import "net/http"

func init() {
	declareCapabilityJudge("POST /api/v2/atcall/changed-body", (*server).judgeChangedBody)
	declareCapabilityJudge("POST /api/v2/atcall/bound-answer", (*server).judgeBoundAnswer)
	declareCapabilityJudge("POST /api/v2/atcall/third-judge", (*server).judgeThirdJudge)
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/changed-body", Handler: s.handleChangedBody, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/bound-answer", Handler: s.handleBoundAnswer, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/third-judge", Handler: s.handleThirdJudge, Versions: onlyV2}
})

// handleChangedBody tests a changed copy of the body, where its judge tests the body itself.
// corpus+: atcall/a-write-tests-a-changed-body
func (s *server) handleChangedBody(w http.ResponseWriter, r *http.Request) {
	body := branchedOf(r.Method)
	form := body
	form.close = !form.close
	if form.closing() {
		s.writeEach(w, r, store.Stamp(r.Method))
		return
	}
	s.writeEach(w, r, store.Stamp(r.URL.Path))
}

// corpus: atcall/a-write-tests-a-changed-body
func (s *server) judgeChangedBody(input string) (*ruleAtCall, error) {
	body := branchedOf(input)
	if body.closing() {
		return s.judgeChangedBodyClose(input)
	}
	return s.judgeChangedBodyPlain(input)
}

// corpus+: atcall/a-write-tests-a-changed-body
func (s *server) judgeChangedBodyClose(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

// corpus+: atcall/a-write-tests-a-changed-body
func (s *server) judgeChangedBodyPlain(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

// corpus+: atcall/a-judge-answer-bound-through-variables
func (s *server) handleBoundAnswer(w http.ResponseWriter, r *http.Request) {
	body := branchedOf(r.Method)
	if body.closing() {
		s.writeEach(w, r, store.Stamp(r.Method))
		return
	}
	s.writeEach(w, r, store.Stamp(r.URL.Path))
}

// judgeBoundAnswer returns its closing judge's answer through two variables.
// corpus: atcall/a-judge-answer-bound-through-variables
func (s *server) judgeBoundAnswer(input string) (*ruleAtCall, error) {
	body := branchedOf(input)
	if body.closing() {
		if found, err := s.judgeBoundAnswerClose(input); err != nil || found != nil {
			return found, err
		}
		return nil, nil
	}
	return s.judgeBoundAnswerPlain(input)
}

// corpus+: atcall/a-judge-answer-bound-through-variables
func (s *server) judgeBoundAnswerClose(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

// corpus+: atcall/a-judge-answer-bound-through-variables
func (s *server) judgeBoundAnswerPlain(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

// corpus+: atcall/a-third-judge-outside-the-paired-branches
func (s *server) handleThirdJudge(w http.ResponseWriter, r *http.Request) {
	body := branchedOf(r.Method)
	if body.closing() {
		s.writeEach(w, r, store.Stamp(r.Method))
		return
	}
	s.writeEach(w, r, store.Stamp(r.URL.Path))
}

// judgeThirdJudge runs a third judge before the two its branches return.
// corpus: atcall/a-third-judge-outside-the-paired-branches
func (s *server) judgeThirdJudge(input string) (*ruleAtCall, error) {
	if held, err := s.judgeThirdJudgeFirst(input); held != nil || err != nil {
		return held, err
	}
	body := branchedOf(input)
	if body.closing() {
		return s.judgeThirdJudgeClose(input)
	}
	return s.judgeThirdJudgePlain(input)
}

// corpus+: atcall/a-third-judge-outside-the-paired-branches
func (s *server) judgeThirdJudgeFirst(input string) (*ruleAtCall, error) {
	return nil, nil
}

// corpus+: atcall/a-third-judge-outside-the-paired-branches
func (s *server) judgeThirdJudgeClose(input string) (*ruleAtCall, error) {
	return stampAtCall()
}

// corpus+: atcall/a-third-judge-outside-the-paired-branches
func (s *server) judgeThirdJudgePlain(input string) (*ruleAtCall, error) {
	return stampAtCall()
}
