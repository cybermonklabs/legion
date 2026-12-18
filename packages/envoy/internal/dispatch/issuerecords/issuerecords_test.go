package issuerecords

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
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

// newFixture writes two projects, OPEN (public) and SHUT (private), each with issues: OPEN-1 with a
// stage comment and a hand-off that names what it waits for, OPEN-2 with only its filing and its
// move into done, and SHUT-1 with a hand-off; and a run of a Legion step of OPEN-1.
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
	if _, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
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

// openHandoff is the id of OPEN-1's hand-off, which its handoff.recorded event names.
const openHandoff = "3f1d6a52-8f6e-4b39-a1c3-5b2d7e0c9a41"

// line is one line Write wrote, with the members the tests read.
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

// Each record of each issue of the named project is one line: the project's, every event of each
// issue in seq order, each hand-off with its body as stored, and each run of a step. An issue with
// no stage record, OPEN-2, is read like any other, each of its events once, so a count of the
// issues finished counts it.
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

// A hand-off line holds the body as stored, where a reader finds what the stage waits for, and comes
// after the issue's events and before its step runs.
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

// Since keeps the issues updated at or after it: OPEN-3, last updated in November, drops out with
// all its events, and the others keep all of theirs, the older ones too.
func TestSinceKeepsTheIssuesUpdatedSinceAndAllTheirEvents(t *testing.T) {
	_, lines, _ := write(t, newFixture(t), Options{Projects: []string{"OPEN"}, Since: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)})
	if got := issuesOf(lines); !slices.Equal(got, []string{"OPEN-1", "OPEN-2"}) {
		t.Errorf("issues with event lines %v, want OPEN-1 and OPEN-2", got)
	}
}

// The cut falls between OPEN-1's first event, at 08:00, and its second, at 08:10.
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

// With no project named, the read takes every public project and no private one: SHUT's issue is
// read only for a caller that names SHUT, and then with its visibility, private.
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

// A key no project holds is refused before a line is written.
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

// The same records give the same bytes: a second read writes what the first wrote.
func TestASecondReadWritesTheSameBytes(t *testing.T) {
	database := newFixture(t)
	first, _, _ := write(t, database, Options{Projects: []string{"OPEN", "SHUT"}})
	second, _, _ := write(t, database, Options{Projects: []string{"SHUT", "OPEN"}})
	if first != second {
		t.Errorf("two reads of the same records differ:\n%s\n---\n%s", first, second)
	}
}
