//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func requireHistoryRefusal(t *testing.T, response *httptest.ResponseRecorder, code apicode.Code) {
	t.Helper()
	if got, _ := testserver.RefusalOf(t, response); response.Code != code.Status() || got != code.Name() {
		t.Fatalf("answered %d %s, want %d %s", response.Code, response.Body, code.Status(), code.Name())
	}
}

func historyRequest(t *testing.T, handler http.Handler, target string, probeHeader ...string) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
	for _, value := range probeHeader {
		request.Header.Add(contracts.DispatchAgentHistoryProbeHeader, value)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestAgentStreamHistoryProbeRequiresARelay(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := historyRequest(t, handler, version+apitest.AgentHistoryPath+"?before=probe", "true")
		requireHistoryRefusal(t, response, apicode.StreamUnavailable)
	}
}

type historyTestSource struct {
	*agentstream.Memory
	history   func(context.Context, string, string) (agentstream.Frame, error)
	interrupt func(turnID string) (agentstream.Frame, error)
	set       func(value string) error
	takeBack  func(turn string) ([]string, error)
	leaving   func()
}

func (s *historyTestSource) TakeBack(ctx context.Context, sessionID, turn string, seq int64, writer string) ([]string, error) {
	if s.takeBack == nil {
		return s.Memory.TakeBack(ctx, sessionID, turn, seq, writer)
	}
	return s.takeBack(turn)
}

func (s *historyTestSource) Set(ctx context.Context, sessionID, setting, value, writer string) error {
	if s.set == nil {
		return s.Memory.Set(ctx, sessionID, setting, value, writer)
	}
	return s.set(value)
}

func (s *historyTestSource) Subscribe(sessionID string, deliver func(agentstream.Frame)) (func(), error) {
	unsubscribe, err := s.Memory.Subscribe(sessionID, deliver)
	if s.leaving == nil {
		return unsubscribe, err
	}
	return func() {
		s.leaving()
		unsubscribe()
	}, err
}

func (s *historyTestSource) History(ctx context.Context, sessionID, before string) (agentstream.Frame, error) {
	return s.history(ctx, sessionID, before)
}

func (s *historyTestSource) Interrupt(send, reply context.Context, sessionID, turnID, writer string) (agentstream.Frame, error) {
	if s.interrupt == nil {
		return s.Memory.Interrupt(send, reply, sessionID, turnID, writer)
	}
	return s.interrupt(turnID)
}

// The probe header changes only a probe's answer: a read of any other cursor that carries it
// reaches the session and answers as it would without it, a missing, timed-out or invalid reply
// still 409 AGENT_HISTORY_NO_ANSWER.
func TestAgentStreamHistoryPageReadKeepsItsAnswersUnderTheProbeHeader(t *testing.T) {
	t.Parallel()
	const page = `{"v":1,"kind":"history","session_id":"` + apitest.PlannerSessionID +
		`","frames":[{"kind":"opaque","seq":1}],"earlier":"older"}`
	var reply agentstream.Frame
	var replyError error
	calls := 0
	source := &historyTestSource{Memory: agentstream.NewMemory(), history: func(_ context.Context, session, before string) (agentstream.Frame, error) {
		calls++
		if session != apitest.PlannerSessionID || before != "cursor" {
			t.Errorf("history requested (%q, %q), want (%q, cursor)", session, before, apitest.PlannerSessionID)
		}
		return reply, replyError
	}}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	replies := []struct {
		name  string
		reply string
		err   error
	}{
		{name: "no responder", err: agentstream.ErrNoResponder},
		{name: "deadline", err: context.DeadlineExceeded},
		{name: "invalid reply", reply: `{"v":1,"kind":"history","frames":[]}`},
		{name: "empty reply"},
		{name: "valid page", reply: page},
		{name: "relay failure", err: errors.New("private source diagnostic")},
	}
	versions := []string{"/api/v1", "/api/v2"}
	for _, test := range replies {
		reply, replyError = agentstream.Frame(test.reply), test.err
		for _, version := range versions {
			t.Run(test.name+"/"+version, func(t *testing.T) {
				response := historyRequest(t, handler, version+apitest.AgentHistoryPath+"?before=cursor", "true")
				switch test.name {
				case "relay failure":
					requireHistoryRefusal(t, response, apicode.StreamUnavailable)
				case "valid page":
					apitest.RequireHistoryPage(t, response, page)
				default:
					requireHistoryRefusal(t, response, apicode.AgentHistoryNoAnswer)
				}
			})
		}
	}
	if want := len(replies) * len(versions); calls != want {
		t.Fatalf("page reads under the probe header reached history %d times, want %d", calls, want)
	}
}

