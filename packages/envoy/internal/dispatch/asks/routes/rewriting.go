package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/language"
	"golang.org/x/text/message"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// MaxInstructions is the most characters of the instructions that a person gives a rewording.
const MaxInstructions = 2_000

type rewriteAddress struct {
	route                string
	malformedID, missing func(id string) *apicode.Refused
	tooLong              func(characters int) *apicode.Refused
	unread               apicode.Code
}

var rewriteOfAsk = rewriteAddress{
	route: "/api/v2/asks/{id}/rewrite", malformedID: NoAsk, missing: NoAsk,
	tooLong: func(characters int) *apicode.Refused {
		return apiform.CapExceeded("instructions", characters, MaxInstructions)
	},
	unread: apicode.InvalidInput,
}

func replacedRewrite(route string) rewriteAddress {
	return rewriteAddress{
		route: route,
		malformedID: func(string) *apicode.Refused {
			return apicode.Refuse(apicode.AskIDInput, "%s", apiform.IDPathProblem("ask"))
		},
		missing: noAskAtReplaced,
		tooLong: func(characters int) *apicode.Refused {
			return apicode.Refuse(apicode.RewriteInstructionsTooLong, "%s", message.NewPrinter(language.English).Sprintf(
				"a Rewrite's instructions hold at most %d characters, and these hold %d", MaxInstructions, characters))
		},
		unread: apicode.InvalidJSON,
	}
}

func noAskAtReplaced(id string) *apicode.Refused {
	return apicode.Refuse(apicode.NotFound, "no ask has the id %s", id)
}

// AskRewriteInput are a person's instructions to the model that rewords an ask.
type AskRewriteInput struct {
	Instructions string `json:"instructions"`
}

// AskRewriteAnswer is what a request for a rewording came to.
type AskRewriteAnswer struct {
	AskID   string                      `json:"ask_id"`
	Started bool                        `json:"started"`
	Rewrite displaymodel.AskRewriteRead `json:"rewrite"`
}

// Rewrite has a model reword an ask.
func (h *Routes) Rewrite(w http.ResponseWriter, r *http.Request) {
	h.rewrite(w, r, replacedRewrite("/api/v2/asks/{id}/rewrites"), func() (string, error) { return "", h.refuseBody(r) })
}

// PutRewrite has a model reword an ask, as a person instructs it where the body holds instructions.
// body is the body that input was read from, and undeclared are its members that input does not hold.
func (h *Routes) PutRewrite(w http.ResponseWriter, r *http.Request, input AskRewriteInput, body []byte, undeclared []string) {
	h.rewriteInstructed(w, r, rewriteOfAsk, input, body, undeclared)
}

// RewriteWithInstructions is PutRewrite at the address of an instructed rewording alone.
func (h *Routes) RewriteWithInstructions(w http.ResponseWriter, r *http.Request, input AskRewriteInput, body []byte, undeclared []string) {
	h.rewriteInstructed(w, r, replacedRewrite("/api/v2/asks/{id}/instructed-rewrites"), input, body, undeclared)
}

func (h *Routes) rewriteInstructed(w http.ResponseWriter, r *http.Request, at rewriteAddress, input AskRewriteInput, body []byte, undeclared []string) {
	h.rewrite(w, r, at, func() (string, error) { return at.instructions(r.Method, input, body, undeclared) })
}

func (h *Routes) rewrite(w http.ResponseWriter, r *http.Request, at rewriteAddress, instructions func() (string, error)) {
	person, ok := h.person(w, r)
	if !ok {
		return
	}
	asked := askedRewrite{at: at, method: r.Method, id: r.PathValue("id"), trees: texttrees.Wanted(r), person: person}
	asked.model = func() (reviewer.Model, bool, error) { return h.Kit.RewriteModel(r) }
	if _, err := uuid.Parse(asked.id); err != nil {
		h.Kit.Refuse(w, r, at.malformedID(asked.id))
		return
	}
	var err error
	if asked.instructions, err = instructions(); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	if asked.caller, ok = h.caller(w, r); !ok {
		return
	}
	answer, err := h.startRewrite(r.Context(), asked)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.Kit.Answer(w, http.StatusAccepted, answer)
}

