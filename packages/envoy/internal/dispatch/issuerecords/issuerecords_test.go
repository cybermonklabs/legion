package issuerecords

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

func newFixture(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('OPEN', 'Open', 'alice'), ('SHUT', 'Shut', 'alice')`,
		`update projects set visibility = 'private' where key = 'SHUT'`,
		`insert into issues (key, project_key, number, title, status, labels, created_by, rank, updated_at) values
			('OPEN-1', 'OPEN', 1, 'Spec change', 'in_progress', '{type:spec-change}', '{"kind":"user","id":"alice"}', 'U', '2026-12-17T12:00:00Z'),
			('OPEN-2', 'OPEN', 2, 'Proof', 'done', '{type:proof}', '{"kind":"user","id":"alice"}', 'V', '2026-12-17T13:00:00Z'),
			('OPEN-3', 'OPEN', 3, 'Old', 'done', '{}', '{"kind":"user","id":"alice"}', 'W', '2026-11-01T00:00:00Z'),
			('SHUT-1', 'SHUT', 1, 'Hidden', 'todo', '{type:proof}', '{"kind":"user","id":"alice"}', 'U', '2026-12-17T12:00:00Z')`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('OPEN-1', 1, 'issue.created', '{"kind":"session","id":"controller"}', '{"key":"OPEN-1","status":"todo","labels":["type:spec-change"]}', false, '2026-12-17T08:00:00Z'),
			('OPEN-1', 2, 'comment.created', '{"kind":"session","id":"launcher"}', '{"body":"Stage started: architect open-1-architect\n\nSession: s-1"}', false, '2026-12-17T08:10:00Z'),
			('OPEN-1', 3, 'handoff.recorded', '{"kind":"session","id":"s-1"}', '{"phase":"architect","version":1,"handoff_id":"` + openHandoff + `"}', false, '2026-12-17T08:20:00Z'),
			('OPEN-2', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"key":"OPEN-2","status":"todo","labels":["type:proof"]}', false, '2026-12-17T09:00:00Z'),
			('OPEN-2', 2, 'issue.closed', '{"kind":"user","id":"alice"}', '{"key":"OPEN-2","status":"done","labels":["type:proof"]}', false, '2026-12-17T13:00:00Z'),
			('OPEN-3', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"key":"OPEN-3","status":"done"}', false, '2026-11-01T00:00:00Z'),
			('SHUT-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"key":"SHUT-1","status":"todo","labels":["type:proof"]}', false, '2026-12-17T10:00:00Z')`,
		`insert into handoffs (id, issue_key, phase, version, body, author, created_at) values
			('` + openHandoff + `', 'OPEN-1', 'architect', 1, '{"verdict": "PLANNED", "waits_for": ["a/requests/OPEN-1.md"]}', '{"kind":"session","id":"s-1"}', '2026-12-17T08:20:00Z'),
			('7b0c2c34-5d0f-4d36-9a54-3c2f0e1f2a11', 'SHUT-1', 'architect', 1, '{"verdict": "PLANNED"}', '{"kind":"session","id":"s-9"}', '2026-12-17T10:20:00Z')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("write the fixture: %v", err)
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	started := time.Date(2026, 12, 17, 8, 30, 0, 0, time.UTC)
	if _, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
		ID: uuid.NewString(), Issue: "OPEN-1", Task: new("default"), Place: new(1), Kind: new(workflowstore.StepKindStep),
		Role: new("planner"), Type: new("planning"), Agent: new("legion-open-open-1-planner"), Generation: new(int64(1)),
		Session: new("s-2"), StartedAt: new(started),
	}, model.Actor{Kind: "session", ID: "legion-daemon:OPEN"}, started); err != nil {
		t.Fatalf("write OPEN-1's step: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return database
}

const openHandoff = "3f1d6a52-8f6e-4b39-a1c3-5b2d7e0c9a41"

const (
	daemonHandoff   = "9c2e4f60-1a3b-4c5d-8e7f-0a1b2c3d4e5f"
	lateHandoff     = "4b5c6d7e-8f90-4a1b-9c2d-3e4f5a6b7c8d"
	deletedComment  = "0f1e2d3c-4b5a-4968-8776-655443322110"
	standingComment = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	deletedMessage  = "7e6d5c4b-3a29-4180-9f8e-7d6c5b4a3928"
	editedComment   = "2b3c4d5e-6f70-4a81-9b2c-3d4e5f607182"
	editedMessage   = "3c4d5e6f-7081-4b92-8c3d-4e5f60718293"
	verification    = "4d5e6f70-8192-4ca3-8d4e-5f60718293a4"
	openResult      = "5e6f7081-92a3-4db4-9e5f-60718293a4b5"
	shutResult      = "6f708192-a3b4-4ec5-8f60-718293a4b5c6"
	goneResult      = "708192a3-b4c5-4fd6-9071-8293a4b5c6d7"
	testedCommit    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func seed(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("add to the fixture: %v", err)
		}
	}
}

func newPrivateFixture(t *testing.T) *store.Store {
	t.Helper()
	database := newFixture(t)
	seed(t, database,
		`insert into projects (key, name, default_assignee) values ('MORE', 'More', 'alice')`,
		`insert into agent_sessions (id, project_key) values ('shut-session', 'SHUT'), ('more-session', 'MORE'), ('unplaced-session', null)`,
		`insert into agent_sessions (id, project_key, target_project_keys) values
			('listed-session', 'MORE', '{MORE,SHUT}'), ('listed-open-session', 'MORE', '{MORE,OPEN}'), ('listed-gone-session', 'MORE', '{GONE,MORE}'), ('placed-session', 'MORE', '{MORE}'), ('reached-session', null, '{}')`,
		`insert into session_projects (session_id, project_key) values ('placed-session', 'SHUT')`,
		`insert into session_reached_projects (session_id, project_key) values ('reached-session', 'SHUT')`)
	return database
}

func putStep(t *testing.T, database *store.Store, issue, agent, session string, started, written time.Time) {
	t.Helper()
	putStepAt(t, database, uuid.NewString(), issue, agent, session, started, written)
}

func putStepAt(t *testing.T, database *store.Store, id, issue, agent, session string, started, written time.Time) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
		ID: id, Issue: issue, Task: new("default"), Place: new(1), Kind: new(workflowstore.StepKindStep),
		Role: new("planner"), Type: new("planning"), Agent: new(agent), Generation: new(int64(1)),
		Session: new(session), StartedAt: new(started),
	}, model.Actor{Kind: "session", ID: "legion-daemon:OPEN"}, written); err != nil {
		t.Fatalf("write %s's step: %v", issue, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

type line struct {
	Record     string `json:"record"`
	ID         any    `json:"id"`
	Key        string `json:"key"`
	Visibility string `json:"visibility"`
	IssueKey   string `json:"issue_key"`
	Issue      string `json:"issue"`
	Project    string `json:"project"`
	Seq        int    `json:"seq"`
	Type       string `json:"type"`
	Role       string `json:"role"`
	Session    string `json:"session"`
	Phase      string `json:"phase"`
	Version    int    `json:"version"`
	Body       string `json:"body"`
	Actor      struct {
		ID string `json:"id"`
	} `json:"actor"`
}

func write(t *testing.T, database *store.Store, opts Options) (string, []line, Counts) {
	t.Helper()
	var out bytes.Buffer
	counts, err := Write(context.Background(), database, opts, &out)
	if err != nil {
		t.Fatalf("Write(%+v): %v", opts, err)
	}
	var lines []line
	for _, text := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
		if text == "" {
			continue
		}
		var l line
		if err := json.Unmarshal([]byte(text), &l); err != nil {
			t.Fatalf("line %q is not JSON: %v", text, err)
		}
		lines = append(lines, l)
	}
	return out.String(), lines, counts
}

func issuesOf(lines []line) []string {
	var issues []string
	for _, l := range lines {
		if l.Record == "event" && !slices.Contains(issues, l.IssueKey) {
			issues = append(issues, l.IssueKey)
		}
	}
	return issues
}

func TestEachRecordOfANamedProjectIsOneLine(t *testing.T) {
	_, lines, counts := write(t, newFixture(t), Options{Projects: []string{"OPEN"}})
	var events []string
	var steps, projects, handoffs int
	for _, l := range lines {
		switch l.Record {
		case "project":
			projects++
			if l.Key != "OPEN" || l.Visibility != "public" {
				t.Errorf("project line %+v, want OPEN public", l)
			}
		case "event":
			events = append(events, l.IssueKey+"/"+strconv.Itoa(l.Seq)+"/"+l.Type)
			if l.Project != "OPEN" {
				t.Errorf("event %s/%d names project %q, want OPEN", l.IssueKey, l.Seq, l.Project)
			}
		case "handoff":
			handoffs++
			if l.ID != openHandoff || l.IssueKey != "OPEN-1" || l.Phase != "architect" || l.Version != 1 ||
				l.Body != `{"verdict": "PLANNED", "waits_for": ["a/requests/OPEN-1.md"]}` {
				t.Errorf("handoff line %+v, want OPEN-1's architect hand-off %s with its body as stored", l, openHandoff)
			}
		case "step":
			steps++
			if l.Issue != "OPEN-1" || l.Role != "planner" || l.Session != "s-2" {
				t.Errorf("step line %+v, want OPEN-1's planner run of session s-2", l)
			}
		default:
			t.Errorf("line of record %q, want project, event, handoff or step", l.Record)
		}
	}
	want := []string{"OPEN-1/1/issue.created", "OPEN-1/2/comment.created", "OPEN-1/3/handoff.recorded",
		"OPEN-2/1/issue.created", "OPEN-2/2/issue.closed", "OPEN-3/1/issue.created"}
	if !slices.Equal(events, want) {
		t.Errorf("the event lines are %v, want each event once, by issue and seq: %v", events, want)
	}
	if projects != 1 || handoffs != 1 || steps != 1 {
		t.Errorf("%d project lines, %d handoff lines and %d step lines, want 1, 1 and 1", projects, handoffs, steps)
	}
	if counts != (Counts{Projects: 1, Issues: 3, Events: 6, Handoffs: 1, Steps: 1}) {
		t.Errorf("counts %+v, want 1 project, 3 issues, 6 events, 1 handoff and 1 step", counts)
	}
}

func TestAHandOffIsPrintedWholeBetweenTheEventsAndTheSteps(t *testing.T) {
	out, _, _ := write(t, newFixture(t), Options{Projects: []string{"OPEN"}})
	want := `{"record":"handoff","id":"` + openHandoff + `","issue_key":"OPEN-1","phase":"architect","version":1,` +
		`"created_at":"2026-12-17T08:20:00Z","author":{"id":"s-1","kind":"session"},` +
		`"body":"{\"verdict\": \"PLANNED\", \"waits_for\": [\"a/requests/OPEN-1.md\"]}"}`
	at := strings.Index(out, want+"\n")
	if at < 0 {
		t.Fatalf("the read of OPEN printed\n%s\nwant the line\n%s", out, want)
	}
	if events, steps := strings.LastIndex(out, `{"record":"event"`), strings.Index(out, `{"record":"step"`); at < events || steps < at {
		t.Errorf("the hand-off line is at byte %d, want it after the last event line (%d) and before the step line (%d):\n%s", at, events, steps, out)
	}
}

func TestADaemonHandOffCarriesItsStepSessionAndCheckStatesSerial(t *testing.T) {
	database := newFixture(t)
	seed(t, database, `insert into handoffs (id, issue_key, phase, version, body, author, created_at, check_states_serial, step_session)
		values ('`+daemonHandoff+`', 'OPEN-2', 'implementer', 1, 'Done.', '{"kind":"session","id":"legion-daemon:OPEN"}', '2026-12-17T12:30:00Z', 7, 's-7')`)
	out, _, _ := write(t, database, Options{Projects: []string{"OPEN"}})
	want := `{"record":"handoff","id":"` + daemonHandoff + `","issue_key":"OPEN-2","phase":"implementer","version":1,` +
		`"created_at":"2026-12-17T12:30:00Z","author":{"id":"legion-daemon:OPEN","kind":"session"},` +
		`"check_states_serial":7,"step_session":"s-7","body":"Done."}`
	if !strings.Contains(out, want+"\n") {
		t.Errorf("the read of OPEN printed\n%s\nwant the line\n%s", out, want)
	}
}

func TestSinceKeepsTheIssuesUpdatedSinceAndAllTheirEvents(t *testing.T) {
	_, lines, _ := write(t, newFixture(t), Options{Projects: []string{"OPEN"}, Since: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)})
	if got := issuesOf(lines); !slices.Equal(got, []string{"OPEN-1", "OPEN-2"}) {
		t.Errorf("issues with event lines %v, want OPEN-1 and OPEN-2", got)
	}
}

func TestSinceKeepsTheEventsOfAKeptIssueFromBeforeIt(t *testing.T) {
	_, lines, _ := write(t, newFixture(t), Options{Projects: []string{"OPEN"}, Since: time.Date(2026, 12, 17, 8, 5, 0, 0, time.UTC)})
	var events []string
	for _, l := range lines {
		if l.Record == "event" {
			events = append(events, l.IssueKey+"/"+strconv.Itoa(l.Seq))
		}
	}
	want := []string{"OPEN-1/1", "OPEN-1/2", "OPEN-1/3", "OPEN-2/1", "OPEN-2/2"}
	if !slices.Equal(events, want) {
		t.Errorf("the event lines are %v, want every event of OPEN-1 and OPEN-2, those from before the cut too: %v", events, want)
	}
}

func TestSinceKeepsAnIssueWithARunOrAHandOffSinceIt(t *testing.T) {
	november, december := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name string
		add  func(t *testing.T, database *store.Store)
		kept bool
		want string
	}{
		{"a run of a step that started after it", func(t *testing.T, database *store.Store) {
			putStep(t, database, "OPEN-3", "legion-open-planner", "s-late", december, december)
		}, true, `"issue":"OPEN-3"`},
		{"a run written after it that states an earlier start", func(t *testing.T, database *store.Store) {
			putStep(t, database, "OPEN-3", "legion-open-planner", "s-late", november, december)
		}, true, `"issue":"OPEN-3"`},
		{"a run written before it", func(t *testing.T, database *store.Store) {
			putStep(t, database, "OPEN-3", "legion-open-planner", "s-late", november, november)
		}, false, `"issue":"OPEN-3"`},
		{"a hand-off written after it", func(t *testing.T, database *store.Store) {
			seed(t, database, `insert into handoffs (id, issue_key, phase, version, body, author, created_at)
				values ('`+lateHandoff+`', 'OPEN-3', 'implementer', 1, 'Late.', '{"kind":"session","id":"s-late"}', '2026-12-17T09:30:00Z')`)
		}, true, `"id":"` + lateHandoff + `","issue_key":"OPEN-3"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := newFixture(t)
			test.add(t, database)
			out, lines, _ := write(t, database, Options{Projects: []string{"OPEN"}, Since: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)})
			want := []string{"OPEN-1", "OPEN-2"}
			if test.kept {
				want = append(want, "OPEN-3")
			}
			if got := issuesOf(lines); !slices.Equal(got, want) {
				t.Errorf("issues with event lines %v, want %v", got, want)
			}
			if held := strings.Contains(out, test.want); held != test.kept {
				t.Errorf("the read printed\n%s\nwant a line holding %s: %v", out, test.want, test.kept)
			}
		})
	}
}

