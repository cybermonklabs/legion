//go:build testhooks

package legion_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// eventfulReplay runs atReplay once, inside a replay.
type eventfulReplay struct {
	*agentstream.Memory
	atReplay func()
	asked    atomic.Int32
}

func (source *eventfulReplay) Replay(ctx context.Context, sessionID string) (agentstream.Frame, error) {
	source.asked.Add(1)
	runOnce(&source.atReplay)
	return source.Memory.Replay(ctx, sessionID)
}

// recordAgainRuns records a run of againStays and one of againUnplaced on the issue of SEEN. Only the live view of againStays
// answers.
func recordAgainRuns(t *testing.T, f *routedrives.SightFixture) *eventfulReplay {
	t.Helper()
	daemon := testserver.NewBrokerCaller(t)
	token := "steps-daemon-" + daemon.Jkt
	f.Rig.Broker.Says(token, testserver.LiveDaemonTokenOf(daemon.Jkt, apitest.SightSeen))
	for index, session := range []string{againStays, againUnplaced} {
		started := apitest.StepStart.Add(time.Duration(index) * time.Hour)
		run := apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(apitest.SightSeen)), map[string]any{
			"session": session, "started_at": started, "ended_at": started.Add(time.Minute), "result": "passed"})
		apitest.WantStatus(t, "record a run of "+session, f.Rig.Serve(daemon.Presenting(t, http.MethodPut,
			"/api/v1/issues/"+f.Seen.Issue+"/steps/"+uuid.NewString(), token, run)), http.StatusOK)
		apitest.SeedExec(t, f.Rig.Database, "leave the session the project that it had", `delete from session_projects where session_id = $1 and project_key = $2`, session, apitest.SightSeen)
	}
	source := &eventfulReplay{Memory: agentstream.NewMemory()}
	source.SetReplay(againStays, agentstream.Frame(`{"v":1,"type":"replay","frames":[]}`))
	api.ServerDepsForTest(f.Rig.Served).AgentStream = source
	return source
}

var readsOfConversations = []string{"/api/v1/issues/{key}/steps", "/api/v2/issues/{key}/runs?include=conversation_sessions"}

func recordFirstMessage(t *testing.T, f *routedrives.SightFixture) {
	t.Helper()
	message := uuid.NewString()
	apitest.SeedExec(t, f.Rig.Database, "the first message to the session", `insert into comments (id, issue_key, author, body)
		values ($1, $2, '{"kind":"user","id":"alice"}', 'A first message.')`, message, f.Seen.Issue)
	apitest.SeedExec(t, f.Rig.Database, "the message's mention of the session", `insert into comment_mentions (comment_id, target, delivery)
		values ($1, 'session:' || $2::text, 'steer')`, message, againStays)
}

func makeTheMembersOwn(t *testing.T, f *routedrives.SightFixture) {
	t.Helper()
	apitest.SeedExec(t, f.Rig.Database, "place the session in SEEN", `update session_projects set project_key = $2 where session_id = $1`, againStays, apitest.SightSeen)
	apitest.SeedExec(t, f.Rig.Database, "tie the session to the member", `insert into session_owners (session_id, login) values ($1, $2)`, againStays, apitest.SightOutsider)
}

func memberOfAnotherKind(t *testing.T, f *routedrives.SightFixture) {
	t.Helper()
	apitest.AccessWrite(t, f.Rig.Database, "change the kind of the member", func(tx pgx.Tx) error {
		_, err := access.SetMemberKind(t.Context(), tx, apitest.SightOutsider, model.MemberRestricted)
		return err
	})
	api.ServerSocketAccessForTest(f.Rig.Served).Invalidate()
}

func TestAV1ReadAsksAgainAfterAWaitAllThatItAskedBeforeIt(t *testing.T) {
	t.Parallel()
	requireReadsAskAgain(t, "/api/v1")
}

func TestAV2ReadAsksAgainAfterAWaitAllThatItAskedBeforeIt(t *testing.T) {
	t.Parallel()
	requireReadsAskAgain(t, "/api/v2")
}

