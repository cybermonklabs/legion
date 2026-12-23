package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// bearerSessionActor reads a body's actor.id; the refusal it makes is no site of a route's own.
func bearerSessionActor(r *http.Request, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	if err := loneCRActorIDRefusal(supplied); err != nil {
		return model.Actor{}, err
	}
	if supplied != nil {
		return *supplied, nil
	}
	return authenticated, nil
}

// actingPerson reads ?session through actingPersonWithCredential.
func (s *server) actingPerson(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	return s.actingPersonWithCredential(w, r)
}

// actingPersonWithCredential reads ?session; the refusal it makes is no site of a route's own.
func (s *server) actingPersonWithCredential(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	session := r.URL.Query().Get("session")
	if err := loneCRActSessionRefusal("?session", session, ""); err != nil {
		return model.Actor{}, false
	}
	return model.Actor{ID: session}, true
}

// actSessionFromBody reads a body act's actor.id.
func actSessionFromBody(w http.ResponseWriter, r *http.Request, actor model.Actor, supplied *model.Actor) (model.Actor, bool) {
	if supplied == nil {
		return actor, true
	}
	if err := loneCRActSessionRefusal("actor.id", supplied.ID, actor.ID); err != nil {
		return model.Actor{}, false
	}
	return *supplied, true
}

func warnOfALoneCR(r *http.Request, field, value string) {}

// The entry points into bearerSessionActor's unbound branch.

func (s *server) requireActor(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	actor, err := bearerSessionActor(r, model.Actor{}, supplied)
	return actor, err == nil
}

func (s *server) actorFrom(r *http.Request, supplied *model.Actor) model.Actor {
	actor, _ := bearerSessionActor(r, model.Actor{}, supplied)
	return actor
}

func recordedActor(r *http.Request, supplied *model.Actor) model.Actor {
	actor, _ := bearerSessionActor(r, model.Actor{}, supplied)
	return actor
}

func (s *server) requestWriter(r *http.Request, supplied *model.Actor) model.Actor {
	actor, _ := bearerSessionActor(r, model.Actor{}, supplied)
	return actor
}

func (s *server) requireIssueDaemon(r *http.Request, supplied *model.Actor) model.Actor {
	actor, _ := bearerSessionActor(r, model.Actor{}, supplied)
	return actor
}

func (s *server) correctionActor(r *http.Request, supplied *model.Actor) model.Actor {
	actor, _ := bearerSessionActor(r, model.Actor{}, supplied)
	return actor
}

func (s *server) subscriptionRemover(r *http.Request, supplied *model.Actor) model.Actor {
	actor, _ := bearerSessionActor(r, model.Actor{}, supplied)
	return actor
}

func (s *server) askFollowerActor(r *http.Request, supplied *model.Actor) model.Actor {
	actor, _ := bearerSessionActor(r, model.Actor{}, supplied)
	return actor
}