func TestAPrivateProjectIsReadOnlyWhenNamed(t *testing.T) {
	database := newFixture(t)
	_, every, _ := write(t, database, Options{})
	for _, l := range every {
		if l.Key == "SHUT" || l.Project == "SHUT" || strings.HasPrefix(l.IssueKey, "SHUT-") {
			t.Errorf("the read of every project wrote %+v of the private project SHUT", l)
		}
	}
	if got := issuesOf(every); !slices.Contains(got, "OPEN-1") {
		t.Errorf("the read of every project wrote events of %v, want OPEN's issues", got)
	}
	_, named, _ := write(t, database, Options{Projects: []string{"SHUT"}})
	if len(named) < 2 || named[0].Record != "project" || named[0].Key != "SHUT" || named[0].Visibility != "private" {
		t.Fatalf("the read of SHUT wrote %+v, want its project line, private, first", named)
	}
	if got := issuesOf(named); !slices.Equal(got, []string{"SHUT-1"}) {
		t.Errorf("the read of SHUT wrote events of %v, want SHUT-1's", got)
	}
	if !slices.ContainsFunc(named, func(l line) bool { return l.Record == "handoff" && l.IssueKey == "SHUT-1" }) {
		t.Errorf("the read of SHUT wrote %+v, want SHUT-1's hand-off", named)
	}
}