func TestAgentStreamHistoryProbeAnswersUnsupportedUnderTheProbeHeader(t *testing.T) {
	t.Parallel()
	const page = "{\n \"v\":1,\"kind\":\"history\",\"session_id\":\"" + apitest.PlannerSessionID +
		"\",\"frames\":[],\"supported\":true,\"extension\":\"kept\"}"
	const unsupported = `{"v":1,"kind":"history","session_id":"` + apitest.PlannerSessionID + `","frames":[],"supported":false}` + "\n"
	var reply agentstream.Frame
	var replyError error
	source := &historyTestSource{Memory: agentstream.NewMemory(), history: func(ctx context.Context, session, before string) (agentstream.Frame, error) {
		if session != apitest.PlannerSessionID || before != "probe" {
			t.Errorf("history requested (%q, %q), want (%q, probe)", session, before, apitest.PlannerSessionID)
		}
		if _, bounded := ctx.Deadline(); !bounded {
			t.Error("probe request did not have a deadline")
		}
		return reply, replyError
	}}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	for _, test := range []struct {
		name  string
		reply string
		err   error
	}{
		{name: "no responder", err: agentstream.ErrNoResponder},
		{name: "deadline", err: context.DeadlineExceeded},
		{name: "invalid reply", reply: `{"v":1,"kind":"history","frames":[]}`},
		{name: "empty reply"},
		{name: "valid page", reply: page},
		{name: "empty page", reply: apitest.AgentHistoryEmptyPage},
		{name: "relay failure", err: errors.New("private source diagnostic")},
	} {
		reply, replyError = agentstream.Frame(test.reply), test.err
		for _, version := range []string{"/api/v1", "/api/v2"} {
			for _, header := range []struct {
				name   string
				values []string
				optIn  bool
			}{
				{name: "no header"},
				{name: "header false", values: []string{"false"}},
				{name: "header true", values: []string{"true"}, optIn: true},
			} {
				t.Run(test.name+"/"+version+"/"+header.name, func(t *testing.T) {
					response := historyRequest(t, handler, version+apitest.AgentHistoryPath+"?before=probe", header.values...)
					switch {
					case test.name == "relay failure":
						requireHistoryRefusal(t, response, apicode.StreamUnavailable)
						if strings.Contains(response.Body.String(), "private source diagnostic") {
							t.Error("relay failure exposed the source's error text")
						}
					case test.name == "valid page" || test.name == "empty page":
						apitest.RequireHistoryPage(t, response, test.reply)
					case header.optIn:
						apitest.RequireHistoryPage(t, response, unsupported)
					default:
						requireHistoryRefusal(t, response, apicode.AgentHistoryNoAnswer)
					}
				})
			}
		}
	}
	if source.Watches(apitest.PlannerSessionID) != 0 || source.Viewers(apitest.PlannerSessionID) != 0 {
		t.Fatal("a history probe must not attach a viewer")
	}
}

