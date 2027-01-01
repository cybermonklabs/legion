//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const transcriptPath = "/api/v2/agents/" + apitest.PlannerSessionID + "/transcript"

func TestTheTranscriptAnswersAsTheHistoryDoes(t *testing.T) {
	t.Parallel()
	const page = "{\n \"v\":1,\"kind\":\"history\",\"session_id\":\"" + apitest.PlannerSessionID +
		"\",\"frames\":[{\"kind\":\"opaque\",\"seq\":1}],\"earlier\":\"older\",\"extension\":\"kept\"}"
	var reply agentstream.Frame
	var replyError error
	var asked []string
	source := &historyTestSource{Memory: agentstream.NewMemory(), history: func(ctx context.Context, session, before string) (agentstream.Frame, error) {
		if _, bounded := ctx.Deadline(); !bounded {
			t.Error("the session was asked without a deadline")
		}
		asked = append(asked, session+" "+before)
		return reply, replyError
	}}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	for _, answer := range []struct {
		name, reply string
		err         error
	}{
		{name: "a page", reply: page},
		{name: "an empty page", reply: apitest.AgentHistoryEmptyPage},
		{name: "a piece of a picture", reply: strings.Replace(apitest.AgentHistoryEmptyPage, `"frames":[]`, `"frames":[],"image":{"data":"QUJD","next":"piece"}`, 1)},
		{name: "a page that is not valid", reply: `{"v":1,"kind":"history","frames":[]}`},
		{name: "nothing"},
		{name: "no answer in time", err: context.DeadlineExceeded},
		{name: "a failure of the relay", err: errors.New("private source diagnostic")},
	} {
		reply, replyError = agentstream.Frame(answer.reply), answer.err
		for _, before := range []string{"cursor", contracts.AgentStreamHistoryProbe} {
			for _, header := range [][]string{nil, {"true"}, {"false"}, {"true", "true"}} {
				asked = nil
				query := "?before=" + before
				history := historyRequest(t, handler, "/api/v2"+apitest.AgentHistoryPath+query, header...)
				transcript := historyRequest(t, handler, transcriptPath+query, header...)
				if transcript.Code != history.Code || transcript.Body.String() != history.Body.String() {
					t.Errorf("%s, before=%s and the probe header %q: the transcript answers %d %s, want %d %s",
						answer.name, before, header, transcript.Code, transcript.Body, history.Code, history.Body)
				}
				for _, name := range []string{"Content-Type", "Cache-Control"} {
					if got, want := transcript.Header().Values(name), history.Header().Values(name); !slices.Equal(got, want) {
						t.Errorf("%s, before=%s and the probe header %q: %s = %q, want %q", answer.name, before, header, name, got, want)
					}
				}
				if want := apitest.PlannerSessionID + " " + before; !slices.Equal(asked, []string{want, want}) {
					t.Errorf("%s, before=%s: the session was asked %q, want %q from each address", answer.name, before, asked, want)
				}
			}
		}
	}
	if source.Watches(apitest.PlannerSessionID) != 0 || source.Viewers(apitest.PlannerSessionID) != 0 {
		t.Error("a read of the transcript attached a viewer to the session")
	}
}

func TestTheTranscriptIsReadBackToItsStartByTheCursorOfEachPage(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	page := func(words, earlier string) string {
		return `{"v":1,"kind":"history","session_id":"` + apitest.PlannerSessionID + `","frames":[{"kind":"message","text":"` + words + `"}]` + earlier + `}`
	}
	pages := map[string]string{
		"from the live view":  page("the third turn", `,"earlier":"the second +/& page"`),
		"the second +/& page": page("the second turn", `,"earlier":"the first page"`),
		"the first page":      page("the first turn", ""),
	}
	for before, held := range pages {
		source.SetHistory(apitest.PlannerSessionID, before, agentstream.Frame(held))
	}
	var read []string
	for before := "from the live view"; before != "" && len(read) < len(pages); {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, transcriptPath+"?before="+url.QueryEscape(before), nil, "alice")
		apitest.RequireHistoryPage(t, response, pages[before])
		answer := apitest.DecodeBody[struct {
			Frames  []struct{ Text string } `json:"frames"`
			Earlier string                  `json:"earlier"`
		}](t, response)
		read = append(read, answer.Frames[0].Text)
		before = answer.Earlier
	}
	if want := []string{"the third turn", "the second turn", "the first turn"}; !slices.Equal(read, want) {
		t.Errorf("the pages hold %q, want %q", read, want)
	}
}