type askedRewrite struct {
	at                       rewriteAddress
	method, id, instructions string
	model                    func() (reviewer.Model, bool, error)
	trees                    bool
	person                   model.Actor
	caller                   Caller
}

func (h *Routes) startRewrite(ctx context.Context, asked askedRewrite) (AskRewriteAnswer, error) {
	viewer, err := h.projectReader(ctx, asked.caller, asked.id, asked.at.missing)
	if err != nil {
		return AskRewriteAnswer{}, err
	}
	with, hasModel, err := asked.model()
	if err != nil {
		return AskRewriteAnswer{}, err
	}
	worker, err := h.Kit.ReserveRewrite()
	if err != nil {
		return AskRewriteAnswer{}, err
	}
	defer worker.Release()
	run := asking.NewRun{AskID: asked.id, Instructions: asked.instructions, Viewer: viewer, HasModel: hasModel}
	requested, err := h.Asks.StartRun(ctx, run, asked.person)
	if requested.Found {
		h.Kit.RunRewrite(ctx, worker, asked.person, asked.method, asked.at.route, requested, with, err)
	}
	if errors.Is(err, asks.ErrNone) {
		err = asked.at.missing(asked.id)
	}
	if err != nil {
		return AskRewriteAnswer{}, err
	}
	answer := AskRewriteAnswer{AskID: asked.id, Started: requested.Run != nil, Rewrite: texttrees.AskRewriteOf(requested.Rewrite)}
	texttrees.ShapeBuilt(asked.trees, func(reader *texttrees.Reader) {
		reader.RewriteOriginal(&answer.Rewrite, requested.Rewrite.Original)
	})
	return answer, nil
}

func (h *Routes) projectReader(ctx context.Context, caller Caller, id string, missing func(id string) *apicode.Refused) (model.Viewer, error) {
	viewer, err := h.Kit.Viewer(ctx, caller.Actor)
	if err == nil {
		err = h.requireProjectOf(ctx, viewer, id, missing)
	}
	return viewer, err
}

func (h *Routes) requireProjectOf(ctx context.Context, viewer model.Viewer, id string, missing func(id string) *apicode.Refused) error {
	reads, err := h.Asks.Reads.InProjectOf(ctx, viewer, id)
	if err != nil {
		return fmt.Errorf("read the project of ask %s: %w", id, err)
	}
	if !reads {
		return missing(id)
	}
	return nil
}

func (h *Routes) refuseBody(r *http.Request) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, contracts.JSONRequestMaxBytes+1))
	if err != nil {
		return h.Kit.UnreadableBody(r, err)
	}
	if len(body) > contracts.JSONRequestMaxBytes {
		return apicode.Refuse(apicode.RequestTooLarge, "request body exceeds %d bytes", contracts.JSONRequestMaxBytes)
	}
	if body = bytes.TrimSpace(body); len(body) == 0 {
		return nil
	}
	return apicode.Refuse(apicode.InvalidJSON, "POST /asks/{id}/rewrites takes no body, and this one holds %s", jsonHeld(body))
}

func jsonHeld(body []byte) string {
	kind := jsontext.Value(body).Kind()
	var members map[string]json.RawMessage
	if json.Unmarshal(body, new(any)) != nil || kind == '{' && json.Unmarshal(body, &members) != nil {
		return "bytes that are not JSON"
	}
	switch kind {
	case 'n':
		return "JSON null"
	case '[':
		return "a JSON array"
	case '"':
		return "a JSON string"
	case '0':
		return "a JSON number"
	case 't', 'f':
		return "a JSON boolean"
	}
	if len(members) == 0 {
		return "an empty JSON object"
	}
	names := slices.Sorted(maps.Keys(members))
	text := "the member " + quotedNames(names)
	if len(names) > 1 {
		text = "the members " + quotedNames(names)
	}
	if slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, "instructions") }) {
		text += ": a Rewrite's instructions go to POST /asks/{id}/instructed-rewrites"
	}
	return text
}

func quotedNames(names []string) string {
	quoted := make([]string, len(names))
	for index, name := range names {
		quoted[index] = strconv.Quote(name)
	}
	return strings.Join(quoted, ", ")
}