func TestAnEventNamesNoPrivateProjectTheReadDoesNotName(t *testing.T) {
	t.Parallel()
	database := newPrivateFixture(t)
	seed(t, database,
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values
			('`+verification+`', 'OPEN-2', 'OPEN', 'verification', 'verification.md', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor) values
			('`+openResult+`', 'OPEN-1', 'OPEN-2', '`+verification+`', 'b-unit', 3, '', 'tester', '`+testedCommit+`', 'pass', '{"kind":"session","id":"s-1"}'),
			('`+shutResult+`', 'SHUT-1', 'OPEN-2', '`+verification+`', 'b-unit', 3, '', 'reviewer', '`+testedCommit+`', 'pass', '{"kind":"session","id":"s-9"}')`)
	stateAsWritten := func(roles []string, results ...string) string {
		payload, err := json.Marshal(model.CheckStateChangedEventPayload{
			Issue: "OPEN-2", CheckArtifactID: new(verification), Repo: "acme/widgets", Head: testedCommit, PullRequests: []int{42},
			Checks: []string{"b-unit"}, Check: new("b-unit"), CheckVersion: new(3), State: new(model.PassStandsYes),
			Roles: roles, Results: results, CICase: "success", Serial: 21,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(payload)
	}
	const (
		alice    = `{"kind":"user","id":"alice"}`
		dispatch = `{"kind":"system","id":"dispatch"}`
	)
	cases := []struct {
		name, eventType, stored string
		whole, hidden           string
		leftOut                 bool
		actor, hiddenActor      string
	}{
		{
			name: "an issue that a hidden issue closed", eventType: "issue.closed",
			stored: `{"key":"OPEN-2","status":"done","reason":"private words","cause":{"kind":"status","issue":"SHUT-1"}}`,
			hidden: `{"key":"OPEN-2","status":"done"}`,
		},
		{
			name: "an issue that a visible issue moved", eventType: "issue.updated",
			stored: `{"key":"OPEN-2","status":"todo","reason":"public words","cause":{"kind":"status","issue":"MORE-1"}}`,
		},
		{
			name: "an issue with a hidden parent and a hidden need", eventType: "issue.updated",
			stored: `{"key":"OPEN-2","status":"todo","reason":"its own words","parent":"SHUT-1","needs":["SHUT-1","MORE-1"]}`,
			hidden: `{"key":"OPEN-2","status":"todo","reason":"its own words","parent":null,"needs":["MORE-1"]}`,
		},
		{
			name: "a hidden child", eventType: "child.status",
			stored:  `{"child_key":"SHUT-1","from":"todo","to":"done"}`,
			leftOut: true,
		},
		{
			name: "a visible child", eventType: "child.status",
			stored: `{"child_key":"MORE-1","from":"todo","to":"done"}`,
		},
		{
			name: "a comment that quotes a post", eventType: "comment.created",
			stored: `{"id":"` + standingComment + `","body":"See it.","reply_block":{"node":"comment/x/block/y","text":"quoted","quote":"quo"}}`,
			hidden: `{"id":"` + standingComment + `","body":"See it.","reply_block":{"node":"comment/x/block/y","text":""}}`,
		},
		{
			name: "a version by a person and the daemon of a hidden project", eventType: "artifact.version",
			stored: `{"id":"plan","version":{"number":2,"authors":[{"kind":"session","id":"legion-daemon:SHUT"},{"kind":"user","id":"alice"}]}}`,
			hidden: `{"id":"plan","version":{"number":2,"authors":[{"kind":"user","id":"alice"}]}}`,
		},
		{
			name: "a result that a hidden issue recorded", eventType: "result.recorded",
			stored: `{"check_issue":"OPEN-2","check_block_id":"c-serves","verdict":"pass","issue":"SHUT-1"}`,
			hidden: `{"check_issue":"OPEN-2","check_block_id":"c-serves"}`,
		},
		{
			name: "a result that replaces an earlier one, as an earlier build stored it", eventType: "result.superseded",
			stored: `{"result_id":"` + openResult + `","supersedes":"` + shutResult + `","check_block_id":"b-unit","commit_sha":"` + testedCommit + `"}`,
			hidden: `{"result_id":"` + openResult + `","supersedes":"` + shutResult + `","check_block_id":"b-unit"}`,
		},
		{
			name: "a result that replaces an earlier one", eventType: "result.superseded",
			stored: `{"result_id":"` + openResult + `","supersedes":"` + shutResult + `","check_block_id":"b-unit"}`,
		},
		{
			name: "a document by agents of a hidden and a visible project", eventType: "artifact.created",
			stored: `{"artifact":{"slug":"plan-md","created_by":{"kind":"session","id":"planner","project":"SHUT"},"deleted_by":{"kind":"session","id":"planner","project":"MORE"}}}`,
			hidden: `{"artifact":{"slug":"plan-md","created_by":{"kind":"system","id":"dispatch"},"deleted_by":{"kind":"session","id":"planner","project":"MORE"}}}`,
		},
		{
			name: "an issue with references", eventType: "issue.updated",
			stored: `{"key":"OPEN-2","references_changed":[{"kind":"issue","id":"SHUT-1"},{"kind":"comment","id":"5e55104e-0000-4000-8000-000000000001"},{"kind":"issue","id":"MORE-1"}]}`,
			hidden: `{"key":"OPEN-2","references_changed":[{"kind":"issue","id":"MORE-1"}]}`,
		},
		{
			name: "an issue that a hidden issue stopped", eventType: "issue.stopped",
			stored: `{"by":"SHUT-1","cause":"backlog","by_seq":14}`,
			hidden: `{"cause":"backlog"}`,
		},
		{
			name: "an issue that a visible issue stopped", eventType: "issue.stopped",
			stored: `{"by":"MORE-1","cause":"backlog","by_seq":15}`,
		},
		{
			name: "a question with references", eventType: "ask.opened",
			stored: `{"question":"Which one?","author":{"kind":"session","id":"asker","project":"SHUT"},"references_changed":[{"kind":"issue","id":"SHUT-1"},{"kind":"issue","id":"MORE-1"}]}`,
			hidden: `{"question":"Which one?","author":{"kind":"system","id":"dispatch"},"references_changed":[{"kind":"issue","id":"MORE-1"}]}`,
		},
		{
			name: "a message with references", eventType: "message.created",
			stored: `{"id":"` + editedMessage + `","body":"Read it.","author":{"kind":"session","id":"writer","project":"MORE"},"deleted_by":{"kind":"session","id":"legion-daemon:SHUT"},"references_changed":[{"kind":"issue","id":"SHUT-1"},{"kind":"issue","id":"MORE-1"}]}`,
			hidden: `{"id":"` + editedMessage + `","body":"Read it.","author":{"kind":"session","id":"writer","project":"MORE"},"deleted_by":{"kind":"system","id":"dispatch"},"references_changed":[{"kind":"issue","id":"MORE-1"}]}`,
		},
		{
			name: "a task that the daemon of a hidden project changed", eventType: "workflow.task.changed",
			stored: `{"task":"b-build"}`,
			actor:  `{"kind":"session","id":"legion-daemon:SHUT"}`, hiddenActor: dispatch,
		},
		{
			name: "a task that the daemon of a visible project changed", eventType: "workflow.task.changed",
			stored: `{"task":"b-build"}`,
			actor:  `{"kind":"session","id":"legion-daemon:MORE"}`,
		},
		{
			name: "an issue that a session of a hidden project moved", eventType: "issue.updated",
			stored: `{"key":"OPEN-2","status":"todo"}`,
			actor:  `{"kind":"session","id":"shut-session"}`, hiddenActor: dispatch,
		},
		{
			name: "an issue that a session of a visible project moved", eventType: "issue.updated",
			stored: `{"key":"OPEN-2","status":"todo"}`,
			actor:  `{"kind":"session","id":"more-session"}`,
		},
		{
			name: "an issue that a session with a login for a hidden project too moved", eventType: "issue.updated",
			stored: `{"key":"OPEN-2","status":"todo"}`,
			actor:  `{"kind":"session","id":"listed-session"}`, hiddenActor: dispatch,
		},
		{
			name: "an issue that a session with logins for visible projects moved", eventType: "issue.updated",
			stored: `{"key":"OPEN-2","status":"todo"}`,
			actor:  `{"kind":"session","id":"listed-open-session"}`,
		},
		{
			name: "an issue that a session with a login for a project that is gone moved", eventType: "issue.updated",
			stored: `{"key":"OPEN-2","status":"todo"}`,
			actor:  `{"kind":"session","id":"listed-gone-session"}`,
		},
		{
			name: "an issue that a session placed in a hidden project too moved", eventType: "issue.updated",
			stored: `{"key":"OPEN-2","status":"todo"}`,
			actor:  `{"kind":"session","id":"placed-session"}`, hiddenActor: dispatch,
		},
		{
			name: "an issue that a session that reached a hidden project moved", eventType: "issue.updated",
			stored: `{"key":"OPEN-2","status":"todo"}`,
			actor:  `{"kind":"session","id":"reached-session"}`, hiddenActor: dispatch,
		},
		{
			name: "an issue that a session of no project moved", eventType: "issue.updated",
			stored: `{"key":"OPEN-2","status":"todo"}`,
			actor:  `{"kind":"session","id":"unplaced-session"}`,
		},
		{
			name: "an issue that a person moved through a session of a hidden project", eventType: "issue.updated",
			stored:      `{"key":"OPEN-2","status":"todo"}`,
			actor:       `{"kind":"user","id":"alice","act":{"session":"shut-session","token_name":"cli"}}`,
			hiddenActor: `{"kind":"user","id":"alice","act":{"session":"dispatch"}}`,
		},
		{
			name: "an issue that a session of a hidden project claimed", eventType: "issue.claimed",
			stored: `{"key":"OPEN-2","claim":{"actor":{"kind":"session","id":"shut-session"}},"previous_claim":{"actor":{"kind":"session","id":"more-session"}}}`,
			hidden: `{"key":"OPEN-2","claim":{"actor":{"kind":"system","id":"dispatch"}},"previous_claim":{"actor":{"kind":"session","id":"more-session"}}}`,
		},
		{
			name: "a check's state that says where its results were recorded", eventType: "check.state_changed",
			stored: `{"roles":["tester","reviewer"],"results":["r1","r2"],"result_sources":[{"project":"MORE","role":"tester"},{"project":"SHUT","role":"reviewer"}],"serial":4}`,
			whole:  `{"roles":["tester","reviewer"],"results":["r1","r2"],"serial":4}`,
			hidden: `{"roles":["tester"],"results":["r1"],"serial":4}`,
		},
		{
			name: "an event that reached no session", eventType: "role.undelivered",
			stored: `{"event_id":7,"event_type":"issue.updated","role":"reviewer","event_projects":["MORE","SHUT"]}`,
			whole:  `{"event_id":7,"event_type":"issue.updated","role":"reviewer"}`,
		},
		{
			name: "a thread's people and the project of a reference", eventType: "issue.updated",
			stored: `{"key":"OPEN-2","thread_logins":["alice"],"references_changed":[{"kind":"issue","id":"MORE-1","project":"MORE"}]}`,
			whole:  `{"key":"OPEN-2","thread_logins":["alice"],"references_changed":[{"kind":"issue","id":"MORE-1"}]}`,
		},
		{
			name: "a check's state as its writer writes it", eventType: "check.state_changed",
			stored: stateAsWritten([]string{"tester", "reviewer", "ci"}, openResult, shutResult, "ci-run:801"),
			hidden: stateAsWritten([]string{"tester", "ci"}, openResult, "ci-run:801"),
		},
		{
			name: "a check's state with a result that is gone", eventType: "check.state_changed",
			stored: stateAsWritten([]string{"tester", "designer"}, openResult, goneResult),
			hidden: stateAsWritten([]string{"tester"}, openResult),
		},
		{
			name: "a message's delivery", eventType: "message.delivery",
			stored: `{"message_id":"` + editedMessage + `","attempt":2,"delivery":"btw","session_id":"more-session","target":"session:more-session","title":"Legion tester · SHUT-1","state":"failed","error":"SHUT-1 has no tester"}`,
			hidden: `{"message_id":"` + editedMessage + `","attempt":2,"delivery":"btw","session_id":"more-session","target":"session:more-session","title":"","state":"failed","error":"the delivery failed"}`,
		},
		{
			name: "a mention's delivery", eventType: "comment.delivery",
			stored: `{"comment_id":"` + standingComment + `","target":"role:night-watch","attempt":1,"session_id":null,"state":"failed","error":"SHUT-1 has no tester","reply_id":null}`,
			hidden: `{"comment_id":"` + standingComment + `","target":"role:night-watch","attempt":1,"session_id":null,"state":"failed","error":"the delivery failed","reply_id":null}`,
		},
		{
			name: "a comment with its deliveries", eventType: "comment.edited",
			stored: `{"id":"` + standingComment + `","body":"See it.","deliveries":[{"target":"role:night-watch","state":"failed","error":"SHUT-1 has no tester","resolve_error":"SHUT-1 has ended"},{"target":"role:day-watch","state":"sent","error":null,"resolve_error":null}]}`,
			hidden: `{"id":"` + standingComment + `","body":"See it.","deliveries":[{"target":"role:night-watch","state":"failed","error":"the delivery failed","resolve_error":"the delivery failed"},{"target":"role:day-watch","state":"sent","error":null,"resolve_error":null}]}`,
		},
	}
	const firstSeq = 3
	wholeEvents, hiddenEvents := 7, 6
	for index, test := range cases {
		seed(t, database, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ('OPEN-2', `+strconv.Itoa(firstSeq+index)+`, '`+test.eventType+`', '`+cmp.Or(test.actor, alice)+`', '`+test.stored+`', false, '2026-12-17T14:00:00Z')`)
		wholeEvents++
		if !test.leftOut {
			hiddenEvents++
		}
	}
	decoded := func(t *testing.T, text string) any {
		t.Helper()
		var value any
		if err := json.Unmarshal([]byte(text), &value); err != nil {
			t.Fatalf("%q is not JSON: %v", text, err)
		}
		return value
	}
	for _, read := range []struct {
		name     string
		projects []string
		whole    bool
		counts   Counts
	}{
		{"with no project named", nil, false, Counts{Projects: 2, Issues: 3, Events: hiddenEvents, Handoffs: 1, Steps: 1}},
		{"with the public project named", []string{"OPEN"}, false, Counts{Projects: 1, Issues: 3, Events: hiddenEvents, Handoffs: 1, Steps: 1}},
		{"with both projects named", []string{"OPEN", "SHUT"}, true, Counts{Projects: 2, Issues: 4, Events: wholeEvents, Handoffs: 2, Steps: 1}},
	} {
		t.Run(read.name, func(t *testing.T) {
			out, _, counts := write(t, database, Options{Projects: read.projects})
			lines := map[int]string{}
			for text := range strings.Lines(out) {
				var event line
				if err := json.Unmarshal([]byte(text), &event); err != nil {
					t.Fatalf("line %q is not JSON: %v", text, err)
				}
				if event.Record == "event" && event.IssueKey == "OPEN-2" {
					lines[event.Seq] = text
				}
			}
			for index, test := range cases {
				payload, actor, wanted := cmp.Or(test.whole, test.stored), cmp.Or(test.actor, alice), true
				if !read.whole {
					payload, actor, wanted = cmp.Or(test.hidden, payload), cmp.Or(test.hiddenActor, actor), !test.leftOut
				}
				text, written := lines[firstSeq+index]
				if written != wanted {
					t.Errorf("%s (%s) is written: %v, want %v", test.name, test.eventType, written, wanted)
				}
				if !written || !wanted {
					continue
				}
				var event struct {
					Actor   any `json:"actor"`
					Payload any `json:"payload"`
				}
				if err := json.Unmarshal([]byte(text), &event); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(event.Payload, decoded(t, payload)) {
					t.Errorf("%s (%s) is written as\n%swant the payload\n%s", test.name, test.eventType, text, payload)
				}
				if !reflect.DeepEqual(event.Actor, decoded(t, actor)) {
					t.Errorf("%s (%s) is written as\n%swant the actor\n%s", test.name, test.eventType, text, actor)
				}
			}
			if counts != read.counts {
				t.Errorf("counts %+v, want %+v", counts, read.counts)
			}
		})
	}
}

