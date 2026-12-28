package timelinefixture

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// The timeline's fixture: six issues of project TL, each published through its producer's own
// route (Dispatch's outbox, the listener's publish route for the daemon's state and worker lanes,
// the GitHub listener's envelopes, each with its own delivery time), with every time set by hand so
// each number below is a hand count.
//
//   - TL-1, a spec-change run by the farm, as a VLX issue is: stage comments, hand-offs, a return,
//     an ask answered across a change of assignee, a block, and a pull request through a code owner's
//     approval and the merge queue, whose queue moves carry the pull request's last edit as their
//     updated_at, as GitHub sends them. Filed 2026-12-10 08:00, done 14:30.
//   - TL-2, a proof run by a Legion daemon: phases, a slot, the roles' claim states, an ask while
//     the issue waits on a person (the project's default assignee), a move back from reviewing.
//     Filed 2026-12-11 09:00, done 13:30.
//   - TL-3, a proof with Legion step records (one written twice), a worker resumed by a prompt
//     after a refused one, and a reopen. Filed 2026-12-12 10:00, done 12:00, opened 13:00, done 15:00.
//   - TL-4, an issue with no type: label and no stage visit. Filed 2026-12-12 09:00, done 10:00.
//   - TL-5, a spec-change with one stage visit still open. Filed 2026-12-12 20:00.
//   - TL-6, a docs issue done with a stage visit no record ended. Filed 2026-12-12 11:00, done 11:40.
const Project = "TL"

// Fixture collects the fixture's publishes, numbering Dispatch's events, the daemon's state
// sequence and its outbox keys as it goes.
type Fixture struct {
	T        *testing.T
	Event    int64
	Seq      int
	Outbox   int
	Publish  []telemetrytest.Publish
	stateID  string
	stateRun string
	// IDs names the sequence the fixture's comment, hand-off and GitHub ids come from; empty
	// gives random ids.
	IDs     string
	IDCount int
}

func NewFixture(t *testing.T) *Fixture {
	return &Fixture{T: t, Event: 70000, stateID: "4b1f2c3d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", stateRun: "6c7d8e9f-0a1b-4c2d-8e3f-4a5b6c7d8e9f"}
}

// At reads a fixture time, "2026-12-10T08:00:00Z".
func (f *Fixture) At(when string) time.Time {
	f.T.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, when)
	if err != nil {
		f.T.Fatal(err)
	}
	return parsed.UTC()
}

var (
	Farm   = model.Actor{Kind: "user", ID: "farm@example.com"}
	Person = model.Actor{Kind: "user", ID: "ann@example.com"}
	Daemon = model.Actor{Kind: "session", ID: "legion-daemon:" + Project}
)

// Session is a worker session's actor.
func Session(id string) model.Actor { return model.Actor{Kind: "session", ID: id} }

// Dispatch adds Dispatch's event kind of issue (of the project where issue is empty), written by
// actor at when, through the outbox's route; it answers the event's id.
func (f *Fixture) Dispatch(issue, kind, when string, actor model.Actor, payload map[string]any) int64 {
	f.T.Helper()
	f.Event++
	event := model.Event{ID: f.Event, Project: Project, Type: kind, Actor: actor, CreatedAt: f.At(when), Payload: payload}
	if issue != "" {
		event.IssueKey = &issue
	}
	data, err := json.Marshal(event)
	if err != nil {
		f.T.Fatal(err)
	}
	f.Publish = append(f.Publish, telemetrytest.Publish{Route: "dispatch-outbox", Event: data})
	return f.Event
}

// Issue adds a whole issue event: the issue as it stands after the write.
func (f *Fixture) Issue(key, kind, when, filed, status string, labels, blockedBy []string, assignee string) {
	f.T.Helper()
	payload := map[string]any{"key": key, "title": key + " title", "status": status, "labels": labels, "blocked_by": blockedBy,
		"assignee": assignee, "created_at": filed}
	if status == "done" {
		payload["closed_at"] = when
	}
	f.Dispatch(key, kind, when, Person, payload)
}

// NewID answers a new id: random, or the next UUIDv5 of the sequence ids names, so two fixtures
// that write the same steps write the same ids.
func (f *Fixture) NewID() string {
	if f.IDs == "" {
		return uuid.NewString()
	}
	f.IDCount++
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(f.IDs+"/"+strconv.Itoa(f.IDCount))).String()
}

