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

// settingsWriter reads ?session for a writer without the person scope and hands bearerSessionActor
// the session it names where the route hands it no actor; the refusal it makes is no site of a
// route's own, and the actor it builds is no body's.
func (s *server) settingsWriter(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	session := r.URL.Query().Get("session")
	if loneCRActSessionRefusal(session) != nil {
		return model.Actor{}, false
	}
	if supplied == nil {
		supplied = &model.Actor{Kind: "session", ID: session}
	}
	actor, err := bearerSessionActor(r, model.Actor{}, supplied)
	return actor, err == nil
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
}

// postBase reaches each boundary, the label filter and a refusal helper, so the walk is not blind.
func (s *server) postBase(w http.ResponseWriter, r *http.Request) {
	var in baseInput
	bearerSessionActor(r, model.Actor{}, in.Actor)
	s.actingPerson(w, r)
	actSessionFromBody(w, r, model.Actor{}, in.Actor)
	query := r.URL.Query()
	_ = query["label"]
	_ = loneCRInterruptTurnIDRefusal(in.TurnID)
}

// putSettings reads ?session through settingsWriter alone.
func (s *server) putSettings(w http.ResponseWriter, r *http.Request) {
	s.settingsWriter(w, r, nil)
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/base", Handler: (*server).postBase})

var _ = declareRoute(routeDecl{Method: http.MethodPut, Pattern: "/api/v1/settings", Handler: (*server).putSettings})