func requireReadsAskAgain(t *testing.T, version string) {
	t.Helper()
	const bindings, series, replay, followers, unlisted, unanswered = "the bindings", "the series", "the replay", "the followers", "the session of a request", "the followers, which fail"
	const otherKind, otherProject, twoProjects = "the kind", "the project", "two projects"
	each := "id=" + strings.Join([]string{againLeaves, againStays, againTwice, againUnplaced}, "&id=")
	type read struct{ target, change, during string }
	reads := []read{
		{"/api/v1/agents/known?" + each, otherKind, bindings}, {"/api/v2/known-sessions?" + each, otherKind, bindings},
	}
	for _, target := range readsOfConversations {
		reads = append(reads, read{target, otherKind, bindings}, read{target, otherKind, replay}, read{target, otherProject, bindings}, read{target, otherProject, replay})
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		reads = append(reads, read{version + "/agents", otherKind, bindings}, read{version + "/agents/states?" + each, otherKind, bindings},
			read{version + "/agents/pods?" + each, otherKind, bindings}, read{version + "/agents/pods?" + each, otherKind, series},
			read{version + "/issues/{key}/subscribers", otherKind, bindings}, read{version + "/issues/{key}/subscribers", twoProjects, bindings},
			read{version + "/artifacts/{id}/subscribers", otherProject, bindings},
			read{version + "/issues/{key}/subscribers", otherKind, followers}, read{version + "/issues/{key}/subscribers", otherProject, followers},
			read{version + "/issues/{key}/subscribers", otherKind, unlisted}, read{version + "/issues/{key}/subscribers", otherProject, unlisted},
			read{version + "/issues/{key}/subscribers", otherProject, unanswered},
			read{version + "/artifacts/{id}/subscribers", otherKind, followers}, read{version + "/artifacts/{id}/subscribers", otherProject, followers})
	}
	for _, asked := range reads {
		if !strings.HasPrefix(asked.target, version) {
			continue
		}
		t.Run(asked.target+", "+asked.change+", "+asked.during, func(t *testing.T) {
			t.Parallel()
			reader := &eventfulPodReader{}
			f, _, turn := newAgainRig(t, reader, nil)
			source := recordAgainRuns(t, f)
			change := turn
			switch asked.change {
			case otherKind:
				testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, apitest.SightOutsider, "full", apitest.SightSeen)
				change = func() { memberOfAnotherKind(t, f) }
				if asked.during == bindings && slices.Contains(readsOfConversations, asked.target) {
					recordFirstMessage(t, f)
					makeTheMembersOwn(t, f)
				}
			case twoProjects:
				apitest.SeedExec(t, f.Rig.Database, "move a session", `update session_projects set project_key = $2 where session_id = $1`, againTwice, apitest.SightHidden)
				change = func() {
					f.HiddenNoLonger(t)
					turn()
				}
			}
			target := ofSeen(f, asked.target)
			listener := listenTo(f)
			if asked.during == unlisted {
				apitest.WantStatus(t, "ask for the end of a subscription", apitest.DispatchRequest(t, f.Rig.Handler, http.MethodDelete,
					"/api/v2/issues/"+f.Seen.Issue+"/subscribers/"+againLeaves, nil, apitest.SightOutsider), http.StatusAccepted)
				listener.unlisted = againLeaves
			}
			get := func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, apitest.SightOutsider)
			}
			before := get().Body.String()
			if !strings.Contains(before, `"`+againStays+`"`) || strings.Contains(before, `"`+againTwice+`"`) {
				t.Fatalf("UNKNOWN: before the change GET %s answers %s, want %s in it and not %s", target, before, againStays, againTwice)
			}
			seriesBefore, replaysBefore, happened := len(reader.Asked), source.asked.Load(), false
			event := func() {
				change()
				happened = true
			}
			switch asked.during {
			case bindings:
				reader.atBindings = event
			case series:
				reader.atSeries = event
			case replay:
				source.atReplay = event
			case followers:
				reader.BindingsInMemory = true
				listener.atFollowers = event
			case unlisted:
				reader.BindingsInMemory = true
				listener.atUnlisted = event
			case unanswered:
				reader.BindingsInMemory = true
				listener.atFollowers, listener.unanswered = event, envoy.ErrUnavailable
			}
			answer := get()
			if !happened {
				t.Fatalf("UNKNOWN: GET %s did not make the wait that the change happens in", target)
			}
			if asked.change == otherKind && asked.during == bindings && (len(reader.Asked) > seriesBefore || source.asked.Load() > replaysBefore) {
				t.Errorf("GET %s goes on to ask for the series or for a replay, want it to ask first what it asked before the wait", target)
			}
			if next := get(); answer.Code != next.Code || answer.Body.String() != next.Body.String() {
				t.Errorf("GET %s answers %d %s after the wait, want what the next read answers: %d %s", target, answer.Code, answer.Body, next.Code, next.Body)
			} else if next.Body.String() == before {
				t.Fatalf("UNKNOWN: GET %s answers %s before the change and after it", target, before)
			}
		})
	}
}