func TestAHandOffNamesNoPrivateProjectTheReadDoesNotName(t *testing.T) {
	t.Parallel()
	database := newPrivateFixture(t)
	seed(t, database, `insert into handoffs (issue_key, phase, version, body, author, created_at, step_session) values
		('OPEN-2', 'implementer', 1, 'Done.', '{"kind":"session","id":"legion-daemon:SHUT"}', '2026-12-17T12:30:00Z', 'more-session'),
		('OPEN-2', 'implementer', 2, 'Done.', '{"kind":"session","id":"legion-daemon:MORE"}', '2026-12-17T12:31:00Z', 'shut-session'),
		('OPEN-2', 'implementer', 3, 'Done.', '{"kind":"session","id":"shut-session"}', '2026-12-17T12:32:00Z', 'unplaced-session'),
		('OPEN-2', 'implementer', 4, 'Done.', '{"kind":"session","id":"more-session"}', '2026-12-17T12:33:00Z', 'legion-daemon:SHUT')`)
	hidden := []string{"system dispatch for ", "session legion-daemon:MORE for dispatch",
		"system dispatch for ", "session more-session for dispatch"}
	whole := []string{"session legion-daemon:SHUT for more-session", "session legion-daemon:MORE for shut-session",
		"session shut-session for unplaced-session", "session more-session for legion-daemon:SHUT"}
	for _, read := range []struct {
		projects []string
		want     []string
	}{{nil, hidden}, {[]string{"OPEN"}, hidden}, {[]string{"OPEN", "SHUT"}, whole}} {
		out, _, _ := write(t, database, Options{Projects: read.projects})
		var got []string
		for text := range strings.Lines(out) {
			var handoff struct {
				Record      string      `json:"record"`
				IssueKey    string      `json:"issue_key"`
				Author      model.Actor `json:"author"`
				StepSession string      `json:"step_session"`
			}
			if err := json.Unmarshal([]byte(text), &handoff); err != nil {
				t.Fatalf("line %q is not JSON: %v", text, err)
			}
			if handoff.Record == "handoff" && handoff.IssueKey == "OPEN-2" {
				got = append(got, handoff.Author.Kind+" "+handoff.Author.ID+" for "+handoff.StepSession)
			}
		}
		if !slices.Equal(got, read.want) {
			t.Errorf("the read of %q writes OPEN-2's hand-offs by %q, want %q", read.projects, got, read.want)
		}
	}
}