// Comment adds a comment of issue with body, by actor, and answers its id.
func (f *Fixture) Comment(issue, when string, actor model.Actor, body string) string {
	f.T.Helper()
	id := f.NewID()
	f.Dispatch(issue, "comment.created", when, actor, map[string]any{"id": id, "body": body})
	return id
}

// Handoff adds a worker's hand-off of phase, and answers its id.
func (f *Fixture) Handoff(issue, when, worker, phase string) string {
	f.T.Helper()
	id := f.NewID()
	f.Dispatch(issue, "handoff.recorded", when, Session(worker), map[string]any{"handoff_id": id, "phase": phase, "version": 1})
	return id
}

// Ask adds an ask event carrying the ask after its write.
func (f *Fixture) Ask(issue, kind, when string, actor model.Actor, id, state, askedOf string) {
	f.T.Helper()
	f.Dispatch(issue, kind, when, actor, map[string]any{"id": id, "kind": "question", "state": state, "asked_of": askedOf})
}

// Record adds a step.recorded of issue as Dispatch publishes a record (dispatchRecordBy's route).
func (f *Fixture) Record(issue, when string, payload map[string]any) {
	f.T.Helper()
	f.Event++
	item, _, err := outbox.Envelope(model.Event{ID: f.Event, IssueKey: &issue, Project: Project, Type: "step.recorded",
		Actor: Daemon, CreatedAt: f.At(when), Payload: payload}, "")
	if err != nil {
		f.T.Fatal(err)
	}
	body, err := json.Marshal(item)
	if err != nil {
		f.T.Fatal(err)
	}
	f.Publish = append(f.Publish, telemetrytest.Publish{Route: "stored",
		Subject: "notifications.dispatch.record." + Project + "." + issue + ".step.recorded", Body: body})
}

// State adds one state message of the daemon committed at when, holding a change event of issue
// for each change.
func (f *Fixture) State(issue, when string, changes ...map[string]any) {
	f.T.Helper()
	f.Seq++
	f.Outbox++
	payload := map[string]any{"project": Project, "run": f.stateRun, "stateId": f.stateID, "firstSeq": f.Seq, "seq": f.Seq,
		"at":     f.At(when).Format("2006-01-02T15:04:05.000000Z"),
		"events": []map[string]any{{"seq": f.Seq, "kind": "change", "issue": issue, "changes": changes}}}
	f.Lane("state", payload)
}

// Change is one change of a state event; role names a claim's role.
func Change(field string, old, new any, role ...string) map[string]any {
	c := map[string]any{"field": field, "old": old, "new": new}
	if len(role) > 0 {
		c["role"] = role[0]
	}
	return c
}

// Worker adds one worker-lane message of the daemon at when.
func (f *Fixture) Worker(when string, events ...map[string]any) {
	f.T.Helper()
	f.Outbox++
	f.Lane("worker", map[string]any{"project": Project, "run": f.stateRun, "at": f.At(when).Format(time.RFC3339Nano), "events": events})
}

// Lane publishes payload on the daemon's lane through the listener's publish route.
func (f *Fixture) Lane(lane string, payload map[string]any) {
	f.T.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		f.T.Fatal(err)
	}
	f.Publish = append(f.Publish, telemetrytest.Publish{Route: "listener-publish", Topic: "notifications.legion.tl." + lane,
		Message: "TL " + lane, Source: "legion", DedupeKey: "legion-outbox:" + strconv.Itoa(f.Outbox), Payload: data})
}

// Github adds GitHub's delivery of event with body as the listener publishes it, delivered at when:
// the listener's envelopes (contracts.GithubEnvelopes) with their issued_at set to when, on the
// stored route.
func (f *Fixture) Github(event, when string, body map[string]any) {
	f.T.Helper()
	f.GithubAs(event, f.NewID(), when, body)
}

// GithubAs is github under GitHub's delivery id delivery, which names the delivery's fact key.
func (f *Fixture) GithubAs(event, delivery, when string, body map[string]any) {
	f.T.Helper()
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: body,
		EventID: f.NewID(), TraceID: f.NewID()}, "")
	if len(items) == 0 {
		f.T.Fatalf("the listener publishes GitHub's %s delivery nowhere", event)
	}
	for _, item := range items {
		item.IssuedAt = f.At(when).UnixMilli()
		data, err := json.Marshal(item)
		if err != nil {
			f.T.Fatal(err)
		}
		f.Publish = append(f.Publish, telemetrytest.Publish{Route: "stored", Subject: item.Topic, Body: data})
	}
}

