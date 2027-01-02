// Package routes answers the requests for asks. api's table of routes names each route, says who may
// call it and what it answers, and hands the request to a method of Routes.
package routes

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// Routes answers the requests for asks.
type Routes struct {
	Kit   Kit
	Asks  *asking.Asks
	Clock clock.Clock
}

// Kit is what the routes take from the web server.
type Kit interface {
	comparisonKit

	// Decode reads the JSON body of a request into input.
	Decode(r *http.Request, input any) error
	Answer(w http.ResponseWriter, status int, body any)
	Refuse(w http.ResponseWriter, r *http.Request, err error)
	ReadBody(r *http.Request) ([]byte, error)

	// Caller is who the server admitted.
	Caller(r *http.Request) (Caller, error)
	// Person is the person whom the caller acts for, with their credential.
	Person(r *http.Request) (model.Actor, error)
	// Writer is who writes, and the session to charge where the route goes on as them. It charges and
	// records nothing, since a route may act as the caller's person instead. supplied is whom the body names.
	Writer(r *http.Request, supplied *model.Actor) (writer model.Actor, session string, err error)
	// WriterOrPerson is Writer for a route that decides later whether the caller's person writes instead.
	// It leaves a session with too long an id to asking.RefuseRewording and asking.RefuseResolving,
	// which know who writes.
	WriterOrPerson(r *http.Request, supplied *model.Actor) (writer model.Actor, session string, err error)
	// ChargeWriter charges the request's database time to the session that Writer returned for supplied,
	// and records that this session is in use.
	ChargeWriter(r *http.Request, session string, supplied *model.Actor) error
	// ChargeActing does both for a session that the caller's person acts through, once MayNameSession
	// has let them name it.
	ChargeActing(r *http.Request, session string) error
	UnderReader(r *http.Request) (model.Actor, error)
	// MayNameSession refuses a session that person names and that acts for somebody else or is a Legion daemon's.
	MayNameSession(ctx context.Context, person model.Actor, session string) error
	// MayFollow refuses a new follower of the ask that the path names, which what its limited writer says there does not reach.
	MayFollow(r *http.Request, session string) error
	// Viewer is what the caller may see, read once for the whole request.
	Viewer(ctx context.Context, caller model.Actor) (model.Viewer, error)
	// ViewerOf is what the caller may see now, for an answer that goes on after Viewer was read.
	ViewerOf(ctx context.Context, caller model.Actor) (model.Viewer, error)

	// RequireRead says whether the caller may read the ask that the path names. Where they may not, it
	// has refused the request, as it refuses with missing an ask that is not there.
	RequireRead(w http.ResponseWriter, r *http.Request, missing error) bool

	// MayBeAsked returns the canonical login of a person whom the caller may ask something in a
	// project, and refuses any other. project is read only where the answer needs it.
	MayBeAsked(ctx context.Context, login string, project func() (string, error)) (string, error)
	MayNotBeAsked(ctx context.Context, named *string, person string) error
	// SignedIn returns the canonical login of a person who has signed in, and refuses any other.
	SignedIn(ctx context.Context, login string) (string, error)

	HandOver(w http.ResponseWriter, r *http.Request, tx pgx.Tx, status int, body any, events []model.Event, later ...string) error
	PartialRecipients(ctx context.Context)
	Wrote(ctx context.Context, askID string, texts []string, committed time.Time, events ...model.Event)
	// Trees reads the display trees of an answer, or none where wanted is false.
	Trees(ctx context.Context, wanted bool) *texttrees.Reader
	// Offer starts the search for what is related to a question that the caller is about to ask. offered
	// suggests it for the ask, which was stored at the time committed. end stops a search that nobody
	// waits for.
	Offer(r *http.Request, question string) (offered func(ask asks.Ask, committed time.Time) *displaymodel.Suggestions, end func())
	NotOffered() *displaymodel.Suggestions

	// RewriteModel is the model that a request rewords an ask with, and false where the deployment
	// has none.
	RewriteModel(r *http.Request) (reviewer.Model, bool, error)
	ReserveRewrite() (*duty.Reservation, error)

	// RunRewrite records that a person asked for a rewording by a method on a route, and starts the
	// model where a run began. refused is why none could begin, or nil: a request that the server runs
	// again after refused is recorded by its next run.
	RunRewrite(ctx context.Context, worker *duty.Reservation, person model.Actor, method, route string, requested asking.RunRequested, with reviewer.Model, refused error)

	// Stream is the request and the source that answer r with a stream of what read finds. The time
	// that r spent on who its caller is ends there, and the source fails once r's credential has ended.
	Stream(r *http.Request, read draftstream.Source) (*http.Request, draftstream.Source)
}

// Caller is who sent a request. Credential is not nil: a caller without one holds nothing.
type Caller struct {
	Actor      model.Actor
	Human      bool
	Credential *model.Credential
	// SessionParameter is the session that the request's session parameter names, or "". Nothing
	// proves it.
	SessionParameter string
}

func (h *Routes) refuse(w http.ResponseWriter, r *http.Request, code apicode.Code, message string) {
	h.Kit.Refuse(w, r, apicode.Refuse(code, "%s", message))
}

func (h *Routes) caller(w http.ResponseWriter, r *http.Request) (Caller, bool) {
	caller, err := h.Kit.Caller(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
	}
	return caller, err == nil
}

func (h *Routes) personWithCredential(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	person, err := h.Kit.Person(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
	}
	return person, err == nil
}

func (h *Routes) person(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	person, ok := h.personWithCredential(w, r)
	person.Credential = nil
	return person, ok
}