func TestAgentStreamHistoryRequiresTheLiveViewCredentialBeforeRequesting(t *testing.T) {
	t.Parallel()
	calls := 0
	source := &historyTestSource{Memory: agentstream.NewMemory(), history: func(context.Context, string, string) (agentstream.Frame, error) {
		calls++
		return agentstream.Frame(apitest.AgentHistoryEmptyPage), nil
	}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	person := testserver.PersonalTokenHolding(t, database, model.ScopePerson)
	scopeless := testserver.PersonalTokenHolding(t, database)
	readOnly := apitest.MintPersonalToken(t, handler, "alice", "history reader", []string{model.ScopeRead, model.ScopePerson}).Token

	for _, version := range []string{"/api/v1", "/api/v2"} {
		target := version + apitest.AgentHistoryPath + "?before=probe"
		for _, token := range []string{scopeless, "agent-token"} {
			response := apitest.BearerTokenRequest(t, handler, http.MethodGet, target, token, nil)
			requireHistoryRefusal(t, response, apicode.OAuthScopeRequired)
			if challenge := response.Header().Get("WWW-Authenticate"); !strings.Contains(challenge, `scope="person"`) {
				t.Errorf("%s challenge = %q, want the person scope", version, challenge)
			}
		}
		requireHistoryRefusal(t, apitest.BearerTokenRequest(t, handler, http.MethodGet, target, readOnly, nil), apicode.ReadOnlyToken)
	}
	if calls != 0 {
		t.Fatalf("refused credentials reached history %d times", calls)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := apitest.BearerTokenRequest(t, handler, http.MethodGet, version+apitest.AgentHistoryPath+"?before=probe", person, nil)
		apitest.RequireHistoryPage(t, response, apitest.AgentHistoryEmptyPage)
	}
	if calls != 2 {
		t.Fatalf("authorized requests reached history %d times, want 2", calls)
	}
}

func TestAgentStreamHistoryRelaysTheRequestedPageUnchanged(t *testing.T) {
	t.Parallel()
	const page = "{\n  \"frames\" : [{\"kind\":\"opaque\",\"seq\":2},{\"kind\":\"opaque\",\"seq\":1}]," +
		`"earlier":"next cursor","session_id":"` + apitest.PlannerSessionID + `","kind":"history","v":1}`
	const cursorStart = " +/& "
	before := cursorStart + strings.Repeat("é", (contracts.AgentStreamHistoryCursorBytes-len(cursorStart))/2) + "!"
	calls := 0
	source := &historyTestSource{Memory: agentstream.NewMemory(), history: func(ctx context.Context, session, cursor string) (agentstream.Frame, error) {
		calls++
		if _, bounded := ctx.Deadline(); !bounded {
			t.Error("history request did not have a deadline")
		}
		if session != apitest.PlannerSessionID || cursor != before {
			t.Errorf("history requested (%q, %q), want (%q, %q)", session, cursor, apitest.PlannerSessionID, before)
		}
		return agentstream.Frame(page), nil
	}}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, version+apitest.AgentHistoryPath, nil, "alice")
		requireHistoryRefusal(t, response, apicode.InvalidQuery)
	}
	target := "/api/v2" + apitest.AgentHistoryPath + "?before="
	for _, query := range []string{"", url.QueryEscape(before + "é"), "probe&before=second"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target+query, nil, "alice")
		requireHistoryRefusal(t, response, apicode.InvalidQuery)
	}
	if calls != 0 {
		t.Fatalf("invalid cursors reached history %d times", calls)
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target+url.QueryEscape(before), nil, "alice")
	apitest.RequireHistoryPage(t, response, page)
	if calls != 1 || source.Watches(apitest.PlannerSessionID) != 0 || source.Viewers(apitest.PlannerSessionID) != 0 {
		t.Fatal("history must request one page without attaching a viewer")
	}
}

