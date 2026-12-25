package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func (s *server) handleLayered(w http.ResponseWriter, r *http.Request) {
	if err := refuseLayeredWrite(r.Method); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeLayered(step ruleStep) (*ruleAtCall, error) {
	if err := refuseLayeredWrite(step.input); err != nil {
		return nil, err
	}
	return nil, nil
}

func refuseLayeredWrite(state string) error {
	if state == "settled" {
		return errorf(apicode.PreconditionFailed, "the write is settled")
	}
	return nil
}
