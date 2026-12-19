package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/writingcheck/plainwords"
)

// WritingRulesConfig is the deployment's opt-in CLI refusal and its ordered extra rule sets.
// The zero value disables the refusal and adds no rules.
type WritingRulesConfig struct {
	Refusal bool
	Extra   []reviewer.RuleSet
}

type writingRulesSettings struct {
	Refusal string   `json:"refusal" enum:"on,off"`
	Extra   []string `json:"extra"`
}

func (s *server) getWritingRulesSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	settings := writingRulesSettings{Refusal: "off", Extra: make([]string, len(s.deps.WritingRules.Extra))}
	if s.deps.WritingRules.Refusal {
		settings.Refusal = "on"
	}
	for i, rule := range s.deps.WritingRules.Extra {
		settings.Extra[i] = string(rule)
	}
	WriteJSON(w, http.StatusOK, settings)
}

// The envelope carries a full JSON write without escaping its body into a string.
const writingRulesLimit = maxJSONRequestBytes + 1<<10

var errWritingRulesTooLarge = errorf(apicode.RequestTooLarge, "request body exceeds %d bytes", writingRulesLimit)

// writingRulesBase composes the frozen skill and its references for the written-rules display.
var writingRulesBase = plainwords.Skill + "\n" + plainwords.Patterns + "\n" + plainwords.Terminology

type writingRulesInput struct {
	Route string          `json:"route" required:"true"`
	Body  json.RawMessage `json:"body" required:"true"`
}

type writingRulesResponse struct {
	Reader string `json:"reader"`
	Text   string `json:"text"`
}

func (s *server) postWritingRules(w http.ResponseWriter, r *http.Request) {
	caller, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	var input writingRulesInput
	if err := decodeJSONWithin(r, &input, writingRulesLimit, errWritingRulesTooLarge); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(input.Body) == 0 {
		writeError(w, r, apicode.InvalidBody, "body is required: the JSON body the write would send")
		return
	}
	pending, route := pendingWriteRequest(r, input.Route, input.Body)
	if pending == nil {
		writeError(w, r, apicode.InvalidBody, fmt.Sprintf("route %q is not \"<method> <path>\" of a write whose text a person may read", input.Route))
		return
	}
	// Keep the already-authenticated caller. A DPoP proof is for this computation's URL,
	// not a second presentation to the proposed target.
	pending = pending.WithContext(context.WithValue(pending.Context(), resolvedCallerKey{}, resolvedCaller{actor: caller, human: human}))
	serve := func(w http.ResponseWriter, pending *http.Request) {
		var carried struct {
			Actor *model.Actor `json:"actor"`
		}
		if err := json.Unmarshal(input.Body, &carried); err != nil || strings.TrimSpace(string(input.Body)) == "null" {
			writeError(w, pending, apicode.InvalidBody, "body must be the JSON object the write would send")
			return
		}
		operation, err := writingRulesOperation(pending, route, input.Body)
		if err != nil {
			writeError(w, pending, apicode.InvalidBody, err.Error())
			return
		}
		actor, ok := s.writingRulesActor(w, pending, route, carried.Actor, operation)
		if !ok {
			return
		}
		fields, err := pendingWriteInput(route.Writing.Reader, input.Body)
		if err != nil {
			writeError(w, pending, apicode.InvalidBody, fmt.Sprintf("body is not the JSON a write to %s sends: %v", pending.Pattern, err))
			return
		}
		if err := s.writingRulesDocument(pending, route); err != nil {
			s.writeHandlerError(w, pending, err)
			return
		}
		reader, err := s.writingCheckReader(pending.Context(), pending, route.Writing.Reader, actor, fields)
		if err != nil {
			s.writeHandlerError(w, pending, err)
			return
		}
		if reader != "" {
			visible, err := s.writingRulesReaderVisible(pending, caller, route.Writing.Reader, fields)
			if err != nil {
				s.writeHandlerError(w, pending, err)
				return
			}
			if !visible {
				reader = ""
			}
		}
		text, err := s.writingRulesText(pending.Context(), route.Writing.Reader, reader, caller, readsWordsOf(caller, human, reader))
		if err != nil {
			s.writeHandlerError(w, pending, err)
			return
		}
		WriteJSON(w, http.StatusOK, writingRulesResponse{Reader: reader, Text: text})
	}
	// The target's layers in the order the live route runs them (routeLayers): its gates, then its
	// decoder, then the hidden-document layer just around the computation, so a document of a
	// project the caller does not read answers exactly as a document that does not exist.
	var decoder *v2Decoder
	handler := s.withinSeenDocument(route, serve)
	if route.decoded() {
		decoder = mustV2Decoder(route)
		handler = s.readV2Upload(decoder, handler)
	}
	withMountedRoute(route, loneCRWarner{callers: &s.loneCRCallers, clock: s.clock()}, s.routeGates(route, decoder, handler))(w, pending)
}

