package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func newSnapshotViewerRig(t *testing.T) (*privateProjectRig, *answersFixture, *afterTheViewerRead) {
	t.Helper()
	listener, _ := newBroadcastListener(t, `[
		{"session_id":"`+readHidden+`","title":"Hidden","capabilities":["aside","btw","steer"],"last_seen":200,`+currentRegistration(privateTestProject)+`},
		{"session_id":"`+readShown+`","title":"Shown","capabilities":["aside","btw","steer"],"last_seen":100,`+currentRegistration(brokerTestProject)+`}
	]`)
	hook := &afterTheViewerRead{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: hook, envoyURL: listener.URL, relay: true})
	seedSnapshotReader(t, rig.database)
	seedExec(t, rig.database, "the sessions of both projects", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $5), ($3, $4, true, $5)`, readShown, brokerTestProject, readHidden, privateTestProject, brokerTestPerson)
	endSessionFill(t, rig.database)
	const title = "Read while its project moves"
	return rig, &answersFixture{handler: rig.handler, database: rig.database, deps: rig.deps, served: rig.served,
		issue: rig.issue(t, brokerTestProject, title, nil), title: title}, hook
}

func (hook *afterTheViewerRead) readAcross(t *testing.T, rig *privateProjectRig, path string, change func()) *httptest.ResponseRecorder {
	t.Helper()
	awaitBackgroundWrites(t, rig.served)
	hook.act = change
	hook.ran.Store(false)
	hook.armed.Store(true)
	snapshots := hook.snapshots.Load()
	across := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, snapshotReader)
	if !hook.ran.Load() || hook.snapshots.Load() == snapshots {
		t.Fatalf("GET %s changed what its caller sees: %t, and opened %d snapshots, so it proves nothing",
			path, hook.ran.Load(), hook.snapshots.Load()-snapshots)
	}
	settled := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, snapshotReader)
	if differences := answerDifferences(across, settled, strings.NewReplacer()); len(differences) > 0 {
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
			child := rig.issue(t, privateTestProject, "Private child", map[string]any{"parent": f.issue})
			comment := storeLegacyStatusComment(t, rig, f.issue, fmt.Sprintf(
				"Dispatch changed the issues below, because alice's status change of %s passed `include_children`. %s\n\n- %s %s (`include_children`)\n- %s %s (`include_children`)",
				f.issue, statusChangeRuleSentence, child, hiddenMove, f.issue, shownMove))
			const token = "a-token-of-the-hidden-writer"
			answer := liveNamedToken(rig.caller.jkt)
			answer.Session, answer.Projects = hiddenWriterSession, []string{privateTestProject}
			rig.broker.Says(token, answer)
			requireTaken(t, "reply as a session of the private project", rig.send(t, token, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
				map[string]any{"body": "Readable reply.", "reply_to": comment, "actor": model.Actor{Kind: "session", ID: hiddenWriterSession,
					Origin: &model.ActorOrigin{SessionTitle: hiddenWriterTitle, Cwd: hiddenWriterCwd}}}), http.StatusCreated)
			say := func(issue, words string) {
				t.Helper()
				requireTaken(t, "comment on "+issue, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
					map[string]any{"body": words}), http.StatusCreated)
			}
			say(child, childWords)

			path := strings.NewReplacer("{comment}", comment, "{issue}", f.issue, "{child}", child).Replace(read.path)
			requireTaken(t, "the read before", dispatchRequest(t, rig.handler, http.MethodGet, path, nil, snapshotReader), http.StatusOK)
			say(f.issue, "One more comment.")
			say(child, "One more comment.")
			across := hook.readAcross(t, rig, path, func() {
				takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
			})
			body := across.Body.String()
			for _, secret := range []string{child, hiddenMove, hiddenWriterSession, hiddenWriterTitle, childWords} {
				if strings.Contains(body, secret) {
					t.Errorf("GET %s names %q of a project that its reader lost before the snapshot: %s", path, secret, body)
				}
			}
			if strings.Contains(read.path, "{child}") {
				requireTaken(t, "the list of the lost issue", across, http.StatusNotFound)
				return
			}
			if !strings.Contains(body, shownMove) {
				t.Errorf("GET %s lost what its reader still sees: %s", path, body)
			}
			if inside := rig.asPerson(t, http.MethodGet, path, nil).Body.String(); !strings.Contains(inside, child) || !strings.Contains(inside, hiddenMove) {
				t.Errorf("a member reads %s without %s: %s", path, child, inside)
			}
		})
	}
}

// TestAKeptCommentListHoldsNothingThatOneReaderGainedDuringTheRead: a person outside a private project has a kept list.
// They are let in between the gate and the snapshot of a read that brings it up to date, and lose the project again. The
// answer in between names the private issue. Their next one, which goes on from the list that they had outside, does not,
// and neither does that of another person outside.
func TestAKeptCommentListHoldsNothingThatOneReaderGainedDuringTheRead(t *testing.T) {
	t.Parallel()
	const neighbour, hiddenMove, shownMove = "erin@example.com", "moved from `triage` to `done`", "moved from `in_progress` to `done`"
	rig, f, hook := newSnapshotViewerRig(t)
	child := rig.issue(t, privateTestProject, "Private child", map[string]any{"parent": f.issue})
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, neighbour, "full", "")
	path := "/api/v1/issues/" + f.issue + "/comments"
	requireTaken(t, "comment before the kept list", rig.asPerson(t, http.MethodPost, path, map[string]any{"body": "An earlier comment."}), http.StatusCreated)
	requireTaken(t, "the read that keeps the list", dispatchRequest(t, rig.handler, http.MethodGet, path, nil, snapshotReader), http.StatusOK)
	storeLegacyStatusComment(t, rig, f.issue, fmt.Sprintf(
		"Dispatch changed the issues below, because alice's status change of %s passed `include_children`. %s\n\n- %s %s (`include_children`)\n- %s %s (`include_children`)",
		f.issue, statusChangeRuleSentence, child, hiddenMove, f.issue, shownMove))
	keptOutside := func() commentListKey {
		t.Helper()
		key := commentListKeyFor(t, rig.served, f.issue, snapshotReader)
		key.trees = false
		return key
	}
	outside := keptOutside()
	if rig.served.commentLists.get(outside) == nil {
		t.Fatal("the server kept no list that the read across the change brings up to date, so the read proves nothing")
	}
	across := hook.readAcross(t, rig, path, func() {
		seedMember(t, rig.database, rig.deps, snapshotReader, "full", privateTestProject)
	}).Body.String()
	if !strings.Contains(across, child) {
		t.Fatalf("the reader who gained %s before the snapshot reads no %s, so the list proves nothing: %s", privateTestProject, child, across)
	}
	seedExec(t, rig.database, "take the private project from the reader again",
		`delete from project_access where project_key = $1 and principal = $2`, privateTestProject, snapshotReader)
	if again := keptOutside(); again != outside {
		t.Fatalf("the reader who lost %s again is keyed %+v, want the key %+v that they had before, so their next read proves nothing", privateTestProject, again, outside)
	}
	for _, reader := range []string{snapshotReader, neighbour} {
		answer := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader)
		requireTaken(t, reader+"'s read from outside", answer, http.StatusOK)
		if body := answer.Body.String(); strings.Contains(body, child) || strings.Contains(body, hiddenMove) || !strings.Contains(body, shownMove) {
			t.Errorf("%s, who is outside %s, reads %s", reader, privateTestProject, body)
		}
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
			rig.makePrivate(t)
			sent := f.message(t, map[string]any{"body": "From outside.", "target": "session:" + readHidden, "delivery": "btw"}, snapshotReader)
			seedMember(t, rig.database, rig.deps, snapshotReader, "full", privateTestProject)
			path := "/api/" + version + "/agents/" + readHidden + "/messages"
			if inside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, snapshotReader); strings.Contains(inside.Body.String(), sent) {
				t.Fatalf("a member reads the message that was sent from outside, so the sides do not differ: %s", inside.Body)
			}
			across := hook.readAcross(t, rig, path, func() {
				seedExec(t, rig.database, "take the private project from the reader",
					`delete from project_access where project_key = $1 and principal = $2`, privateTestProject, snapshotReader)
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
	followed := f.ask(t, readShown, "Which day do we ship?")
	f.follow(t, http.MethodPut, followed, readHidden)
	rig.makePrivate(t)
	f.publishOutbox(t)
	safeHorizon(t, rig.served)
	at := "/api/v1/agents/" + readHidden + "/answers"
	first := dispatchRequest(t, rig.handler, http.MethodGet, at, nil, snapshotReader)
	requireTaken(t, "the first read", first, http.StatusOK)
	f.answer(t, followed, []string{"Postgres"}, "Postgres", nil)
	f.publishOutbox(t)
	safeHorizon(t, rig.served)

	across := hook.readAcross(t, rig, at+"?after="+url.QueryEscape(decodeBody[displaymodel.SessionAnswersResponse](t, first).Cursor), func() {
		seedMember(t, rig.database, rig.deps, snapshotReader, "full", privateTestProject)
	})
	requireTaken(t, "the read after the cursor", across, http.StatusOK)
	var changed []string
	for _, item := range decodeBody[displaymodel.SessionAnswersChanges](t, across).Changed {
		changed = append(changed, item.ID)
	}
	if !slices.Equal(changed, []string{followed}) {
		t.Errorf("the reader who gained %s before the snapshot reads the changes %q, want the answered question %s", privateTestProject, changed, followed)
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
			ctx := withRequestViewer(t.Context(), model.BrowserActor("alice"))
			gate, _ := requestViewerIn(ctx)
			gate.viewer = test.gate
			gate.once.Do(func() { gate.read.Store(true) })
			if test.listed != "" {
				holdListedProject(ctx, test.gate, test.listed)
			}
			for _, viewer := range test.snapshots {
				(&lazyViewer{caller: gate.caller, viewer: viewer, latest: gate.latest}).recordLatest()
			}
			withHeldViewer(ctx, sees("HELD")).Value(requestViewerKey{}).(*lazyViewer).recordLatest()
			if viewer := viewerFrom(withAnswerViewer(ctx)); !slices.Equal(viewer.Sees, test.want) {
				t.Errorf("the answer is judged by a viewer of %v, want %v", viewer.Sees, test.want)
			}
			if gate.hidesNothing() {
				t.Error("the answer goes out unread, though its reader does not see every row")
			}
			(&lazyViewer{viewer: model.Viewer{Open: true}, latest: gate.latest}).recordLatest()
			if !gate.hidesNothing() {
				t.Error("the answer is read again, though its last snapshot hides no row from its reader")
			}
		})
	}
}