// PullRequest is GitHub's pull_request delivery of acme/widgets#<number> with action, delivered at
// when, the pull request last edited at edited (its updated_at, which a queue move leaves as it is).
func (f *Fixture) PullRequest(number int, action, when, edited string, extra map[string]any, merged bool) {
	f.T.Helper()
	pr := map[string]any{"number": number, "state": "open", "merged": merged, "updated_at": edited, "head": map[string]any{"sha": "1111111111111111111111111111111111111111", "ref": "tl-1"}}
	if merged {
		pr["state"], pr["merged_at"] = "closed", when
	}
	body := map[string]any{"action": action, "number": number, "pull_request": pr, "repository": map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "octo"}}
	for k, v := range extra {
		body[k] = v
	}
	f.Github("pull_request", when, body)
}

// Review is GitHub's pull_request_review delivery of acme/widgets#7, submitted and delivered at when.
func (f *Fixture) Review(state, when string, id int) {
	f.T.Helper()
	f.Github("pull_request_review", when, map[string]any{"action": "submitted",
		"review":       map[string]any{"id": id, "state": state, "submitted_at": when, "commit_id": "1111111111111111111111111111111111111111"},
		"pull_request": map[string]any{"number": 7, "head": map[string]any{"sha": "1111111111111111111111111111111111111111"}},
		"repository":   map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "octo"}})
}

// Send publishes every publish of the fixture and waits until the reader has stored them.
func (f *Fixture) Send(store *telemetrytest.Store) {
	f.T.Helper()
	for _, publish := range f.Publish {
		telemetrytest.Direct(f.T, store, publish)
	}
	store.Settle(f.T)
}

// TimelineIssues builds the fixture's six issues and answers it.
func TimelineIssues(t *testing.T) *Fixture {
	return TimelineIssuesOf(NewFixture(t))
}