// writingRulesReaderVisible answers whether the caller may read the record rule takes its reader
// from, by the read rule that record's own reads apply (readerVisibility), so a reader's login and
// words reach only a caller who could read them there.
func (s *server) writingRulesReaderVisible(r *http.Request, caller model.Actor, rule readerRule, input any) (bool, error) {
	pool, err := s.readyPool()
	if err != nil {
		return false, err
	}
	visible, subject, ok := readerVisibility(r, rule, input)
	if !ok {
		return false, nil
	}
	viewer, err := s.viewerOf(r.Context(), caller)
	if err != nil {
		return false, err
	}
	var readable bool
	err = pool.QueryRow(r.Context(), `select `+visible, subject, access.VisibilityArgument(viewer)).Scan(&readable)
	return readable, err
}

// readerVisibility is the read rule of the record rule takes its reader from: a clause over the
// subject ($1) and the caller's visibility ($2), and the subject from r's path or the write's
// input, and false for a rule that reads no record.
func readerVisibility(r *http.Request, rule readerRule, input any) (clause string, subject any, ok bool) {
	key, id := r.PathValue("key"), r.PathValue("id")
	switch rule {
	case readerNewIssue:
		create, _ := input.(createIssueInput)
		return access.ProjectClause("$1::text", "$2"), strings.TrimSpace(create.Project), true
	case readerIssue, readerMessage:
		return access.IssueProjectClause("$1::text", "$2"), key, true
	case readerProject:
		return access.ProjectClause("$1::text", "$2"), key, true
	case readerNewAsk, readerComment:
		if key != "" {
			return access.IssueProjectClause("$1::text", "$2"), key, true
		}
		return `exists (select 1 from artifacts ar where ar.id = $1::uuid and ` + access.DocumentClause("ar", "$2") + `)`, id, true
	case readerDocument:
		return `exists (select 1 from artifacts ar where ar.id = $1::uuid and ` + access.DocumentClause("ar", "$2") + `)`, id, true
	case readerConversation:
		return `exists (select 1 from (` + conversationRoot + `) m where ` + access.MessageClause("m", "$2") + `)`, "session:" + r.PathValue("session_id"), true
	case readerAsk, readerAskReply:
		return `exists (select 1 from asks a where a.id = $1::uuid and ` +
			access.ItemOwnerClause("a.issue_key", "coalesce(a.artifact_id, a.block_artifact_id)", "$2") + `)`, id, true
	case readerCommentReply, readerCommentEdit:
		return `exists (select 1 from comments c where c.id = $1::uuid and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$2") + `)`, id, true
	case readerMessageReply, readerMessageEdit:
		return `exists (select 1 from messages m where m.id = $1::uuid and ` + access.MessageClause("m", "$2") + `)`, id, true
	case readerResult:
		return `exists (select 1 from check_results c where c.id = $1::uuid and ` + access.IssueProjectClause("c.issue_key", "$2") + `)`, id, true
	}
	return "", nil, false
}

func (s *server) writingRulesText(ctx context.Context, rule readerRule, reader string, caller model.Actor, mayReadWords bool) (string, error) {
	var text strings.Builder
	for _, extra := range s.deps.WritingRules.Extra {
		var section string
		var err error
		switch extra {
		case reviewer.RuleReaderWords:
			if reader == "" || !mayReadWords {
				continue
			}
			visible, readErr := s.readerWordsVisibleTo(ctx, caller)
			if readErr != nil {
				return "", readErr
			}
			words, readErr := s.deps.Store.ReaderWords(ctx, model.CanonicalLogin(reader), time.Time{}, visible)
			if readErr != nil {
				return "", readErr
			}
			if len(words) == 0 {
				continue
			}
			names := make([]string, len(words))
			for i, word := range words {
				names[i] = word.Word
			}
			section, err = reviewer.WrittenReaderWords(reader, names)
		case reviewer.RuleAskParts:
			if rule != readerNewAsk && rule != readerAsk {
				continue
			}
			section, err = reviewer.WrittenAskParts()
		}
		if err != nil {
			return "", err
		}
		if section != "" {
			if text.Len() == 0 {
				text.Grow(len(writingRulesBase) + 1 + len(section))
				text.WriteString(writingRulesBase)
			}
			text.WriteString("\n")
			text.WriteString(section)
		}
	}
	if text.Len() == 0 {
		return writingRulesBase, nil
	}
	return text.String(), nil
}

func pendingWriteInput(rule readerRule, body json.RawMessage) (any, error) {
	switch rule {
	case readerNewIssue:
		return decodedAs[createIssueInput](body)
	case readerNewAsk:
		return decodedAs[createAskInput](body)
	case readerComment:
		return decodedAs[commentInput](body)
	case readerMessage:
		return decodedAs[createMessageInput](body)
	}
	return nil, nil
}

func decodedAs[T any](body json.RawMessage) (any, error) {
	var input T
	if err := json.Unmarshal(body, &input); err != nil {
		return input, err
	}
	if checked, ok := any(&input).(interface{ validateJSONBody([]byte) error }); ok {
		return input, checked.validateJSONBody(body)
	}
	return input, nil
}

type pendingWriteKey struct{}
type pendingWriteMatch struct {
	request *http.Request
	route   apiRoute
}

// The mux takes its patterns and reader policies from the current declarations, at both
// versions. Its handlers only return metadata. None can run a write.
var pendingWriteRoutes = sync.OnceValue(func() *http.ServeMux {
	mux := http.NewServeMux()
	for _, route := range (&server{}).routes() {
		if route.Writing.Reader == "" {
			continue
		}
		mux.HandleFunc(route.Method+" "+route.Pattern, func(_ http.ResponseWriter, r *http.Request) {
			if match, ok := r.Context().Value(pendingWriteKey{}).(*pendingWriteMatch); ok {
				match.request, match.route = r, route
			}
		})
	}
	return mux
})

func pendingWriteRequest(original *http.Request, route string, body json.RawMessage) (*http.Request, apiRoute) {
	method, target, found := strings.Cut(strings.TrimSpace(route), " ")
	if !found {
		return nil, apiRoute{}
	}
	parsed, err := url.ParseRequestURI(strings.TrimSpace(target))
	if err != nil || parsed.IsAbs() || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/") {
		return nil, apiRoute{}
	}
	// The target is matched by its path alone: the request keeps no query of the target's, so the
	// target route reads none.
	pathOnly := &url.URL{Path: parsed.Path, RawPath: parsed.RawPath}
	match := &pendingWriteMatch{}
	request := original.Clone(context.WithValue(original.Context(), pendingWriteKey{}, match))
	request.Method, request.URL, request.RequestURI = method, pathOnly, pathOnly.String()
	request.Body, request.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	request.Header.Set("Content-Type", "application/json")
	// The computation's own key is no key of the target's: a target gate that defers to the keyed
	// layer would otherwise find this request's claim and pass it unjudged.
	request.Header.Del(contracts.IdempotencyKeyHeader)
	pendingWriteRoutes().ServeHTTP(discardedRulesAnswer{}, request)
	return match.request, match.route
}

type discardedRulesAnswer struct{}

func (discardedRulesAnswer) Header() http.Header         { return http.Header{} }
func (discardedRulesAnswer) Write(b []byte) (int, error) { return len(b), nil }
func (discardedRulesAnswer) WriteHeader(int)             {}