func TestASendAsksAgainAfterAWaitAllThatItAskedBeforeIt(t *testing.T) {
	t.Parallel()
	reader := &eventfulPodReader{}
	f, _, _ := newAgainRig(t, reader, nil)
	testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, apitest.SightOutsider, "full", apitest.SightSeen)
	send := func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, "/api/v2/broadcasts", map[string]any{
			"body": "Which of you holds the lock?", "delivery": "btw", "session_ids": []string{againStays, againTwice, againUnplaced}}, apitest.SightOutsider)
	}
	sent := func() (to []string) {
		rows, err := f.Rig.Database.Pool.Query(t.Context(), `select 'session:' || direct_session_id from comments where broadcast_id is not null order by direct_session_id`)
		if err == nil {
			to, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			t.Fatalf("read the copies of the broadcasts: %v", err)
		}
		return to
	}
	apitest.WantStatus(t, "a broadcast before the change", send(), http.StatusCreated)
	before := sent()
	if !slices.Equal(before, []string{"session:" + againStays}) {
		t.Fatalf("UNKNOWN: before the change the broadcast goes to %v, want %s alone", before, againStays)
	}
	happened := false
	reader.atBindings = func() {
		memberOfAnotherKind(t, f)
		happened = true
	}
	answer := send()
	if !happened {
		t.Fatal("UNKNOWN: the send did not make the wait that the change happens in")
	}
	if next := send(); answer.Code != next.Code || answer.Body.String() != next.Body.String() || !slices.Equal(sent(), before) {
		t.Errorf("POST /api/v2/broadcasts answers %d %s after the wait and the copies go to %v, want what the next send answers and no copy: %d %s",
			answer.Code, answer.Body, sent(), next.Code, next.Body)
	}
}

func ofSeen(f *routedrives.SightFixture, target string) string {
	return strings.NewReplacer("{key}", f.Seen.Issue, "{id}", f.Seen.Document).Replace(target)
}

// ownerReads counts the checks of an issue or a document by routing.SightPath, and the reads of an issue with its project.
type ownerReads struct{ count atomic.Int32 }

func (reads *ownerReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.Contains(query.SQL, "join public.projects p on p.key = i.project_key") ||
		strings.HasSuffix(query.SQL, " from issues i where i.key = $1") || strings.HasSuffix(query.SQL, " from artifacts a where a.id = $1") {
		reads.count.Add(1)
	}
	return ctx
}