// TimelineIssuesOf builds the fixture's six issues in f and answers it.
func TimelineIssuesOf(f *Fixture) *Fixture {
	d := func(day, hm string) string { return "2026-12-" + day + "T" + hm + ":00Z" }

	// The project's default assignee, the person an ask of an issue with no assignee waits on.
	f.Dispatch("", "settings.project_default_assignee.updated", d("01", "00:00"), Person, map[string]any{"assignee": "dee@example.com"})

	// TL-1.
	filed := d("10", "08:00")
	spec := []string{"type:spec-change"}
	f.Issue("TL-1", "issue.created", filed, filed, "triage", spec, []string{}, "ann@example.com")
	f.Issue("TL-1", "issue.updated", d("10", "08:05"), filed, "todo", spec, []string{"TL-9"}, "ann@example.com")
	f.Issue("TL-1", "issue.updated", d("10", "08:08"), filed, "todo", spec, []string{}, "ann@example.com")
	f.Comment("TL-1", d("10", "08:10"), Farm, "Stage started: architect tl-1-architect\nSession: ses_arch\nModel: model-a")
	f.Comment("TL-1", d("10", "08:20"), Farm, "Stage ended: tl-1-architect, exit 0")
	f.Comment("TL-1", d("10", "08:30"), Session("ses_plan"), "Planning notes.")
	f.Ask("TL-1", "ask.opened", d("10", "08:40"), Session("ses_plan"), "ask-1", "open", "")
	f.Handoff("TL-1", d("10", "09:00"), "ses_plan", "plan")
	f.Issue("TL-1", "issue.updated", d("10", "09:05"), filed, "todo", spec, []string{}, "bob@example.com")
	f.Comment("TL-1", d("10", "09:10"), Farm, "Stage started: implementer tl-1-implementer\nSession: ses_impl\nModel: model-a")
	f.Ask("TL-1", "ask.answered", d("10", "09:20"), Person, "ask-1", "answered", "")
	f.Handoff("TL-1", d("10", "10:00"), "ses_impl", "implement")
	f.Comment("TL-1", d("10", "10:05"), Farm, "Stage ended: tl-1-implementer, exit 0")
	f.Comment("TL-1", d("10", "10:20"), Farm, "Stage started: tester tl-1-tester\nSession: ses_test\nModel: model-b")
	tested := f.Handoff("TL-1", d("10", "10:50"), "ses_test", "test")
	f.Comment("TL-1", d("10", "11:00"), Farm, "Stage started: implementer tl-1-implementer-r2\nSession: ses_impl2\nModel: model-a")
	f.Handoff("TL-1", d("10", "11:40"), "ses_impl2", "implement")
	f.Comment("TL-1", d("10", "11:45"), Farm, "Stage ended: tl-1-implementer-r2, exit 0")
	// The return names the tester's hand-off, not the newest visit ended before it (the implementer's).
	f.Comment("TL-1", d("10", "11:47"), Farm, "Return 1: B6\n\nRecord: dispatch://TL-1/handoff (id "+tested+")\n\nThe parser test fails on an empty file.")
	f.Comment("TL-1", d("10", "11:50"), Farm, "Stage started: tester tl-1-tester-r2\nSession: ses_test2\nModel: model-b")
	f.Comment("TL-1", d("10", "12:10"), Farm, "Stage ended: tl-1-tester-r2, exit 0")
	f.Comment("TL-1", d("10", "12:15"), Farm, "Stage started: reviewer tl-1-reviewer\nSession: ses_rev\nModel: model-c")
	// A second reviewer runs beside the first: each hand-off joins its own session's visit.
	f.Comment("TL-1", d("10", "12:20"), Farm, "Stage started: reviewer tl-1-reviewer-b\nSession: ses_rev2\nModel: model-c")
	f.PullRequest(7, "opened", d("10", "12:30"), d("10", "12:30"), nil, false)
	f.Review("commented", d("10", "12:35"), 501)
	f.Handoff("TL-1", d("10", "12:40"), "ses_rev2", "review")
	f.Review("commented", d("10", "12:44"), 502)
	f.Handoff("TL-1", d("10", "12:45"), "ses_rev", "review")
	f.Comment("TL-1", d("10", "12:46"), Farm, "Stage ended: tl-1-reviewer, exit 0")
	f.Dispatch("TL-1", "issue.pull_request_attribution_changed", d("10", "12:50"), Daemon, map[string]any{"repo": "acme/widgets", "number": 7, "from": "", "to": "TL-1"})
	// Pull request 8 was credited to TL-1, then to TL-2: the newest credit decides, so its delivery is TL-2's.
	f.Dispatch("TL-1", "issue.pull_request_attribution_changed", d("10", "12:51"), Daemon, map[string]any{"repo": "acme/widgets", "number": 8, "from": "", "to": "TL-1"})
	f.Dispatch("TL-2", "issue.pull_request_attribution_changed", d("10", "12:52"), Daemon, map[string]any{"repo": "acme/widgets", "number": 8, "from": "TL-1", "to": "TL-2"})
	f.PullRequest(8, "opened", d("10", "12:52"), d("10", "12:52"), nil, false)
	f.Review("approved", d("10", "13:30"), 503)
	// The queue moves carry the opening's 12:30 as updated_at, as GitHub leaves it at a queue move.
	f.PullRequest(7, "enqueued", d("10", "13:32"), d("10", "12:30"), nil, false)
	f.PullRequest(7, "dequeued", d("10", "14:00"), d("10", "12:30"), map[string]any{"reason": "MERGE"}, false)
	f.PullRequest(7, "closed", d("10", "14:00"), d("10", "14:00"), nil, true)
	f.Comment("TL-1", d("10", "14:10"), Farm, "Stage started: architect tl-1-architect-r2\nSession: ses_arch2\nModel: model-a")
	f.Comment("TL-1", d("10", "14:20"), Farm, "Stage ended: tl-1-architect-r2, exit 0")
	f.Issue("TL-1", "issue.closed", d("10", "14:30"), filed, "done", spec, []string{}, "bob@example.com")

	// TL-2.
	filed = d("11", "09:00")
	proof := []string{"type:proof"}
	f.Issue("TL-2", "issue.created", filed, filed, "todo", proof, []string{}, "")
	f.State("TL-2", d("11", "09:01"), Change("phase", nil, "admitted"), Change("slot", nil, 0))
	f.State("TL-2", d("11", "09:01"), Change("claim", nil, "queued", "architect"))
	f.State("TL-2", d("11", "09:02"), Change("claim", "queued", "working", "architect"))
	f.State("TL-2", d("11", "09:10"), Change("claim", "working", "idle", "architect"))
	f.State("TL-2", d("11", "09:12"), Change("phase", "admitted", "awaiting_person"),
		Change("waitingOn", nil, map[string]any{"ask": "ask-2", "kind": "ask", "since": d("11", "09:12")}), Change("slot", 0, nil))
	f.Ask("TL-2", "ask.opened", d("11", "09:12"), Session("ses_arch_tl2"), "ask-2", "open", "")
	f.Ask("TL-2", "ask.answered", d("11", "09:40"), Person, "ask-2", "answered", "")
	f.State("TL-2", d("11", "09:40"), Change("phase", "awaiting_person", "planning"), Change("waitingOn", map[string]any{"kind": "ask"}, nil))
	f.State("TL-2", d("11", "09:40"), Change("claim", "idle", nil, "architect"))
	f.State("TL-2", d("11", "09:45"), Change("slot", nil, 1))
	f.State("TL-2", d("11", "09:45"), Change("claim", nil, "queued", "planner"))
	f.State("TL-2", d("11", "09:47"), Change("claim", "queued", "working", "planner"))
	f.State("TL-2", d("11", "10:20"), Change("claim", "working", "idle", "planner"))
	f.State("TL-2", d("11", "10:30"), Change("phase", "planning", "implementing"))
	f.State("TL-2", d("11", "10:30"), Change("claim", "idle", nil, "planner"))
	f.State("TL-2", d("11", "10:30"), Change("claim", nil, "queued", "implementer"))
	f.State("TL-2", d("11", "10:32"), Change("claim", "queued", "working", "implementer"))
	f.State("TL-2", d("11", "11:20"), Change("claim", "working", "idle", "implementer"))
	f.State("TL-2", d("11", "11:30"), Change("phase", "implementing", "testing"))
	f.State("TL-2", d("11", "11:30"), Change("claim", "idle", nil, "implementer"))
	f.State("TL-2", d("11", "11:31"), Change("claim", nil, "working", "tester"))
	f.Handoff("TL-2", d("11", "11:50"), "ses_test_tl2", "test")
	f.State("TL-2", d("11", "11:50"), Change("claim", "working", "idle", "tester"))
	f.State("TL-2", d("11", "12:00"), Change("phase", "testing", "reviewing"))
	f.State("TL-2", d("11", "12:00"), Change("claim", "idle", nil, "tester"))
	f.State("TL-2", d("11", "12:00"), Change("claim", nil, "working", "reviewer"))
	f.State("TL-2", d("11", "12:20"), Change("claim", "working", "idle", "reviewer"))
	f.State("TL-2", d("11", "12:30"), Change("phase", "reviewing", "implementing"))
	f.State("TL-2", d("11", "12:30"), Change("claim", "idle", nil, "reviewer"))
	f.State("TL-2", d("11", "12:31"), Change("claim", nil, "working", "implementer"))
	f.State("TL-2", d("11", "12:50"), Change("claim", "working", "idle", "implementer"))
	f.State("TL-2", d("11", "13:00"), Change("phase", "implementing", "reviewing"))
	f.State("TL-2", d("11", "13:00"), Change("claim", "idle", nil, "implementer"))
	f.State("TL-2", d("11", "13:00"), Change("claim", nil, "working", "reviewer"))
	f.State("TL-2", d("11", "13:10"), Change("claim", "working", "idle", "reviewer"))
	f.State("TL-2", d("11", "13:15"), Change("phase", "reviewing", "merging"))
	f.State("TL-2", d("11", "13:15"), Change("claim", "idle", nil, "reviewer"))
	f.State("TL-2", d("11", "13:15"), Change("claim", nil, "working", "merger"))
	f.State("TL-2", d("11", "13:20"), Change("claim", "working", "idle", "merger"))
	f.State("TL-2", d("11", "13:30"), Change("phase", "merging", "done"), Change("slot", 1, nil))
	f.State("TL-2", d("11", "13:30"), Change("claim", "idle", nil, "merger"))
	f.Issue("TL-2", "issue.closed", d("11", "13:30"), filed, "done", proof, []string{}, "")

	// TL-3.
	filed = d("12", "10:00")
	f.Issue("TL-3", "issue.created", filed, filed, "todo", proof, []string{}, "")
	f.Record("TL-3", d("12", "10:40"), map[string]any{"id": "step-1", "kind": "step", "role": "tester", "started_at": d("12", "10:10"), "ended_at": d("12", "10:40"), "result": "passed", "session": "ses_t3", "attempt": 1})
	f.Worker(d("12", "10:44"), map[string]any{"kind": "launch", "issue": "TL-3", "role": "implementer", "session": "ses_i3", "model": "model-i", "release": "legion-v52.0.0", "start": "fresh"})
	// The implementer's run is written twice: running, then failed with a return. The newest write counts.
	f.Record("TL-3", d("12", "10:45"), map[string]any{"id": "step-2", "kind": "step", "role": "implementer", "started_at": d("12", "10:45"), "session": "ses_i3", "attempt": 1})
	f.Record("TL-3", d("12", "11:30"), map[string]any{"id": "step-2", "kind": "step", "role": "implementer", "started_at": d("12", "10:45"), "ended_at": d("12", "11:30"), "result": "failed", "returned_to": 1, "session": "ses_i3", "attempt": 1})
	f.Record("TL-3", d("12", "11:50"), map[string]any{"id": "step-3", "kind": "step", "role": "tester", "started_at": d("12", "11:35"), "ended_at": d("12", "11:50"), "result": "passed", "session": "ses_t3b", "attempt": 2})
	f.Record("TL-3", d("12", "11:55"), map[string]any{"id": "step-4", "kind": "retro", "role": "implementer", "started_at": d("12", "11:50"), "ended_at": d("12", "11:55"), "result": "passed"})
	f.Issue("TL-3", "issue.updated", d("12", "12:00"), filed, "done", proof, []string{}, "")
	f.Issue("TL-3", "issue.updated", d("12", "13:00"), filed, "in_progress", proof, []string{}, "")
	// A prompt the worker refused, then one it took: the resumed visit starts at the second.
	f.Worker(d("12", "13:05"), map[string]any{"kind": "prompt", "issue": "TL-3", "role": "implementer", "session": "ses_i3", "delivery": "d1", "send": "s1", "reason": "implementer start"})
	f.Worker(d("12", "13:06"), map[string]any{"kind": "prompt_refused", "issue": "TL-3", "role": "implementer", "session": "ses_i3", "delivery": "d1", "send": "s1", "reason": "busy"})
	f.Worker(d("12", "13:10"), map[string]any{"kind": "prompt", "issue": "TL-3", "role": "implementer", "session": "ses_i3", "delivery": "d2", "send": "s2", "reason": "implementer start"},
		map[string]any{"kind": "prompt_result", "issue": "TL-3", "role": "implementer", "session": "ses_i3", "delivery": "d2", "send": "s2", "outcome": "sent"})
	f.Handoff("TL-3", d("12", "13:30"), "ses_i3", "implement")
	f.Record("TL-3", d("12", "14:30"), map[string]any{"id": "step-5", "kind": "merge", "role": "merger", "started_at": d("12", "14:00"), "ended_at": d("12", "14:30"), "result": "passed"})
	f.Issue("TL-3", "issue.updated", d("12", "15:00"), filed, "done", proof, []string{}, "")
	// A tester's claim after the issue is done, which overlaps none of the tester's visits: it gives
	// them no working time.
	f.State("TL-3", d("12", "16:00"), Change("claim", nil, "working", "tester"))
	f.State("TL-3", d("12", "16:10"), Change("claim", "working", nil, "tester"))

	// TL-4.
	filed = d("12", "09:00")
	f.Issue("TL-4", "issue.created", filed, filed, "todo", []string{}, []string{}, "")
	f.Issue("TL-4", "issue.closed", d("12", "10:00"), filed, "done", []string{}, []string{}, "")

	// TL-5.
	filed = d("12", "20:00")
	f.Issue("TL-5", "issue.created", filed, filed, "todo", spec, []string{}, "ann@example.com")
	f.Comment("TL-5", d("12", "20:10"), Farm, "Stage started: implementer tl-5-implementer\nSession: ses_impl5\nModel: model-a")

	// TL-6.
	filed = d("12", "11:00")
	f.Issue("TL-6", "issue.created", filed, filed, "todo", []string{"type:docs"}, []string{}, "ann@example.com")
	f.Comment("TL-6", d("12", "11:10"), Farm, "Stage started: writer tl-6-writer\nSession: ses_writer6\nModel: model-a")
	f.Issue("TL-6", "issue.closed", d("12", "11:40"), filed, "done", []string{"type:docs"}, []string{}, "ann@example.com")
	return f
}