func (at rewriteAddress) instructions(method string, input AskRewriteInput, body []byte, undeclared []string) (string, error) {
	if len(undeclared) > 0 {
		return "", apicode.Refuse(at.unread, "%s %s takes instructions alone, and this body also holds %s",
			method, strings.TrimPrefix(at.route, "/api/v2"), quotedNames(undeclared))
	}
	if bytes.Equal(bytes.TrimSpace(body), []byte("null")) {
		return "", apicode.Refuse(at.unread, "the body is JSON null: a Rewrite with no instructions sends no body or {}")
	}
	if input.Instructions == "" {
		var members map[string]*string
		if json.Unmarshal(body, &members) == nil && slices.Contains(slices.Collect(maps.Values(members)), nil) {
			return "", apicode.Refuse(at.unread,
				"instructions are null: a Rewrite's instructions are a string, and a Rewrite with none sends no body or {}")
		}
	}
	instructions := strings.TrimSpace(input.Instructions)
	if count := utf8.RuneCountInString(instructions); count > MaxInstructions {
		return "", at.tooLong(count)
	}
	return lineending.ToLF(instructions), nil
}

// ReadRewrite answers the newest rewording of an ask by a model, as the ask's read carries it and null
// where it was never reworded, or streams what the model wrote so far of its words in the run that
// selector names, the newest for nil.
func (h *Routes) ReadRewrite(w http.ResponseWriter, r *http.Request, selector *string) {
	streams := draftstream.Asked(w, r)
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	rewrite, stream, err := h.readRewrite(r.Context(), caller, r.PathValue("id"), selector, streams, texttrees.Wanted(r))
	switch {
	case err != nil:
		h.Kit.Refuse(w, r, err)
	case streams:
		stream(w, r)
	default:
		h.Kit.Answer(w, http.StatusOK, rewrite)
	}
}

func (h *Routes) readRewrite(ctx context.Context, caller Caller, id string, selector *string, streams, trees bool) (*displaymodel.AskRewriteRead, http.HandlerFunc, error) {
	if selector != nil && !streams {
		return nil, nil, apicode.Refuse(apicode.InvalidInput,
			"at selects the run whose draft is streamed, and is read only with Accept: %s", draftstream.MediaType)
	}
	found, err := h.one(ctx, asks.Reader{Who: caller.Actor}, id, asking.Showing{})
	if err != nil {
		return nil, nil, err
	}
	ask := found.Asks[0].Wire()
	if streams {
		return nil, h.draftOf(caller, ask.ID, selector), nil
	}
	reader := h.Kit.Trees(ctx, trees)
	rewrite := texttrees.AskRewrite(ask.Rewrite, reader)
	reader.Resolve()
	return rewrite, nil, nil
}

// StreamRewrite streams what a model wrote so far of the words of an ask.
func (h *Routes) StreamRewrite(w http.ResponseWriter, r *http.Request, selector *string) {
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	id, ok := h.askID(w, r)
	if !ok {
		return
	}
	if _, err := h.projectReader(r.Context(), caller, id, noAskAtReplaced); err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	h.draftOf(caller, id, selector)(w, r)
}

func (h *Routes) draftOf(caller Caller, id string, selector *string) http.HandlerFunc {
	person, _ := apiform.PersonLogin(caller.Actor)
	var started *time.Time
	var invalid bool
	if selector != nil {
		at, err := time.Parse(time.RFC3339Nano, *selector)
		started = &at
		invalid = err != nil
	}
	options := draftstream.Options{Poll: draftstream.Poll, Bound: h.Asks.Reads.RewriteBound, Clock: h.Clock}
	read := func(ctx context.Context) (json.RawMessage, bool, error) {
		if invalid {
			return nil, true, nil
		}
		draft, running, err := h.Asks.Reads.DraftFor(ctx, id, person, started)
		if err == nil && running {
			var viewer model.Viewer
			if viewer, err = h.Kit.ViewerOf(ctx, caller.Actor); err == nil {
				err = h.requireProjectOf(ctx, viewer, id, NoAsk)
			}
		}
		if err != nil || draft == nil {
			return nil, err == nil && !running, err
		}
		encoded, err := json.Marshal(struct {
			Body string `json:"body"`
		}{*draft})
		return encoded, false, err
	}
	return func(w http.ResponseWriter, r *http.Request) {
		r, source := h.Kit.Stream(r, read)
		draftstream.Serve(w, r, options, source)
	}
}