func TestAStepNamesNoPrivateProjectTheReadDoesNotName(t *testing.T) {
	t.Parallel()
	database := newPrivateFixture(t)
	for minute, step := range [][2]string{
		{"legion-shut-planner", "more-session"}, {"legion-more-planner", "shut-session"},
		{"planner", "legion-daemon:SHUT"}, {"legion-worker-planner", "unplaced-session"},
		{"legion-open-shut-1-planner", "more-session"},
	} {
		started := time.Date(2026, 12, 17, 12, minute, 0, 0, time.UTC)
		putStep(t, database, "OPEN-2", step[0], step[1], started, started)
	}
	hidden := []string{"dispatch in more-session", "legion-more-planner in dispatch", "planner in dispatch", "legion-worker-planner in unplaced-session",
		"dispatch in more-session"}
	whole := []string{"legion-shut-planner in more-session", "legion-more-planner in shut-session", "planner in legion-daemon:SHUT", "legion-worker-planner in unplaced-session",
		"legion-open-shut-1-planner in more-session"}
	for _, read := range []struct {
		projects []string
		want     []string
	}{{nil, hidden}, {[]string{"OPEN"}, hidden}, {[]string{"OPEN", "SHUT"}, whole}} {
		out, _, _ := write(t, database, Options{Projects: read.projects})
		var got []string
		for text := range strings.Lines(out) {
			var step struct{ Record, Issue, Agent, Session string }
			if err := json.Unmarshal([]byte(text), &step); err != nil {
				t.Fatalf("line %q is not JSON: %v", text, err)
			}
			if step.Record == "step" && step.Issue == "OPEN-2" {
				got = append(got, step.Agent+" in "+step.Session)
			}
		}
		if !slices.Equal(got, read.want) {
			t.Errorf("the read of %q writes OPEN-2's steps by %q, want %q", read.projects, got, read.want)
		}
	}
}

