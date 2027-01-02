package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// MaxInstructions is the most characters of the instructions that a person gives a rewording.
const MaxInstructions = 2_000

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

// PutRewrite has a model reword an ask, as a person instructs it where the body holds instructions.
// body is the body that input was read from, and undeclared are its members that input does not hold.
func (h *Routes) PutRewrite(w http.ResponseWriter, r *http.Request, input AskRewriteInput, body []byte, undeclared []string) {
	person, ok := h.person(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		h.Kit.Refuse(w, r, NoAsk(id))
		return
	}
	instructions, err := rewriteInstructions(input, body, undeclared)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	run := asking.NewRun{AskID: id, Instructions: instructions}
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	if run.Viewer, ok = h.projectReader(w, r, caller, id); !ok {
		return
	}
	with, hasModel, err := h.Kit.RewriteModel(r)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	run.HasModel = hasModel
	worker, err := h.Kit.ReserveRewrite()
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	defer worker.Release()
	requested, err := h.Asks.StartRun(r.Context(), run, person)
	if requested.Found {
		h.Kit.RunRewrite(r.Context(), worker, person, r.Method, "/api/v2/asks/{id}/rewrite", requested, with, err)
	}
	if errors.Is(err, asks.ErrNone) {
		err = NoAsk(id)
	}
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	answer := AskRewriteAnswer{AskID: id, Started: requested.Run != nil, Rewrite: texttrees.AskRewriteOf(requested.Rewrite)}
	texttrees.ShapeBuilt(texttrees.Wanted(r), func(reader *texttrees.Reader) {
		reader.RewriteOriginal(&answer.Rewrite, requested.Rewrite.Original)
	})
	h.Kit.Answer(w, http.StatusAccepted, answer)
}

func (h *Routes) projectReader(w http.ResponseWriter, r *http.Request, caller Caller, id string) (model.Viewer, bool) {
	viewer, err := h.Kit.Viewer(r.Context(), caller.Actor)
	if err == nil {
		err = h.requireProjectOf(r.Context(), viewer, id)
	}
	if err != nil {
		h.Kit.Refuse(w, r, err)
	}
	return viewer, err == nil
}

func (h *Routes) requireProjectOf(ctx context.Context, viewer model.Viewer, id string) error {
	reads, err := h.Asks.Reads.InProjectOf(ctx, viewer, id)
	if err != nil {
		return fmt.Errorf("read the project of ask %s: %w", id, err)
	}
	if !reads {
		return NoAsk(id)
	}
	return nil
}

func quotedNames(names []string) string {
	quoted := make([]string, len(names))
	for index, name := range names {
		quoted[index] = strconv.Quote(name)
	}
	return strings.Join(quoted, ", ")
}

func rewriteInstructions(input AskRewriteInput, body []byte, undeclared []string) (string, error) {
	if len(undeclared) > 0 {
		return "", apicode.Refuse(apicode.InvalidInput, "PUT /asks/{id}/rewrite takes instructions alone, and this body also holds %s",
			quotedNames(undeclared))
	}
	if bytes.Equal(bytes.TrimSpace(body), []byte("null")) {
		return "", apicode.Refuse(apicode.InvalidInput, "the body is JSON null: a Rewrite with no instructions sends no body or {}")
	}
	if input.Instructions == "" {
		var members map[string]*string
		if json.Unmarshal(body, &members) == nil && slices.Contains(slices.Collect(maps.Values(members)), nil) {
			return "", apicode.Refuse(apicode.InvalidInput,
				"instructions are null: a Rewrite's instructions are a string, and a Rewrite with none sends no body or {}")
		}
	}
	instructions := strings.TrimSpace(input.Instructions)
	if count := utf8.RuneCountInString(instructions); count > MaxInstructions {
		return "", apiform.CapExceeded("instructions", count, MaxInstructions)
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
	if selector != nil && !streams {
		h.Kit.Refuse(w, r, apicode.Refuse(apicode.InvalidInput,
			"at selects the run whose draft is streamed, and is read only with Accept: %s", draftstream.MediaType))
		return
	}
	found, err := h.one(r.Context(), asks.Reader{Who: caller.Actor}, r.PathValue("id"), asking.Showing{})
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	ask := found.Asks[0].Wire()
	if streams {
		h.streamDraft(w, r, caller, ask.ID, selector)
		return
	}
	reader := h.Kit.Trees(r.Context(), texttrees.Wanted(r))
	rewrite := texttrees.AskRewrite(ask.Rewrite, reader)
	reader.Resolve()
	h.Kit.Answer(w, http.StatusOK, rewrite)
}

func (h *Routes) streamDraft(w http.ResponseWriter, r *http.Request, caller Caller, id string, selector *string) {
	person, _ := apiform.PersonLogin(caller.Actor)
	var started *time.Time
	var invalid bool
	if selector != nil {
		at, err := time.Parse(time.RFC3339Nano, *selector)
		started = &at
		invalid = err != nil
	}
	options := draftstream.Options{Poll: draftstream.Poll, Bound: h.Asks.Reads.RewriteBound, Clock: h.Clock}
	r, source := h.Kit.Stream(r, func(ctx context.Context) (json.RawMessage, bool, error) {
		if invalid {
			return nil, true, nil
		}
		draft, running, err := h.Asks.Reads.DraftFor(ctx, id, person, started)
		if err == nil && running {
			var viewer model.Viewer
			if viewer, err = h.Kit.ViewerOf(ctx, caller.Actor); err == nil {
				err = h.requireProjectOf(ctx, viewer, id)
			}
		}
		if err != nil || draft == nil {
			return nil, err == nil && !running, err
		}
		encoded, err := json.Marshal(struct {
			Body string `json:"body"`
		}{*draft})
		return encoded, false, err
	})
	draftstream.Serve(w, r, options, source)
}