func TestATranscriptOfASessionThatHasEndedIsRefusedAsOneThatGivesNoAnswer(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	source.SetHistory(apitest.PlannerSessionID, "cursor", agentstream.Frame(apitest.AgentHistoryEmptyPage))
	apitest.RequireHistoryPage(t, historyRequest(t, handler, transcriptPath+"?before=cursor"), apitest.AgentHistoryEmptyPage)
	source.SetHistory(apitest.PlannerSessionID, "cursor", nil)
	requireHistoryRefusal(t, historyRequest(t, handler, transcriptPath+"?before=cursor"), apicode.AgentHistoryNoAnswer)
}

func TestTheTranscriptRefusesWithTheSharedCodesAndTheHistoryKeepsItsOwn(t *testing.T) {
	t.Parallel()
	asked := 0
	source := &historyTestSource{Memory: agentstream.NewMemory(), history: func(_ context.Context, _, before string) (agentstream.Frame, error) {
		asked++
		if before == "failed" {
			return nil, errors.New("private source diagnostic")
		}
		return nil, agentstream.ErrNoResponder
	}}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	unrelayed, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	longest := strings.Repeat("é", contracts.AgentStreamHistoryCursorBytes/2)
	for _, refused := range []struct {
		name, session, query string
		handler              http.Handler
		code, history        apicode.Code
		asks                 int
	}{
		{name: "a session_id that is no UUID", session: "no-session", query: "?before=cursor", code: apicode.InvalidInput, history: apicode.SessionIDInput},
		{name: "a blank session_id", session: "%20", query: "?before=cursor", code: apicode.InvalidInput, history: apicode.SessionIDInput},
		{name: "an empty before", query: "?before=", code: apicode.InvalidInput, history: apicode.InvalidQuery},
		{name: "a before that is not UTF-8", query: "?before=%ff", code: apicode.InvalidInput, history: apicode.InvalidQuery},
		{name: "a before past its bound", query: "?before=" + url.QueryEscape(longest+"!"), code: apicode.CapExceeded, history: apicode.InvalidQuery},
		{name: "no before", code: apicode.InvalidQuery, history: apicode.InvalidQuery},
		{name: "two befores", query: "?before=cursor&before=other", code: apicode.InvalidQuery, history: apicode.InvalidQuery},
		{name: "a parameter that the route does not have", query: "?before=cursor&limit=5", code: apicode.QueryKeyUnknown, history: apicode.QueryKeyUnknown},
		{name: "a session that gives no answer to the longest before", query: "?before=" + url.QueryEscape(longest), code: apicode.AgentHistoryNoAnswer, history: apicode.AgentHistoryNoAnswer, asks: 2},
		{name: "a relay that fails", query: "?before=failed", code: apicode.StreamUnavailable, history: apicode.StreamUnavailable, asks: 2},
		{name: "a deployment without the relay", query: "?before=cursor", handler: unrelayed, code: apicode.StreamUnavailable, history: apicode.StreamUnavailable},
	} {
		t.Run(refused.name, func(t *testing.T) {
			asked = 0
			if refused.handler == nil {
				refused.handler = handler
			}
			if refused.session == "" {
				refused.session = apitest.PlannerSessionID
			}
			at := "/api/v2/agents/" + refused.session
			transcript := historyRequest(t, refused.handler, at+"/transcript"+refused.query)
			requireHistoryRefusal(t, transcript, refused.code)
			if strings.Contains(transcript.Body.String(), "private source diagnostic") {
				t.Error("the refusal shows the words of the relay's failure")
			}
			history := historyRequest(t, refused.handler, at+"/stream/history"+refused.query)
			requireHistoryRefusal(t, history, refused.history)
			_, got := testserver.RefusalOf(t, transcript)
			if _, want := testserver.RefusalOf(t, history); got != want {
				t.Errorf("the transcript says %q, want the words of the history, %q", got, want)
			}
			if asked != refused.asks {
				t.Errorf("the two reads asked the session %d times, want %d", asked, refused.asks)
			}
		})
	}
}