func TestAgentStreamHistoryRejectsInvalidOrOversizeReplies(t *testing.T) {
	t.Parallel()
	const envelope = `{"v":1,"kind":"history","session_id":"` + apitest.PlannerSessionID + `",`
	source := agentstream.NewMemory()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	for name, reply := range map[string]string{
		"replay":            `{"v":1,"session_id":"` + apitest.PlannerSessionID + `","frames":[]}`,
		"another session":   strings.Replace(apitest.AgentHistoryEmptyPage, apitest.PlannerSessionID, reviewerSessionID, 1),
		"another version":   strings.Replace(apitest.AgentHistoryEmptyPage, `"v":1`, `"v":2`, 1),
		"wrong kind":        strings.Replace(apitest.AgentHistoryEmptyPage, `"history"`, `"replay"`, 1),
		"case changed":      strings.Replace(apitest.AgentHistoryEmptyPage, `"session_id"`, `"SESSION_ID"`, 1),
		"duplicate session": envelope + `"frames":[],"session_id":"` + apitest.PlannerSessionID + `"}`,
		"no frames member":  strings.TrimSuffix(envelope, ",") + `}`,
		"null frames":       envelope + `"frames":null}`,
		"non-array frames":  envelope + `"frames":{}}`,
		"malformed frame":   envelope + `"frames":[{"text":}]}`,
		"null earlier":      envelope + `"frames":[],"earlier":null}`,
		"empty earlier":     envelope + `"frames":[],"earlier":""}`,
		"too many frames":   envelope + `"frames":[` + strings.Repeat(`{},`, contracts.AgentStreamHistoryMessages) + `{}]}`,
		"array too big":     envelope + `"frames":[{"text":"` + strings.Repeat("x", contracts.AgentStreamHistoryBytes) + `"}]}`,
		"envelope too big":  envelope + `"frames":[],"extension":"` + strings.Repeat("x", 1<<20) + `"}`,
		"earlier too long":  envelope + `"frames":[],"earlier":"` + strings.Repeat("é", contracts.AgentStreamHistoryCursorBytes/2+1) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			source.SetHistory(apitest.PlannerSessionID, "cursor", agentstream.Frame(reply))
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2"+apitest.AgentHistoryPath+"?before=cursor", nil, "alice")
			requireHistoryRefusal(t, response, apicode.AgentHistoryNoAnswer)
		})
	}
}

// A session caps a text part at 16,000 UTF-16 units (capAgentStreamText), and a cap that falls
// between the two halves of an emoji keeps the first half alone, which JSON.stringify writes as
// a lone \ud83d escape. The live socket relays that frame, and the turn shows; the page that
// carries the same frame must be relayed too, or that page and every older one never load.
func TestAgentStreamHistoryRelaysAPageWhoseTextWasCutInsideAnEmoji(t *testing.T) {
	t.Parallel()
	frame := `{"v":1,"kind":"message","seq":1,"message":{"id":"u1","role":"user","at":1,"streaming":false,` +
		`"parts":[{"type":"text","text":"` + strings.Repeat("x", 15999) + `\ud83d\n… truncated"}]}}`
	page := `{"v":1,"kind":"history","session_id":"` + apitest.PlannerSessionID + `","frames":[` + frame + `],"earlier":"next"}`
	source := agentstream.NewMemory()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	source.SetHistory(apitest.PlannerSessionID, "cursor", agentstream.Frame(page))
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2"+apitest.AgentHistoryPath+"?before=cursor", nil, "alice")
	apitest.RequireHistoryPage(t, response, page)
}

func TestAgentStreamHistoryDistinguishesNoAnswerFromAnEmptyPageAndRelayFailure(t *testing.T) {
	t.Parallel()
	memory := agentstream.NewMemory()
	memory.SetResponder(apitest.PlannerSessionID, true)
	source := &historyTestSource{Memory: memory, history: func(ctx context.Context, session, cursor string) (agentstream.Frame, error) {
		switch cursor {
		case "slow":
			return nil, context.DeadlineExceeded
		case "failed":
			return nil, errors.New("private source diagnostic")
		default:
			return memory.History(ctx, session, cursor)
		}
	}}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			target := version + apitest.AgentHistoryPath + "?before="
			get := func(cursor string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodGet, target+cursor, nil, "alice")
			}
			requireHistoryRefusal(t, get("probe"), apicode.AgentHistoryNoAnswer)
			requireHistoryRefusal(t, get("cursor"), apicode.AgentHistoryNoAnswer)
			requireHistoryRefusal(t, get("slow"), apicode.AgentHistoryNoAnswer)
			failure := get("failed")
			requireHistoryRefusal(t, failure, apicode.StreamUnavailable)
			if strings.Contains(failure.Body.String(), "private source diagnostic") {
				t.Error("relay failure exposed the source's error text")
			}
			memory.SetHistory(apitest.PlannerSessionID, "probe", agentstream.Frame(apitest.AgentHistoryEmptyPage))
			apitest.RequireHistoryPage(t, get("probe"), apitest.AgentHistoryEmptyPage)
			memory.SetHistory(apitest.PlannerSessionID, "probe", nil)
		})
	}
}