func seedAttempt(t *testing.T, database *store.Store, id, team string, started time.Time, sessions ...string) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), query, args...); err != nil {
			t.Fatalf("add the run %s to the fixture: %v", id, err)
		}
	}
	exec(`insert into workflow_task_slots (issue_key, task_key, task_id) values ('OPEN-2', 'default/work', 'work') on conflict do nothing`)
	exec(`insert into workflow_task_attempts
		(issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		values ('OPEN-2', $1::uuid, 'default/work', 'work', gen_random_uuid(), $2, '', 0, '{"id": "work", "role": "prober", "type": "testing"}', $3)`,
		id, team, started)
	for i, session := range sessions {
		exec(`insert into workflow_run_launches
			(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at, agent_key)
			values ('OPEN-2', $1::uuid, $2::int, $1, 'task', 0, $2::int, $3, gen_random_uuid(), $4, 'prober-of-the-team')`,
			id, i+1, session, started.Add(time.Duration(i+1)*time.Minute))
	}
}

func stepLines(t *testing.T, database *store.Store, projects ...string) []string {
	t.Helper()
	out, _, _ := write(t, database, Options{Projects: projects})
	var steps []string
	for text := range strings.Lines(out) {
		if !strings.HasPrefix(text, `{"record":"step"`) {
			continue
		}
		var step struct{ ID, Issue, Role, Agent, Session string }
		if err := json.Unmarshal([]byte(text), &step); err != nil {
			t.Fatalf("line %q is not JSON: %v", text, err)
		}
		if step.Issue == "OPEN-2" {
			steps = append(steps, step.ID+" "+step.Role+" "+step.Agent+" in "+step.Session)
		}
	}
	return steps
}