func TestTheTranscriptKeepsTheSightWordOfTheHistory(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	source.SetHistory(apitest.PlannerSessionID, "cursor", agentstream.Frame(apitest.AgentHistoryEmptyPage))
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{AgentStream: source}), nil)
	apitest.SeedExec(t, f.Rig.Database, "place the session in the visible project", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		apitest.PlannerSessionID, apitest.SightSeen)
	read := func(login string) (status int, code string) {
		response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, transcriptPath+"?before=cursor", nil, login)
		if response.Code == http.StatusOK {
			return response.Code, ""
		}
		code, _ = testserver.RefusalOf(t, response)
		return response.Code, code
	}
	if status, code := read(apitest.SightOutsider); status != http.StatusOK {
		t.Errorf("%s is answered %d %s, want 200", apitest.SightOutsider, status, code)
	}
	if status, code := read(apitest.SightRestricted); status != http.StatusForbidden || code != apicode.RestrictedMember.Name() {
		t.Errorf("%s is answered %d %s, want 403 %s", apitest.SightRestricted, status, code, apicode.RestrictedMember.Name())
	}
}

func TestTheTranscriptAnswersAProbeAsTheHistoryDoes(t *testing.T) {
	t.Parallel()
	const unsupported = `{"v":1,"kind":"history","session_id":"` + apitest.PlannerSessionID + `","frames":[],"supported":false}`
	source := agentstream.NewMemory()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	for _, address := range []string{"/api/v2" + apitest.AgentHistoryPath, transcriptPath} {
		target := address + "?before=" + contracts.AgentStreamHistoryProbe
		source.SetHistory(apitest.PlannerSessionID, contracts.AgentStreamHistoryProbe, nil)
		silent := historyRequest(t, handler, target, "true")
		if silent.Code != http.StatusOK || strings.TrimSpace(silent.Body.String()) != unsupported || silent.Header().Get("Cache-Control") != "private, no-store" {
			t.Errorf("%s with the header and no answer: %d %s with %v, want 200 %s, private, no-store", target, silent.Code, silent.Body, silent.Header(), unsupported)
		}
		requireHistoryRefusal(t, historyRequest(t, handler, target), apicode.AgentHistoryNoAnswer)
		requireHistoryRefusal(t, historyRequest(t, handler, address+"?before=cursor", "true"), apicode.AgentHistoryNoAnswer)
		source.SetHistory(apitest.PlannerSessionID, contracts.AgentStreamHistoryProbe, agentstream.Frame(apitest.AgentHistoryEmptyPage))
		apitest.RequireHistoryPage(t, historyRequest(t, handler, target, "true"), apitest.AgentHistoryEmptyPage)
		apitest.RequireHistoryPage(t, historyRequest(t, handler, target), apitest.AgentHistoryEmptyPage)
	}
}

func TestTheTranscriptGivesAPictureInPiecesAsTheHistoryDoes(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	cursor := func(offset string) string {
		body := `~` + offset + `:["call_1+/=& é",0,"digest_-"].`
		return body + strings.Repeat("s", contracts.AgentStreamHistoryCursorBytes-len(body))
	}
	half := strings.Repeat("QUJD", (contracts.AgentStreamHistoryBytes-1024)/4)
	piece := func(data, next string) string {
		image := map[string]string{"data": data}
		if next != "" {
			image["next"] = next
		}
		held, err := json.Marshal(map[string]any{"v": contracts.AgentStreamProtocol, "kind": "history", "session_id": apitest.PlannerSessionID, "frames": []any{}, "image": image})
		if err != nil {
			t.Fatal(err)
		}
		return string(held)
	}
	pieces := map[string]string{cursor("0"): piece(half, cursor("2")), cursor("2"): piece("REVG", "")}
	for before, held := range pieces {
		source.SetHistory(apitest.PlannerSessionID, before, agentstream.Frame(held))
	}
	for _, address := range []string{"/api/v2" + apitest.AgentHistoryPath, transcriptPath} {
		picture, reads := "", 0
		for before := cursor("0"); before != "" && reads < len(pieces); reads++ {
			response := historyRequest(t, handler, address+"?before="+url.QueryEscape(before))
			apitest.RequireHistoryPage(t, response, pieces[before])
			answer := apitest.DecodeBody[struct {
				Image struct{ Data, Next string } `json:"image"`
			}](t, response)
			picture += answer.Image.Data
			before = answer.Image.Next
		}
		if picture != half+"REVG" || reads != len(pieces) {
			t.Errorf("%s gives a picture of %d characters in %d pieces, want %d in %d", address, len(picture), reads, len(half)+4, len(pieces))
		}
	}
}
