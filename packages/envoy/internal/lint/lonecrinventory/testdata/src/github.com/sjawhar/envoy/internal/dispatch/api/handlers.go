package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type actorInput struct {
	Actor *model.Actor `json:"actor"`
}

// Each body-actor entry point, and bearerSessionActor itself, reached with the body's actor.

func (s *server) postRequire(w http.ResponseWriter, r *http.Request) {
	in := decodeActorInput(r)
	s.requireActor(w, r, in.Actor)
}

func (s *server) postFrom(w http.ResponseWriter, r *http.Request) {
	var in actorInput
	s.actorFrom(r, in.Actor)
}

func (s *server) postRecorded(w http.ResponseWriter, r *http.Request) {
	var in actorInput
	recordedActor(r, in.Actor)
}

func (s *server) postWriter(w http.ResponseWriter, r *http.Request) {
	var in actorInput
	s.requestWriter(r, in.Actor)
}

func (s *server) postDaemon(w http.ResponseWriter, r *http.Request) {
	var in actorInput
	s.requireIssueDaemon(r, in.Actor)
}

func (s *server) postCorrection(w http.ResponseWriter, r *http.Request) {
	var in actorInput
	s.correctionActor(r, in.Actor)
}

func (s *server) postRemover(w http.ResponseWriter, r *http.Request) {
	var in actorInput
	s.subscriptionRemover(r, in.Actor)
}

func (s *server) postFollower(w http.ResponseWriter, r *http.Request) {
	var in actorInput
	s.askFollowerActor(r, in.Actor)
}

func (s *server) postDirect(w http.ResponseWriter, r *http.Request) {
	var in actorInput
	bearerSessionActor(r, model.Actor{}, in.Actor)
}

// postSystem hands the entry point a nil actor, so no supplied identifier reaches the boundary.
func (s *server) postSystem(w http.ResponseWriter, r *http.Request) {
	s.requireActor(w, r, nil)
}

// listPeople reads ?session and the label filter of the query.
func (s *server) listPeople(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actingPerson(w, r); !ok {
		return
	}
	query := r.URL.Query()
	_ = query["label"]
}

type issueFilter struct {
	Labels []string `query:"label"`
}

// listIssues reads the label filter through a struct field its query tag names.
func (s *server) listIssues(w http.ResponseWriter, r *http.Request) {
	var filter issueFilter
	_ = filter.Labels
}

// postClaim reads ?session on a write, through the reader actingPerson calls.
func (s *server) postClaim(w http.ResponseWriter, r *http.Request) {
	s.actingPersonWithCredential(w, r)
}

func (s *server) postAct(w http.ResponseWriter, r *http.Request) {
	var in actorInput
	actSessionFromBody(w, r, model.Actor{}, in.Actor)
}

type answerInput struct {
	Actor *model.Actor `json:"actor"`
}

type actorPart struct {
	Actor model.Actor `json:"actor"`
}

type declineInput struct {
	actorPart
	Reason string `json:"reason"`
}

type noteInput struct {
	Text string `json:"text"`
}

func (s *server) putAskState(w http.ResponseWriter, r *http.Request) {
	var in answerInput
	actSessionFromBody(w, r, model.Actor{}, in.Actor)
}

type pinInput struct {
	Actor *model.Actor `json:"actor"`
}

type flagInput struct {
	Flag string `json:"flag"`
}

func (s *server) postMark(w http.ResponseWriter, r *http.Request) {
	var in pinInput
	s.requireActor(w, r, in.Actor)
}

type interruptInput struct {
	TurnID string `json:"turn_id"`
}

func (s *server) postInterrupt(w http.ResponseWriter, r *http.Request) {
	var in interruptInput
	_ = loneCRInterruptTurnIDRefusal(in.TurnID)
}

type deliveryInput struct {
	Session, URL, Follower, Text, List, Dynamic, Value string
}

const deliveryURLField = "url"

// postDelivery warns of a lone CR in fields named by a literal, a constant, a helper's parameter,
// a ranged-over literal's elements and a value only known at run time.
func (s *server) postDelivery(w http.ResponseWriter, r *http.Request) {
	var in deliveryInput
	warnOfALoneCR(r, "session_id", in.Session)
	warnOfALoneCR(r, deliveryURLField, in.URL)
	s.warnNamed(r, "follower", in.Follower)
	s.warnNamed(r, "", in.Value)
	for _, text := range []struct{ name, value string }{{"text.name", in.Text}, {name: "list.name", value: in.List}} {
		warnOfALoneCR(r, text.name, text.value)
	}
	warnOfALoneCR(r, in.Dynamic, in.Value)
}

func (s *server) warnNamed(r *http.Request, field, value string) {
	if field == "" {
		return
	}
	warnOfALoneCR(r, field, value)
}

// listPeek is a test hook that reads ?session.
func (s *server) listPeek(w http.ResponseWriter, r *http.Request) {
	s.actingPerson(w, r)
}

type labelsInput struct {
	Field, Value string
}

// postLabels warns of a lone CR in a field only known at run time.
func (s *server) postLabels(w http.ResponseWriter, r *http.Request) {
	var in labelsInput
	warnOfALoneCR(r, in.Field, in.Value)
}

func (s *server) deletePin(w http.ResponseWriter, r *http.Request) {
	_ = loneCRDismissedRefusal(nil)
}

func (s *server) postNote(w http.ResponseWriter, r *http.Request) {
	_ = loneCRPinnedItemsRefusal(nil)
}

type checker interface {
	check(r *http.Request)
}

type fixChecker struct{}

func (fixChecker) check(r *http.Request) {
	_ = loneCRFixCheckRefusal(nil)
}

// postCheck refuses through an interface method call.
func (s *server) postCheck(w http.ResponseWriter, r *http.Request) {
	var c checker = fixChecker{}
	c.check(r)
}

// decodeDeploy is a package-level variable a handler calls through.
var decodeDeploy = func(r *http.Request) {
	_ = loneCRDeployRefusal("", nil)
}

func (s *server) postDeploy(w http.ResponseWriter, r *http.Request) {
	decodeDeploy(r)
}

func run(step func()) { step() }

// postGroup refuses in a closure it hands to another function.
func (s *server) postGroup(w http.ResponseWriter, r *http.Request) {
	run(func() {
		_ = loneCRSessionGroupNameRefusal("")
	})
}

// groupSessions refuses only for the kind that names a group's sessions.
func (s *server) groupSessions(r *http.Request, kind string) {
	if kind == "sessions" {
		_ = loneCRSessionGroupSessionsRefusal("sessions", nil)
	}
}

func (s *server) postGroupSessions(w http.ResponseWriter, r *http.Request) {
	s.groupSessions(r, "sessions")
}

// postGroupRename hands groupSessions a kind that never refuses.
func (s *server) postGroupRename(w http.ResponseWriter, r *http.Request) {
	s.groupSessions(r, "rename")
}

// listCatalogue reads no identifier.
func (s *server) listCatalogue(w http.ResponseWriter, r *http.Request) {}