func TestEachRunOfTheNewFormIsOneLine(t *testing.T) {
	t.Parallel()
	database := newFixture(t)
	day := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ran, unstarted, imported := uuid.NewString(), uuid.NewString(), uuid.NewString()
	seedAttempt(t, database, ran, "OPEN", day, "s-first", "s-second")
	seedAttempt(t, database, unstarted, "OPEN", day.Add(time.Hour), "")
	seedAttempt(t, database, imported, "OPEN", day.Add(2*time.Hour), "s-third")
	putStepAt(t, database, imported, "OPEN-2", "planner-of-the-node", "s-node", day.Add(2*time.Hour), day.Add(2*time.Hour))
	want := []string{
		ran + " prober prober-of-the-team in s-second",
		imported + " planner prober-of-the-team in s-third",
	}
	if got := stepLines(t, database); !slices.Equal(got, want) {
		t.Errorf("the steps of OPEN-2 are %q, want each run that a session started once: %q", got, want)
	}
}

func TestARunOfAPrivateTeamNamesNoAgent(t *testing.T) {
	t.Parallel()
	database := newPrivateFixture(t)
	day := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	hidden, shown := uuid.NewString(), uuid.NewString()
	seedAttempt(t, database, hidden, "SHUT", day, "unrecorded-session")
	seedAttempt(t, database, shown, "OPEN", day.Add(time.Hour), "another-session")
	seed(t, database,
		`insert into handoffs (issue_key, phase, version, body, author, created_at, step_session) values
			('OPEN-2', 'test', 1, 'Done.', '{"kind":"session","id":"legion-daemon:OPEN"}', '2026-12-17T12:05:00Z', 'unrecorded-session')`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('OPEN-2', 3, 'handoff.recorded', '{"kind":"session","id":"unrecorded-session"}', '{}', false, '2026-12-17T12:05:00Z')`)
	open := shown + " prober prober-of-the-team in another-session"
	for _, read := range []struct {
		projects []string
		want     string
	}{
		{nil, hidden + " prober dispatch in dispatch"},
		{[]string{"OPEN", "SHUT"}, hidden + " prober prober-of-the-team in unrecorded-session"},
	} {
		if got, want := stepLines(t, database, read.projects...), []string{read.want, open}; !slices.Equal(got, want) {
			t.Errorf("the read of %q writes the steps %q, want %q", read.projects, got, want)
		}
		out, _, _ := write(t, database, Options{Projects: read.projects})
		for text := range strings.Lines(out) {
			if read.projects == nil && strings.Contains(text, "unrecorded-session") {
				t.Errorf("the read without the project SHUT names the session of its run: %s", text)
			}
		}
		if named := strings.Count(out, "unrecorded-session"); read.projects != nil && named != 3 {
			t.Errorf("the read of %q names the session %d times, want it in the event, the hand-off and the step", read.projects, named)
		}
	}
}

func TestAnEditedPostsEventsCarryItsLastEdit(t *testing.T) {
	database := newFixture(t)
	lastEdit := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	seed(t, database,
		`insert into comments (id, issue_key, author, body, edited_at) values
			('`+editedComment+`', 'OPEN-2', '{"kind":"user","id":"alice"}', 'Second words.', '2026-12-17T11:00:00Z')`,
		`insert into comments (id, issue_key, author, body, edited_at, moved) values
			('`+editedMessage+`', 'OPEN-2', '{"kind":"user","id":"alice"}', 'Second note.', '2026-12-17T11:00:00Z', true)`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('OPEN-2', 3, 'comment.created', '{"kind":"user","id":"alice"}', '{"id":"`+editedComment+`","body":"First words.","edited_at":null}', false, '2026-12-17T10:00:00Z'),
			('OPEN-2', 4, 'message.created', '{"kind":"user","id":"alice"}', '{"id":"`+editedMessage+`","body":"First note.","edited_at":null}', false, '2026-12-17T10:10:00Z')`)
	out, _, _ := write(t, database, Options{Projects: []string{"OPEN"}})
	bodies := map[int]string{3: "First words.", 4: "First note."}
	for _, text := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		var event struct {
			IssueKey string `json:"issue_key"`
			Seq      int    `json:"seq"`
			Payload  struct {
				Body     string     `json:"body"`
				EditedAt *time.Time `json:"edited_at"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(text), &event); err != nil {
			t.Fatalf("line %q is not JSON: %v", text, err)
		}
		body, edited := bodies[event.Seq]
		if event.IssueKey != "OPEN-2" || !edited {
			continue
		}
		delete(bodies, event.Seq)
		if event.Payload.EditedAt == nil || !event.Payload.EditedAt.Equal(lastEdit) || event.Payload.Body != body {
			t.Errorf("OPEN-2's event %d is %s, want the body %q as written and edited_at %s, the post's last edit", event.Seq, text, body, lastEdit.Format(time.RFC3339))
		}
	}
	if len(bodies) > 0 {
		t.Errorf("no line is OPEN-2's event of %v:\n%s", bodies, out)
	}
}

func TestADeletedPostsWordsAreInNoLine(t *testing.T) {
	database := newFixture(t)
	seed(t, database,
		`insert into comments (id, issue_key, author, body, deleted_at, deleted_by) values
			('`+deletedComment+`', 'OPEN-2', '{"kind":"user","id":"alice"}', '', '2026-12-17T10:30:00Z', '{"kind":"user","id":"alice"}'),
			('`+standingComment+`', 'OPEN-2', '{"kind":"user","id":"alice"}', 'Standing words.', null, null)`,
		`insert into comments (id, issue_key, author, body, deleted_at, deleted_by, moved) values
			('`+deletedMessage+`', 'OPEN-2', '{"kind":"user","id":"alice"}', '', '2026-12-17T10:40:00Z', '{"kind":"user","id":"alice"}', true)`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('OPEN-2', 3, 'comment.created', '{"kind":"user","id":"alice"}', '{"id":"`+deletedComment+`","body":"pasted by mistake: zarquon-comment","body_truncated":false,"deleted_at":null,"deleted_by":null}', false, '2026-12-17T10:00:00Z'),
			('OPEN-2', 4, 'message.created', '{"kind":"user","id":"alice"}', '{"id":"`+deletedMessage+`","body":"pasted by mistake: zarquon-message","deleted_at":null,"deleted_by":null}', false, '2026-12-17T10:10:00Z'),
			('OPEN-2', 5, 'comment.created', '{"kind":"user","id":"alice"}', '{"id":"`+standingComment+`","body":"Standing words.","deleted_at":null}', false, '2026-12-17T10:20:00Z')`)
	out, lines, _ := write(t, database, Options{Projects: []string{"OPEN"}})
	if strings.Contains(out, "zarquon") {
		t.Errorf("the read of OPEN printed a deleted post's words:\n%s", out)
	}
	marked := 0
	for _, text := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		var event struct {
			Seq      int            `json:"seq"`
			IssueKey string         `json:"issue_key"`
			Payload  map[string]any `json:"payload"`
		}
		if err := json.Unmarshal([]byte(text), &event); err != nil {
			t.Fatalf("line %q is not JSON: %v", text, err)
		}
		if event.IssueKey != "OPEN-2" || (event.Seq != 3 && event.Seq != 4) {
			continue
		}
		if _, held := event.Payload["body"]; held || event.Payload["deleted_at"] == nil || event.Payload["deleted_by"] == nil {
			t.Errorf("OPEN-2's event %d has the payload %v, want no body and the delete's deleted_at and deleted_by", event.Seq, event.Payload)
		}
		marked++
	}
	if marked != 2 {
		t.Errorf("%d lines are the events of the deleted comment and message, want 2:\n%s", marked, out)
	}
	if want := `"payload":{"id":"` + standingComment + `","body":"Standing words.","deleted_at":null}}`; !strings.Contains(out, want) {
		t.Errorf("the standing comment's event is not printed as stored, want %s in:\n%s", want, out)
	}
	if issues := issuesOf(lines); !slices.Contains(issues, "OPEN-2") {
		t.Errorf("issues with event lines %v, want OPEN-2's", issues)
	}
}

func TestAnUnknownProjectIsRefused(t *testing.T) {
	var out bytes.Buffer
	_, err := Write(context.Background(), newFixture(t), Options{Projects: []string{"OPEN", "NONE"}}, &out)
	if err == nil || !strings.Contains(err.Error(), "NONE") {
		t.Fatalf("Write of NONE answered %v, want a refusal naming NONE", err)
	}
	if out.Len() != 0 {
		t.Errorf("the refused read wrote %q, want nothing", out.String())
	}
}

func TestASecondReadWritesTheSameBytes(t *testing.T) {
	database := newFixture(t)
	first, _, _ := write(t, database, Options{Projects: []string{"OPEN", "SHUT"}})
	second, _, _ := write(t, database, Options{Projects: []string{"SHUT", "OPEN"}})
	if first != second {
		t.Errorf("two reads of the same records differ:\n%s\n---\n%s", first, second)
	}
}
