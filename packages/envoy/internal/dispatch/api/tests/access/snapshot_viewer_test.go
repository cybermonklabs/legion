//go:build testhooks

package access_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	readHidden = "session-of-the-hidden-project"
	readShown  = "session-of-the-shown-project"
)

func newSnapshotViewerRig(t *testing.T) (*testserver.PrivateProjectRig, *testserver.AnswersFixture, *testserver.AfterTheViewerRead) {
	t.Helper()
	listener, _ := apitest.NewBroadcastListener(t, `[
		{"session_id":"`+readHidden+`","title":"Hidden","capabilities":["aside","btw","steer"],"last_seen":200},
		{"session_id":"`+readShown+`","title":"Shown","capabilities":["aside","btw","steer"],"last_seen":100}
	]`)
	hook := &testserver.AfterTheViewerRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook, EnvoyURL: listener.URL, Relay: true})
	apitest.SeedSnapshotReader(t, rig.Database)
	apitest.SeedExec(t, rig.Database, "the sessions of both projects", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $5), ($3, $4, true, $5)`, readShown, apitest.BrokerTestProject, readHidden, apitest.PrivateTestProject, apitest.BrokerTestPerson)
	endSessionFill(t, rig.Database)
	return rig, &testserver.AnswersFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps, Served: rig.Served,
		Issue: rig.Issue(t, apitest.BrokerTestProject, "Read while its project moves", nil)}, hook
}

func readAcross(t *testing.T, hook *testserver.AfterTheViewerRead, rig *testserver.PrivateProjectRig, path string, change func()) *httptest.ResponseRecorder {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, rig.Served)
	hook.Act = change
	hook.Ran.Store(false)
	hook.Armed.Store(true)
	snapshots := hook.Snapshots.Load()
	across := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, apitest.SnapshotReader)
	if !hook.Ran.Load() || hook.Snapshots.Load() == snapshots {
		t.Fatalf("GET %s changed what its caller sees: %t, and opened %d snapshots, so it proves nothing",
			path, hook.Ran.Load(), hook.Snapshots.Load()-snapshots)
	}
	settled := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, apitest.SnapshotReader)
	if differences := apitest.AnswerDifferences(across, settled, strings.NewReplacer()); len(differences) > 0 {
		t.Errorf("GET %s, whose caller's projects changed before its snapshot, answers apart from the same read afterwards: %s",
			path, strings.Join(differences, "; "))
	}
	return across
}

// TestAReadGoesOnWithTheViewerOfItsSnapshot: the reader loses a project between the gate and the read's snapshot. The
// answer names neither the issue of that project that Dispatch's own comment holds, nor the session of that project that
// replied, and a list of an issue of that project answers as the gate does. A member still reads both names.
func TestAReadGoesOnWithTheViewerOfItsSnapshot(t *testing.T) {
	t.Parallel()
	const hiddenMove, shownMove, childWords = "moved from `triage` to `done`", "moved from `in_progress` to `done`", "The words of the private child."
	for _, read := range []struct{ name, path string }{
		{"a comment with its blocks", "/api/v2/comments/{comment}?include=blocks"},
		{"a comment's body", "/api/v2/comments/{comment}/body"},
		{"the kept list of a visible issue", "/api/v1/issues/{issue}/comments"},
		{"the kept list of an issue that is lost", "/api/v1/issues/{child}/comments"},
	} {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			rig, f, hook := newSnapshotViewerRig(t)
			child := rig.Issue(t, apitest.PrivateTestProject, "Private child", map[string]any{"parent": f.Issue})
			comment := testserver.StoreLegacyStatusComment(t, rig, f.Issue, fmt.Sprintf(
				"Dispatch changed the issues below, because alice's status change of %s passed `include_children`. %s\n\n- %s %s (`include_children`)\n- %s %s (`include_children`)",
				f.Issue, core.StatusChangeRuleSentence, child, hiddenMove, f.Issue, shownMove))
			const token = "a-token-of-the-hidden-writer"
			answer := apitest.LiveNamedToken(rig.Caller.Jkt)
			answer.Session, answer.Projects = hiddenWriterSession, []string{apitest.PrivateTestProject}
			rig.Broker.Says(token, answer)
			apitest.RequireTaken(t, "reply as a session of the private project", rig.Send(t, token, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments",
				map[string]any{"body": "Readable reply.", "reply_to": comment, "actor": model.Actor{Kind: "session", ID: hiddenWriterSession,
					Origin: &model.ActorOrigin{SessionTitle: hiddenWriterTitle, Cwd: hiddenWriterCwd}}}), http.StatusCreated)
			say := func(issue, words string) {
				t.Helper()
				apitest.RequireTaken(t, "comment on "+issue, rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
					map[string]any{"body": words}), http.StatusCreated)
			}
			say(child, childWords)

			path := strings.NewReplacer("{comment}", comment, "{issue}", f.Issue, "{child}", child).Replace(read.path)
			apitest.RequireTaken(t, "the read before", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, apitest.SnapshotReader), http.StatusOK)
			say(f.Issue, "One more comment.")
			say(child, "One more comment.")
			across := readAcross(t, hook, rig, path, func() {
				apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
			})
			body := across.Body.String()
			for _, secret := range []string{child, hiddenMove, hiddenWriterSession, hiddenWriterTitle, childWords} {
				if strings.Contains(body, secret) {
					t.Errorf("GET %s names %q of a project that its reader lost before the snapshot: %s", path, secret, body)
				}
			}
			if strings.Contains(read.path, "{child}") {
				apitest.RequireTaken(t, "the list of the lost issue", across, http.StatusNotFound)
				return
			}
			if !strings.Contains(body, shownMove) {
				t.Errorf("GET %s lost what its reader still sees: %s", path, body)
			}
			if inside := rig.AsPerson(t, http.MethodGet, path, nil).Body.String(); !strings.Contains(inside, child) || !strings.Contains(inside, hiddenMove) {
				t.Errorf("a member reads %s without %s: %s", path, child, inside)
			}
		})
	}
}

// TestAnAgentsMessagesStandOnTheSideOfTheirSnapshot: a message that the reader sent while the session was hidden from
// them stands on the outsiders' side of its list. The reader joins the project, and loses it between the gate and the
// snapshot.
func TestAnAgentsMessagesStandOnTheSideOfTheirSnapshot(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig, f, hook := newSnapshotViewerRig(t)
			rig.MakePrivate(t)
			sent := f.Message(t, map[string]any{"body": "From outside.", "target": "session:" + readHidden, "delivery": "btw"}, apitest.SnapshotReader)
			testserver.SeedMember(t, rig.Database, rig.Deps, apitest.SnapshotReader, "full", apitest.PrivateTestProject)
			path := "/api/" + version + "/agents/" + readHidden + "/messages"
			if inside := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, apitest.SnapshotReader); strings.Contains(inside.Body.String(), sent) {
				t.Fatalf("a member reads the message that was sent from outside, so the sides do not differ: %s", inside.Body)
			}
			across := readAcross(t, hook, rig, path, func() {
				apitest.SeedExec(t, rig.Database, "take the private project from the reader",
					`delete from project_access where project_key = $1 and principal = $2`, apitest.PrivateTestProject, apitest.SnapshotReader)
			})
			if !strings.Contains(across.Body.String(), sent) {
				t.Errorf("GET %s leaves out the reader's own message %s: %s", path, sent, across.Body)
			}
		})
	}
}

// TestACallerWhoGainsAProjectMissesNoChange: the reader gains the project of a session between the gate and the snapshot
// of their read after a cursor. The cursor of its answer is past every event of that snapshot, so the answer has to hold
// what changed.
func TestACallerWhoGainsAProjectMissesNoChange(t *testing.T) {
	t.Parallel()
	rig, f, hook := newSnapshotViewerRig(t)
	followed := f.Ask(t, readShown, "Which day do we ship?")
	f.Follow(t, http.MethodPut, followed, readHidden)
	rig.MakePrivate(t)
	f.PublishOutbox(t)
	testserver.SafeHorizon(t, rig.Served)
	at := "/api/v1/agents/" + readHidden + "/answers"
	first := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, at, nil, apitest.SnapshotReader)
	apitest.RequireTaken(t, "the first read", first, http.StatusOK)
	f.Answer(t, followed, []string{"Postgres"}, "Postgres", nil)
	f.PublishOutbox(t)
	testserver.SafeHorizon(t, rig.Served)

	across := readAcross(t, hook, rig, at+"?after="+url.QueryEscape(apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, first).Cursor), func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, apitest.SnapshotReader, "full", apitest.PrivateTestProject)
	})
	apitest.RequireTaken(t, "the read after the cursor", across, http.StatusOK)
	var changed []string
	for _, item := range apitest.DecodeBody[displaymodel.SessionAnswersChanges](t, across).Changed {
		changed = append(changed, item.ID)
	}
	if !slices.Equal(changed, []string{followed}) {
		t.Errorf("the reader who gained %s before the snapshot reads the changes %q, want the answered question %s", apitest.PrivateTestProject, changed, followed)
	}
}

// TestAnAnswerIsJudgedByTheLastSnapshotOfItsRequest: what the last snapshot hides stays hidden, and what the caller
// gained by then may appear. A project that the gate listed for a write stays, and a viewer that the request only holds,
// such as that of a command bar run, judges nothing.
func TestAnAnswerIsJudgedByTheLastSnapshotOfItsRequest(t *testing.T) {
	t.Parallel()
	sees := func(projects ...string) model.Viewer {
		return model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: projects}
	}
	for _, test := range []struct {
		name      string
		gate      model.Viewer
		snapshots []model.Viewer
		listed    string
		want      []string
	}{
		{name: "no snapshot", gate: sees("GATE"), want: []string{"GATE"}},
		{name: "a project is lost", gate: sees("GATE", "LOST"), snapshots: []model.Viewer{sees("GATE")}, want: []string{"GATE"}},
		{name: "a project is gained", gate: sees("GATE"), snapshots: []model.Viewer{sees("GAINED", "GATE")}, want: []string{"GAINED", "GATE"}},
		{name: "the later of two loses it", gate: sees("GATE"), snapshots: []model.Viewer{sees("GAINED", "GATE"), sees("GATE")}, want: []string{"GATE"}},
		{name: "the write's own project", gate: sees("GATE"), snapshots: []model.Viewer{sees("GATE")}, listed: "LISTED", want: []string{"GATE", "LISTED"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := core.WithRequestViewer(t.Context(), model.BrowserActor("alice"))
			gate := ctx.Value(core.RequestViewerKeyForTest{}).(*core.LazyViewerForTest)
			core.ResolveLazyViewerForTest(gate, test.gate)
			if test.listed != "" {
				api.HoldListedProjectForTest(ctx, test.gate, test.listed)
			}
			for _, viewer := range test.snapshots {
				core.RecordSnapshotViewerForTest(gate, viewer)
			}
			held := core.WithHeldViewer(ctx, sees("HELD")).Value(core.RequestViewerKeyForTest{}).(*core.LazyViewerForTest)
			core.LazyViewerRecordLatestForTest(held)
			if viewer := core.ViewerFrom(core.WithAnswerViewerForTest(ctx)); !slices.Equal(viewer.Sees, test.want) {
				t.Errorf("the answer is judged by a viewer of %v, want %v", viewer.Sees, test.want)
			}
			if core.LazyViewerHidesNothingForTest(gate) {
				t.Error("the answer goes out unread, though its reader does not see every row")
			}
			core.RecordSnapshotViewerForTest(gate, model.Viewer{Open: true})
			if !core.LazyViewerHidesNothingForTest(gate) {
				t.Error("the answer is read again, though its last snapshot hides no row from its reader")
			}
		})
	}
}
