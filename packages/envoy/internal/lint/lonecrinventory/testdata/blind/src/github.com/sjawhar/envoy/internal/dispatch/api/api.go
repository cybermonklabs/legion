package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func bearerSessionActor(r *http.Request, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	if err := loneCRActorIDRefusal(supplied); err != nil {
		return model.Actor{}, err
	}
	return authenticated, nil
}

func (s *server) actingPerson(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	return model.Actor{}, loneCRActSessionRefusal(r.URL.Query().Get("session")) == nil
}

func actSessionFromBody(w http.ResponseWriter, r *http.Request, actor model.Actor, supplied *model.Actor) (model.Actor, bool) {
	return actor, loneCRActSessionRefusal(supplied.ID) == nil
}

func loneCRActorIDRefusal(supplied *model.Actor) error { return nil }

func loneCRActSessionRefusal(value string) error { return nil }

func loneCRInterruptTurnIDRefusal(turnID string) error { return nil }

type baseInput struct {
	Actor  *model.Actor `json:"actor"`
	TurnID string       `json:"turn_id"`
	Label  string       `json:"label"`
}

// postBase reaches each boundary and a refusal helper, and reads no label filter: a body member
// named label is none.
func (s *server) postBase(w http.ResponseWriter, r *http.Request) {
	var in baseInput
	bearerSessionActor(r, model.Actor{}, in.Actor)
	s.actingPerson(w, r)
	actSessionFromBody(w, r, model.Actor{}, in.Actor)
	_ = in.Label
	_ = loneCRInterruptTurnIDRefusal(in.TurnID)
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/base", Handler: (*server).postBase})