func (h *Routes) actingSession(w http.ResponseWriter, r *http.Request, person model.Actor, supplied *model.Actor) (model.Actor, bool) {
	acting, session, err := apiform.ActingSession(r.Context(), person, supplied, h.Kit.MayNameSession)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return model.Actor{}, false
	}
	if session != "" {
		if err := h.Kit.ChargeActing(r, session); err != nil {
			h.Kit.Refuse(w, r, err)
			return model.Actor{}, false
		}
	}
	return acting, true
}

// chargeUnchanged charges a write that changes nothing to the session that its body names, or refuses it
// where person may not name that session.
func (h *Routes) chargeUnchanged(w http.ResponseWriter, r *http.Request, person model.Actor, supplied *model.Actor) bool {
	named, err := apiform.UnchangedActingSession(r.Context(), person, supplied, h.Kit.MayNameSession)
	if err == nil && named != "" {
		err = h.Kit.ChargeActing(r, named)
	}
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return false
	}
	return true
}

func (h *Routes) personWithAgent(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	person, ok := h.person(w, r)
	if !ok {
		return model.Actor{}, false
	}
	return h.actingSession(w, r, person, supplied)
}

// writerOrPerson is who writes, for a route that can go on as the caller's person instead. It charges the
// writer's session, except where the caller is a person whose session parameter names another one: a
// route that goes on as the writer then charges session itself. A second charge of the same session
// changes nothing, so such a route need not know whether the first was made.
func (h *Routes) writerOrPerson(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (writer model.Actor, session string, ok bool) {
	writer, session, err := h.Kit.WriterOrPerson(r, supplied)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return model.Actor{}, "", false
	}
	caller, ok := h.caller(w, r)
	if !ok {
		return model.Actor{}, "", false
	}
	switch {
	case !caller.Credential.IsPerson() || caller.SessionParameter == "":
		err = h.Kit.ChargeWriter(r, session, supplied)
	case caller.SessionParameter == session:
		if err = h.Kit.ChargeWriter(r, session, supplied); err == nil {
			err = h.Kit.ChargeActing(r, caller.SessionParameter)
		}
	}
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return model.Actor{}, "", false
	}
	return writer, session, true
}

func (h *Routes) refusePersonPod(w http.ResponseWriter, r *http.Request, decision string) bool {
	caller, ok := h.caller(w, r)
	if !ok {
		return true
	}
	if err := RefusePersonPod(caller.Credential, decision); err != nil {
		h.Kit.Refuse(w, r, err)
		return true
	}
	return false
}

// The decisions that RefusePersonPod names.
const (
	ToAnswer  = "an answer"
	ToDecline = "a decline"
	ToHandOn  = "handing the ask to another person"
)

// RefusePersonPod refuses a person's own decision, which decision names, to the credential of a person's
// pod. credential may be nil.
func RefusePersonPod(credential *model.Credential, decision string) error {
	if credential == nil || !credential.PersonPod {
		return nil
	}
	return apicode.Refuse(apicode.PersonPodToken, "%s", apiform.PersonPodRefusal(decision+" is the person's own decision"))
}

func (h *Routes) askID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		h.refuse(w, r, apicode.AskIDInput, apiform.IDPathProblem("ask"))
		return "", false
	}
	return id, true
}

// mayRead comes before each write of an ask, and before any rule about what the ask holds: a caller
// who may not read it learns nothing of it.
func (h *Routes) mayRead(w http.ResponseWriter, r *http.Request) bool {
	return h.Kit.RequireRead(w, r, asks.ErrNone)
}

func (h *Routes) decode(w http.ResponseWriter, r *http.Request, input any) bool {
	err := h.Kit.Decode(r, input)
	if err != nil {
		h.Kit.Refuse(w, r, err)
	}
	return err == nil
}

type outcome struct {
	routes *Routes
	w      http.ResponseWriter
	r      *http.Request
	status int
	shape  func(ctx context.Context, tx pgx.Tx, reads *asks.Reads, written asking.Written) (any, error)
	body   any
}

func (o *outcome) handOver(ctx context.Context, tx pgx.Tx, reads *asks.Reads, written asking.Written) (err error) {
	if o.shape != nil {
		if o.body, err = o.shape(ctx, tx, reads, written); err != nil {
			return err
		}
	}
	return o.routes.Kit.HandOver(o.w, o.r, tx, o.status, o.body, written.Events)
}

func (o *outcome) send() {
	if o.status == http.StatusNoContent {
		o.w.WriteHeader(o.status)
		return
	}
	o.routes.Kit.Answer(o.w, o.status, o.body)
}

func (h *Routes) shapedOutcome(w http.ResponseWriter, r *http.Request) *outcome {
	return &outcome{routes: h, w: w, r: r, status: http.StatusOK, shape: func(_ context.Context, _ pgx.Tx, _ *asks.Reads, written asking.Written) (any, error) {
		return h.shaped(r, written.Ask), nil
	}}
}

func (h *Routes) outcomeV2(w http.ResponseWriter, r *http.Request, position model.AnchorPosition) *outcome {
	return &outcome{routes: h, w: w, r: r, status: http.StatusOK, shape: func(ctx context.Context, _ pgx.Tx, reads *asks.Reads, written asking.Written) (any, error) {
		written.Position = position
		return h.WrittenV2(ctx, r, reads, written)
	}}
}

func (h *Routes) shaped(r *http.Request, ask asks.Ask) displaymodel.ShapedAsk {
	return texttrees.NewShapedAsk(ask.Wire(), texttrees.Wanted(r))
}

func textOf(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}

func (h *Routes) unreadRefused(ctx context.Context, named *string, err error) error {
	var unread asks.Unread
	if errors.As(err, &unread) {
		return h.Kit.MayNotBeAsked(ctx, named, unread.Person)
	}
	return err
}
