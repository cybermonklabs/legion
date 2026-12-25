package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// errStepSkipped is a judge's answer that its step judges nothing, which judgeStep tests for.
var errStepSkipped = errors.New("the step judges nothing")

func (s *server) handleStep(w http.ResponseWriter, r *http.Request) {
	if err := stepRefusal(r.Method); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeStepped(input string) (*ruleAtCall, error) {
	if err := stepRefusal(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// The judge carries it, and judgeStep drops the judge's error that errors.Is matches.
// corpus: judgecarry/judgestep-drops-judge
func stepRefusal(state string) error {
	if state == "claimed" {
		return errorf(apicode.IssueClaimed, "another session claimed the issue")
	}
	return nil
}