func (*ownerReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAMessageToAnAgentAsksAgainAfterAWaitAsTheNextOneDoes(t *testing.T) {
	t.Parallel()
	for name, project := range map[string]string{"the session in no project": "", "the session signed in to a project": apitest.SightSeen} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reader := &eventfulPodReader{}
			f, _, _ := newAgainRig(t, reader, nil)
			reader.BindingsField[againUnplaced] = podview.Binding{Pod: "example-pod-d", Owner: apitest.SightOutsider}
			testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, apitest.SightOutsider, "full", apitest.SightSeen)
			api.ServerDepsForTest(f.Rig.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
				return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: f.Rig.Database}, ids)
			}
			send := func() (known bool, sessions []string) {
				t.Helper()
				told := apitest.DecodeBody[struct {
					Recipients model.WriteRecipients `json:"write_recipients"`
				}](t, apitest.WantStatus(t, "a message to "+againUnplaced, apitest.PostAgentMessage(t, f.Rig.Handler, againUnplaced,
					map[string]any{"body": "Do you hold the lock?", "delivery": "btw"}, apitest.SightOutsider), http.StatusCreated)).Recipients
				for _, item := range told.Items {
					sessions = append(sessions, item.ID)
				}
				return told.Known, sessions
			}
			if known, sessions := send(); !known || !slices.Contains(sessions, againUnplaced) {
				t.Fatalf("UNKNOWN: before the change a message answers the recipients %v, known %t, want %s and that they are known", sessions, known, againUnplaced)
			}
			happened := false
			reader.atBindings = func() {
				memberOfAnotherKind(t, f)
				if project != "" {
					apitest.SeedExec(t, f.Rig.Database, "sign the session in", `insert into agent_sessions (id, target_project_keys) values ($1, array[$2]::text[])`, againUnplaced, project)
				}
				happened = true
			}
			known, sessions := send()
			if !happened {
				t.Fatal("UNKNOWN: the message did not make the wait that the change happens in")
			}
			if nextKnown, next := send(); nextKnown || known != nextKnown || !slices.Equal(sessions, next) {
				t.Errorf("after the wait a message answers the recipients %v, known %t, want those of the next one, which are not known: %v, %t", sessions, known, next, nextKnown)
			}
		})
	}
}

func TestAReadAsksForItsIssueOrDocumentOnceMoreOnlyAfterAWait(t *testing.T) {
	t.Parallel()
	for _, path := range append([]string{"/api/v1/issues/{key}/subscribers", "/api/v2/issues/{key}/subscribers",
		"/api/v1/artifacts/{id}/subscribers", "/api/v2/artifacts/{id}/subscribers"}, readsOfConversations...) {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			reader, reads := &eventfulPodReader{}, &ownerReads{}
			f, get, _ := newAgainRig(t, reader, apitest.TracePublicSocketStore(t, storetest.Open(t), reads))
			source := recordAgainRuns(t, f)
			deps := api.ServerDepsForTest(f.Rig.Served)
			var once int32
			for _, from := range []struct{ bindingsInMemory, replays bool }{{true, false}, {false, false}, {true, true}, {false, true}} {
				reader.BindingsInMemory, deps.AgentStream = from.bindingsInMemory, nil
				if from.replays {
					deps.AgentStream = source
				}
				before := reads.count.Load()
				get(ofSeen(f, path))
				got := reads.count.Load() - before
				if once == 0 {
					once = got
				}
				want, readsRunsAgain := once, slices.Contains(readsOfConversations, path)
				if !from.bindingsInMemory {
					want++
				}
				if from.replays && readsRunsAgain {
					want++
				}
				if want > once && readsRunsAgain {
					want++
				}
				if got == 0 || got != want {
					t.Errorf("GET %s, bindings from memory %t and a live view to ask %t, asks for its issue or document %d times, want %d", path, from.bindingsInMemory, from.replays, got, want)
				}
			}
		})
	}
}

func TestASessionWhoseFirstMessageArrivesDuringTheReadOfItsIssueIsNamedOnce(t *testing.T) {
	t.Parallel()
	for _, path := range readsOfConversations {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			reader := &eventfulPodReader{}
			f, get, _ := newAgainRig(t, reader, nil)
			recordAgainRuns(t, f)
			named := func() []string {
				t.Helper()
				return apitest.DecodeAnswer[struct {
					Sessions []string `json:"conversation_sessions"`
				}](t, []byte(get(ofSeen(f, path)))).Sessions
			}
			if before := named(); !slices.Equal(before, []string{againStays}) {
				t.Fatalf("UNKNOWN: before the message GET %s names %v, want %s by its live view", path, before, againStays)
			}
			happened := false
			reader.atBindings = func() {
				recordFirstMessage(t, f)
				happened = true
			}
			if after := named(); !happened || !slices.Equal(after, []string{againStays}) {
				t.Errorf("GET %s names %v (the message arrived during the read: %t), want %s once", path, after, happened, againStays)
			}
		})
	}
}
