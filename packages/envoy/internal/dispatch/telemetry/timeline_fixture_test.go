package telemetry_test

import (
	"encoding/json"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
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
const timelineProject = "TL"

// timelineFixture collects the fixture's publishes, numbering Dispatch's events, the daemon's state
// sequence and its outbox keys as it goes.
type timelineFixture struct {
	t        *testing.T
	event    int64
	seq      int
	outbox   int
	publish  []telemetrytest.Publish
	stateID  string
	stateRun string
	// ids names the sequence the fixture's comment, hand-off and GitHub ids come from; empty
	// gives random ids.
	ids     string
	idCount int
}

func newTimelineFixture(t *testing.T) *timelineFixture {
	return &timelineFixture{t: t, event: 70000, stateID: "4b1f2c3d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", stateRun: "6c7d8e9f-0a1b-4c2d-8e3f-4a5b6c7d8e9f"}
}

// at reads a fixture time, "2026-12-10T08:00:00Z".
func (f *timelineFixture) at(when string) time.Time {
	f.t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, when)
	if err != nil {
		f.t.Fatal(err)
	}
	return parsed.UTC()
}

var (
	farm   = model.Actor{Kind: "user", ID: "farm@example.com"}
	person = model.Actor{Kind: "user", ID: "ann@example.com"}
	daemon = model.Actor{Kind: "session", ID: "legion-daemon:" + timelineProject}
)

// session is a worker session's actor.
func session(id string) model.Actor { return model.Actor{Kind: "session", ID: id} }

// dispatch adds Dispatch's event kind of issue (of the project where issue is empty), written by
// actor at when, through the outbox's route; it answers the event's id.
func (f *timelineFixture) dispatch(issue, kind, when string, actor model.Actor, payload map[string]any) int64 {
	f.t.Helper()
	f.event++
	event := model.Event{ID: f.event, Project: timelineProject, Type: kind, Actor: actor, CreatedAt: f.at(when), Payload: payload}
	if issue != "" {
		event.IssueKey = &issue
	}
	data, err := json.Marshal(event)
	if err != nil {
		f.t.Fatal(err)
	}
	f.publish = append(f.publish, telemetrytest.Publish{Route: "dispatch-outbox", Event: data})
	return f.event
}

// issue adds a whole issue event: the issue as it stands after the write.
func (f *timelineFixture) issue(key, kind, when, filed, status string, labels, blockedBy []string, assignee string) {
	f.t.Helper()
	payload := map[string]any{"key": key, "title": key + " title", "status": status, "labels": labels, "blocked_by": blockedBy,
		"assignee": assignee, "created_at": filed}
	if status == "done" {
		payload["closed_at"] = when
	}
	f.dispatch(key, kind, when, person, payload)
}

// newID answers a new id: random, or the next UUIDv5 of the sequence ids names, so two fixtures
// that write the same steps write the same ids.
func (f *timelineFixture) newID() string {
	if f.ids == "" {
		return uuid.NewString()
	}
	f.idCount++
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte(f.ids+"/"+strconv.Itoa(f.idCount))).String()
}

// comment adds a comment of issue with body, by actor, and answers its id.
func (f *timelineFixture) comment(issue, when string, actor model.Actor, body string) string {
	f.t.Helper()
	id := f.newID()
	f.dispatch(issue, "comment.created", when, actor, map[string]any{"id": id, "body": body})
	return id
}

// handoff adds a worker's hand-off of phase, and answers its id.
func (f *timelineFixture) handoff(issue, when, worker, phase string) string {
	f.t.Helper()
	id := f.newID()
	f.dispatch(issue, "handoff.recorded", when, session(worker), map[string]any{"handoff_id": id, "phase": phase, "version": 1})
	return id
}

// ask adds an ask event carrying the ask after its write.
func (f *timelineFixture) ask(issue, kind, when string, actor model.Actor, id, state, askedOf string) {
	f.t.Helper()
	f.dispatch(issue, kind, when, actor, map[string]any{"id": id, "kind": "question", "state": state, "asked_of": askedOf})
}

// record adds a step.recorded of issue as Dispatch publishes a record (dispatchRecordBy's route).
func (f *timelineFixture) record(issue, when string, payload map[string]any) {
	f.t.Helper()
	f.recordBy(daemon, issue, when, payload)
}

func (f *timelineFixture) recordBy(actor model.Actor, issue, when string, payload map[string]any) {
	f.t.Helper()
	f.event++
	raw, err := json.Marshal(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	stored, err := model.DecodeEventPayload(model.StepRecordedEventType, raw)
	if err != nil {
		f.t.Fatal(err)
	}
	item, _, err := telemetrytest.OutboxEnvelope(model.Event{ID: f.event, IssueKey: &issue, Project: timelineProject, Type: model.StepRecordedEventType,
		Actor: actor, CreatedAt: f.at(when), Payload: stored}, "")
	if err != nil {
		f.t.Fatal(err)
	}
	body, err := json.Marshal(item)
	if err != nil {
		f.t.Fatal(err)
	}
	f.publish = append(f.publish, telemetrytest.Publish{Route: "stored",
		Subject: "notifications.dispatch.record." + timelineProject + "." + issue + ".step.recorded", Body: body})
}

// state adds one state message of the daemon committed at when, holding a change event of issue
// for each change.
func (f *timelineFixture) state(issue, when string, changes ...map[string]any) {
	f.t.Helper()
	f.seq++
	f.outbox++
	payload := map[string]any{"project": timelineProject, "run": f.stateRun, "stateId": f.stateID, "firstSeq": f.seq, "seq": f.seq,
		"at":     f.at(when).Format("2006-01-02T15:04:05.000000Z"),
		"events": []map[string]any{{"seq": f.seq, "kind": "change", "issue": issue, "changes": changes}}}
	f.lane("state", payload)
}

// change is one change of a state event; role names a claim's role.
func change(field string, old, new any, role ...string) map[string]any {
	c := map[string]any{"field": field, "old": old, "new": new}
	if len(role) > 0 {
		c["role"] = role[0]
	}
	return c
}

// worker adds one worker-lane message of the daemon at when.
func (f *timelineFixture) worker(when string, events ...map[string]any) {
	f.t.Helper()
	f.outbox++
	f.lane("worker", map[string]any{"project": timelineProject, "run": f.stateRun, "at": f.at(when).Format(time.RFC3339Nano), "events": events})
}

// lane publishes payload on the daemon's lane through the listener's publish route.
func (f *timelineFixture) lane(lane string, payload map[string]any) {
	f.t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	f.publish = append(f.publish, telemetrytest.Publish{Route: "listener-publish", Topic: "notifications.legion.tl." + lane,
		Message: "TL " + lane, Source: "legion", DedupeKey: "legion-outbox:" + strconv.Itoa(f.outbox), Payload: data})
}

// github adds GitHub's delivery of event with body as the listener publishes it, delivered at when:
// the listener's envelopes (contracts.GithubEnvelopes) with their issued_at set to when, on the
// stored route.
func (f *timelineFixture) github(event, when string, body map[string]any) {
	f.t.Helper()
	f.githubAs(event, f.newID(), when, body)
}

// githubAs is github under GitHub's delivery id delivery, which names the delivery's fact key.
func (f *timelineFixture) githubAs(event, delivery, when string, body map[string]any) {
	f.t.Helper()
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: body,
		EventID: f.newID(), TraceID: f.newID()}, "")
	if len(items) == 0 {
		f.t.Fatalf("the listener publishes GitHub's %s delivery nowhere", event)
	}
	for _, item := range items {
		item.IssuedAt = f.at(when).UnixMilli()
		data, err := json.Marshal(item)
		if err != nil {
			f.t.Fatal(err)
		}
		f.publish = append(f.publish, telemetrytest.Publish{Route: "stored", Subject: item.Topic, Body: data})
	}
}

// pullRequest is GitHub's pull_request delivery of acme/widgets#<number> with action, delivered at
// when, the pull request last edited at edited (its updated_at, which a queue move leaves as it is).
func (f *timelineFixture) pullRequest(number int, action, when, edited string, extra map[string]any, merged bool) {
	f.t.Helper()
	pr := map[string]any{"number": number, "state": "open", "merged": merged, "updated_at": edited, "head": map[string]any{"sha": "1111111111111111111111111111111111111111", "ref": "tl-1"}}
	if merged {
		pr["state"], pr["merged_at"] = "closed", when
	}
	body := map[string]any{"action": action, "number": number, "pull_request": pr, "repository": map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "octo"}}
	for k, v := range extra {
		body[k] = v
	}
	f.github("pull_request", when, body)
}

// review is GitHub's pull_request_review delivery of acme/widgets#7, submitted and delivered at when.
func (f *timelineFixture) review(state, when string, id int) {
	f.t.Helper()
	f.github("pull_request_review", when, map[string]any{"action": "submitted",
		"review":       map[string]any{"id": id, "state": state, "submitted_at": when, "commit_id": "1111111111111111111111111111111111111111"},
		"pull_request": map[string]any{"number": 7, "head": map[string]any{"sha": "1111111111111111111111111111111111111111"}},
		"repository":   map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "octo"}})
}

// send publishes every publish of the fixture and waits until the reader has stored them.
func (f *timelineFixture) send(store *telemetrytest.Store) {
	f.t.Helper()
	for _, publish := range f.publish {
		telemetrytest.Direct(f.t, store, publish)
	}
	store.Settle(f.t)
}

// timelineIssues builds the fixture's six issues and answers it.
func timelineIssues(t *testing.T) *timelineFixture {
	return timelineIssuesOf(newTimelineFixture(t))
}

// timelineIssuesOf builds the fixture's six issues in f and answers it.
func timelineIssuesOf(f *timelineFixture) *timelineFixture {
	d := func(day, hm string) string { return "2026-12-" + day + "T" + hm + ":00Z" }

	// The project's default assignee, the person an ask of an issue with no assignee waits on.
	f.dispatch("", "settings.project_default_assignee.updated", d("01", "00:00"), person, map[string]any{"assignee": "dee@example.com"})

	// TL-1.
	filed := d("10", "08:00")
	spec := []string{"type:spec-change"}
	f.issue("TL-1", "issue.created", filed, filed, "triage", spec, []string{}, "ann@example.com")
	f.issue("TL-1", "issue.updated", d("10", "08:05"), filed, "todo", spec, []string{"TL-9"}, "ann@example.com")
	f.issue("TL-1", "issue.updated", d("10", "08:08"), filed, "todo", spec, []string{}, "ann@example.com")
	f.comment("TL-1", d("10", "08:10"), farm, "Stage started: architect tl-1-architect\nSession: ses_arch\nModel: model-a")
	f.comment("TL-1", d("10", "08:20"), farm, "Stage ended: tl-1-architect, exit 0")
	f.comment("TL-1", d("10", "08:30"), session("ses_plan"), "Planning notes.")
	f.ask("TL-1", "ask.opened", d("10", "08:40"), session("ses_plan"), "ask-1", "open", "")
	f.handoff("TL-1", d("10", "09:00"), "ses_plan", "plan")
	f.issue("TL-1", "issue.updated", d("10", "09:05"), filed, "todo", spec, []string{}, "bob@example.com")
	f.comment("TL-1", d("10", "09:10"), farm, "Stage started: implementer tl-1-implementer\nSession: ses_impl\nModel: model-a")
	f.ask("TL-1", "ask.answered", d("10", "09:20"), person, "ask-1", "answered", "")
	f.handoff("TL-1", d("10", "10:00"), "ses_impl", "implement")
	f.comment("TL-1", d("10", "10:05"), farm, "Stage ended: tl-1-implementer, exit 0")
	f.comment("TL-1", d("10", "10:20"), farm, "Stage started: tester tl-1-tester\nSession: ses_test\nModel: model-b")
	tested := f.handoff("TL-1", d("10", "10:50"), "ses_test", "test")
	f.comment("TL-1", d("10", "11:00"), farm, "Stage started: implementer tl-1-implementer-r2\nSession: ses_impl2\nModel: model-a")
	f.handoff("TL-1", d("10", "11:40"), "ses_impl2", "implement")
	f.comment("TL-1", d("10", "11:45"), farm, "Stage ended: tl-1-implementer-r2, exit 0")
	// The return names the tester's hand-off, not the newest visit ended before it (the implementer's).
	f.comment("TL-1", d("10", "11:47"), farm, "Return 1: B6\n\nRecord: dispatch://TL-1/handoff (id "+tested+")\n\nThe parser test fails on an empty file.")
	f.comment("TL-1", d("10", "11:50"), farm, "Stage started: tester tl-1-tester-r2\nSession: ses_test2\nModel: model-b")
	f.comment("TL-1", d("10", "12:10"), farm, "Stage ended: tl-1-tester-r2, exit 0")
	f.comment("TL-1", d("10", "12:15"), farm, "Stage started: reviewer tl-1-reviewer\nSession: ses_rev\nModel: model-c")
	// A second reviewer runs beside the first: each hand-off joins its own session's visit.
	f.comment("TL-1", d("10", "12:20"), farm, "Stage started: reviewer tl-1-reviewer-b\nSession: ses_rev2\nModel: model-c")
	f.pullRequest(7, "opened", d("10", "12:30"), d("10", "12:30"), nil, false)
	f.review("commented", d("10", "12:35"), 501)
	f.handoff("TL-1", d("10", "12:40"), "ses_rev2", "review")
	f.review("commented", d("10", "12:44"), 502)
	f.handoff("TL-1", d("10", "12:45"), "ses_rev", "review")
	f.comment("TL-1", d("10", "12:46"), farm, "Stage ended: tl-1-reviewer, exit 0")
	f.dispatch("TL-1", "issue.pull_request_attribution_changed", d("10", "12:50"), daemon, map[string]any{"repo": "acme/widgets", "number": 7, "from": "", "to": "TL-1"})
	// Pull request 8 was credited to TL-1, then to TL-2: the newest credit decides, so its delivery is TL-2's.
	f.dispatch("TL-1", "issue.pull_request_attribution_changed", d("10", "12:51"), daemon, map[string]any{"repo": "acme/widgets", "number": 8, "from": "", "to": "TL-1"})
	f.dispatch("TL-2", "issue.pull_request_attribution_changed", d("10", "12:52"), daemon, map[string]any{"repo": "acme/widgets", "number": 8, "from": "TL-1", "to": "TL-2"})
	f.pullRequest(8, "opened", d("10", "12:52"), d("10", "12:52"), nil, false)
	f.review("approved", d("10", "13:30"), 503)
	// The queue moves carry the opening's 12:30 as updated_at, as GitHub leaves it at a queue move.
	f.pullRequest(7, "enqueued", d("10", "13:32"), d("10", "12:30"), nil, false)
	f.pullRequest(7, "dequeued", d("10", "14:00"), d("10", "12:30"), map[string]any{"reason": "MERGE"}, false)
	f.pullRequest(7, "closed", d("10", "14:00"), d("10", "14:00"), nil, true)
	f.comment("TL-1", d("10", "14:10"), farm, "Stage started: architect tl-1-architect-r2\nSession: ses_arch2\nModel: model-a")
	f.comment("TL-1", d("10", "14:20"), farm, "Stage ended: tl-1-architect-r2, exit 0")
	f.issue("TL-1", "issue.closed", d("10", "14:30"), filed, "done", spec, []string{}, "bob@example.com")

	// TL-2.
	filed = d("11", "09:00")
	proof := []string{"type:proof"}
	f.issue("TL-2", "issue.created", filed, filed, "todo", proof, []string{}, "")
	f.state("TL-2", d("11", "09:01"), change("phase", nil, "admitted"), change("slot", nil, 0))
	f.state("TL-2", d("11", "09:01"), change("claim", nil, "queued", "architect"))
	f.state("TL-2", d("11", "09:02"), change("claim", "queued", "working", "architect"))
	f.state("TL-2", d("11", "09:10"), change("claim", "working", "idle", "architect"))
	f.state("TL-2", d("11", "09:12"), change("phase", "admitted", "awaiting_person"),
		change("waitingOn", nil, map[string]any{"ask": "ask-2", "kind": "ask", "since": d("11", "09:12")}), change("slot", 0, nil))
	f.ask("TL-2", "ask.opened", d("11", "09:12"), session("ses_arch_tl2"), "ask-2", "open", "")
	f.ask("TL-2", "ask.answered", d("11", "09:40"), person, "ask-2", "answered", "")
	f.state("TL-2", d("11", "09:40"), change("phase", "awaiting_person", "planning"), change("waitingOn", map[string]any{"kind": "ask"}, nil))
	f.state("TL-2", d("11", "09:40"), change("claim", "idle", nil, "architect"))
	f.state("TL-2", d("11", "09:45"), change("slot", nil, 1))
	f.state("TL-2", d("11", "09:45"), change("claim", nil, "queued", "planner"))
	f.state("TL-2", d("11", "09:47"), change("claim", "queued", "working", "planner"))
	f.state("TL-2", d("11", "10:20"), change("claim", "working", "idle", "planner"))
	f.state("TL-2", d("11", "10:30"), change("phase", "planning", "implementing"))
	f.state("TL-2", d("11", "10:30"), change("claim", "idle", nil, "planner"))
	f.state("TL-2", d("11", "10:30"), change("claim", nil, "queued", "implementer"))
	f.state("TL-2", d("11", "10:32"), change("claim", "queued", "working", "implementer"))
	f.state("TL-2", d("11", "11:20"), change("claim", "working", "idle", "implementer"))
	f.state("TL-2", d("11", "11:30"), change("phase", "implementing", "testing"))
	f.state("TL-2", d("11", "11:30"), change("claim", "idle", nil, "implementer"))
	f.state("TL-2", d("11", "11:31"), change("claim", nil, "working", "tester"))
	f.handoff("TL-2", d("11", "11:50"), "ses_test_tl2", "test")
	f.state("TL-2", d("11", "11:50"), change("claim", "working", "idle", "tester"))
	f.state("TL-2", d("11", "12:00"), change("phase", "testing", "reviewing"))
	f.state("TL-2", d("11", "12:00"), change("claim", "idle", nil, "tester"))
	f.state("TL-2", d("11", "12:00"), change("claim", nil, "working", "reviewer"))
	f.state("TL-2", d("11", "12:20"), change("claim", "working", "idle", "reviewer"))
	f.state("TL-2", d("11", "12:30"), change("phase", "reviewing", "implementing"))
	f.state("TL-2", d("11", "12:30"), change("claim", "idle", nil, "reviewer"))
	f.state("TL-2", d("11", "12:31"), change("claim", nil, "working", "implementer"))
	f.state("TL-2", d("11", "12:50"), change("claim", "working", "idle", "implementer"))
	f.state("TL-2", d("11", "13:00"), change("phase", "implementing", "reviewing"))
	f.state("TL-2", d("11", "13:00"), change("claim", "idle", nil, "implementer"))
	f.state("TL-2", d("11", "13:00"), change("claim", nil, "working", "reviewer"))
	f.state("TL-2", d("11", "13:10"), change("claim", "working", "idle", "reviewer"))
	f.state("TL-2", d("11", "13:15"), change("phase", "reviewing", "merging"))
	f.state("TL-2", d("11", "13:15"), change("claim", "idle", nil, "reviewer"))
	f.state("TL-2", d("11", "13:15"), change("claim", nil, "working", "merger"))
	f.state("TL-2", d("11", "13:20"), change("claim", "working", "idle", "merger"))
	f.state("TL-2", d("11", "13:30"), change("phase", "merging", "done"), change("slot", 1, nil))
	f.state("TL-2", d("11", "13:30"), change("claim", "idle", nil, "merger"))
	f.issue("TL-2", "issue.closed", d("11", "13:30"), filed, "done", proof, []string{}, "")

	// TL-3.
	filed = d("12", "10:00")
	f.issue("TL-3", "issue.created", filed, filed, "todo", proof, []string{}, "")
	f.record("TL-3", d("12", "10:40"), map[string]any{"id": "step-1", "kind": "step", "role": "tester", "started_at": d("12", "10:10"), "ended_at": d("12", "10:40"), "result": "passed", "session": "ses_t3", "attempt": 1})
	f.worker(d("12", "10:44"), map[string]any{"kind": "launch", "issue": "TL-3", "role": "implementer", "session": "ses_i3", "model": "model-i", "release": "legion-v52.0.0", "start": "fresh"})
	// The implementer's run is written twice: running, then failed with a return. The newest write counts.
	f.record("TL-3", d("12", "10:45"), map[string]any{"id": "step-2", "kind": "step", "role": "implementer", "started_at": d("12", "10:45"), "session": "ses_i3", "attempt": 1})
	f.record("TL-3", d("12", "11:30"), map[string]any{"id": "step-2", "kind": "step", "role": "implementer", "started_at": d("12", "10:45"), "ended_at": d("12", "11:30"), "result": "failed", "returned_to": 1, "session": "ses_i3", "attempt": 1})
	f.record("TL-3", d("12", "11:50"), map[string]any{"id": "step-3", "kind": "step", "role": "tester", "started_at": d("12", "11:35"), "ended_at": d("12", "11:50"), "result": "passed", "session": "ses_t3b", "attempt": 2})
	f.record("TL-3", d("12", "11:55"), map[string]any{"id": "step-4", "kind": "retro", "role": "implementer", "started_at": d("12", "11:50"), "ended_at": d("12", "11:55"), "result": "passed"})
	f.issue("TL-3", "issue.updated", d("12", "12:00"), filed, "done", proof, []string{}, "")
	f.issue("TL-3", "issue.updated", d("12", "13:00"), filed, "in_progress", proof, []string{}, "")
	// A prompt the worker refused, then one it took: the resumed visit starts at the second.
	f.worker(d("12", "13:05"), map[string]any{"kind": "prompt", "issue": "TL-3", "role": "implementer", "session": "ses_i3", "delivery": "d1", "send": "s1", "reason": "implementer start"})
	f.worker(d("12", "13:06"), map[string]any{"kind": "prompt_refused", "issue": "TL-3", "role": "implementer", "session": "ses_i3", "delivery": "d1", "send": "s1", "reason": "busy"})
	f.worker(d("12", "13:10"), map[string]any{"kind": "prompt", "issue": "TL-3", "role": "implementer", "session": "ses_i3", "delivery": "d2", "send": "s2", "reason": "implementer start"},
		map[string]any{"kind": "prompt_result", "issue": "TL-3", "role": "implementer", "session": "ses_i3", "delivery": "d2", "send": "s2", "outcome": "sent"})
	f.handoff("TL-3", d("12", "13:30"), "ses_i3", "implement")
	f.record("TL-3", d("12", "14:30"), map[string]any{"id": "step-5", "kind": "merge", "role": "merger", "started_at": d("12", "14:00"), "ended_at": d("12", "14:30"), "result": "passed"})
	f.issue("TL-3", "issue.updated", d("12", "15:00"), filed, "done", proof, []string{}, "")
	// A tester's claim after the issue is done, which overlaps none of the tester's visits: it gives
	// them no working time.
	f.state("TL-3", d("12", "16:00"), change("claim", nil, "working", "tester"))
	f.state("TL-3", d("12", "16:10"), change("claim", "working", nil, "tester"))

	// TL-4.
	filed = d("12", "09:00")
	f.issue("TL-4", "issue.created", filed, filed, "todo", []string{}, []string{}, "")
	f.issue("TL-4", "issue.closed", d("12", "10:00"), filed, "done", []string{}, []string{}, "")

	// TL-5.
	filed = d("12", "20:00")
	f.issue("TL-5", "issue.created", filed, filed, "todo", spec, []string{}, "ann@example.com")
	f.comment("TL-5", d("12", "20:10"), farm, "Stage started: implementer tl-5-implementer\nSession: ses_impl5\nModel: model-a")

	// TL-6.
	filed = d("12", "11:00")
	f.issue("TL-6", "issue.created", filed, filed, "todo", []string{"type:docs"}, []string{}, "ann@example.com")
	f.comment("TL-6", d("12", "11:10"), farm, "Stage started: writer tl-6-writer\nSession: ses_writer6\nModel: model-a")
	f.issue("TL-6", "issue.closed", d("12", "11:40"), filed, "done", []string{"type:docs"}, []string{}, "ann@example.com")
	return f
}

func timelineRows(t *testing.T, store *telemetrytest.Store, query string) string {
	t.Helper()
	return store.Query(t, telemetrytest.DispatchRows, query)
}

// changedView makes a timeline view again, as its newest migration writes it (timelineStatement),
// with each old text replaced by its new one, as the schema login; each replacement must change the
// text, so a control cannot pass because its rule moved. restore makes the view as that migration
// writes it.
func changedView(t *testing.T, store *telemetrytest.Store, view string, replacements ...string) (restore func()) {
	t.Helper()
	return changedViewOf(t, store, newestMigrationHolding(t, "CREATE OR REPLACE VIEW events."+view+"\n"), view, replacements...)
}

// changedViewOf is changedView for a view of the migration file names (under schema/).
func changedViewOf(t *testing.T, store *telemetrytest.Store, file, view string, replacements ...string) (restore func()) {
	t.Helper()
	original := migrationStatement(t, file, "CREATE OR REPLACE VIEW events."+view+"\n")
	changed := original
	for i := 0; i+1 < len(replacements); i += 2 {
		if !strings.Contains(changed, replacements[i]) {
			t.Fatalf("control: events.%s's statement holds no %q", view, replacements[i])
		}
		changed = strings.ReplaceAll(changed, replacements[i], replacements[i+1])
	}
	schema := store.Client(telemetrytest.Schema)
	if err := schema.Exec(t.Context(), changed); err != nil {
		t.Fatalf("control: make events.%s with %q: %v", view, replacements, err)
	}
	return func() {
		t.Helper()
		if err := schema.Exec(t.Context(), original); err != nil {
			t.Fatalf("restore events.%s: %v", view, err)
		}
	}
}

// pullRequestFill is the statement an agent runs once to fill events.pull_request_deliveries from
// the deliveries the store held before the timeline migration (REFERENCE.md, "Each issue's
// timeline").
const pullRequestFill = "INSERT INTO events.pull_request_facts (fact_key, repository, number, kind, action, received_at, payload) " +
	"SELECT fact_key, repository, number, kind, action, received_at, payload FROM events.github_deliveries WHERE number != 0"

// refilledPullRequestFacts gives events.pull_request_facts' column at the DEFAULT at, empties
// events.pull_request_deliveries and fills it again with the agent's statement (pullRequestFill),
// as the admin login. restore gives at its DEFAULT as the store held it and fills again.
func refilledPullRequestFacts(t *testing.T, store *telemetrytest.Store, at string) (restore func()) {
	t.Helper()
	original := store.Query(t, telemetrytest.Admin, "SELECT default_expression FROM system.columns WHERE database = 'events' AND table = 'pull_request_facts' AND name = 'at'")
	original = strings.NewReplacer(`\\`, `\`, `\'`, `'`).Replace(original)
	admin := store.Client(telemetrytest.Admin)
	refill := func(expression string) {
		t.Helper()
		for _, statement := range []string{
			"ALTER TABLE events.pull_request_facts MODIFY COLUMN at DateTime64(3, 'UTC') DEFAULT " + expression,
			"TRUNCATE TABLE events.pull_request_deliveries",
			pullRequestFill,
		} {
			if err := admin.Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	refill(at)
	return func() { refill(original) }
}

// fixtureStore is a migrated store holding the timeline fixture, its stored rows refreshed, on the
// servers the environment names (telemetrytest.EnvOptions).
func fixtureStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	return fixtureStoreWith(t, telemetrytest.EnvOptions())
}

// fixtureStoreWith is fixtureStore on options' servers.
func fixtureStoreWith(t *testing.T, options telemetrytest.Options) *telemetrytest.Store {
	t.Helper()
	store := migratedStoreWith(t, options)
	holdTimelineRefreshes(t, store)
	timelineIssues(t).send(store)
	refreshTimeline(t, store)
	return store
}

const (
	livesQuery = "SELECT issue_type, type_reason, formatDateTime(filed_at, '%m-%d %H:%i'), status, " +
		"arrayMap(x -> formatDateTime(x, '%H:%i'), status_at), status_to, arrayMap(x -> formatDateTime(x, '%H:%i'), blocked_at), blocked_by, " +
		"assignee_to, formatDateTime(done_at, '%m-%d %H:%i'), done_count FROM events.issue_lives WHERE project = 'TL' AND issue_key = '%s'"
	visitsQuery = "SELECT stage, visit, formatDateTime(started_at, '%H:%i'), start_record, formatDateTime(ended_at, '%H:%i'), end_record, minutes, " +
		"session, return_row, returned_to_stage, working_source, working_minutes, idle_minutes, starting_minutes, attempt " +
		"FROM events.stage_visits WHERE project = 'TL' AND issue_key = '%s' ORDER BY started_at, vid"
	intervalsQuery = "SELECT position, formatDateTime(from_at, '%H:%i'), formatDateTime(to_at, '%H:%i'), minutes, kind, segment, state, person, detail " +
		"FROM events.issue_intervals WHERE project = 'TL' AND issue_key = '%s' ORDER BY position"
)

// on fills an issue key into one of the queries above, which hold formatDateTime's % signs.
func on(query, issue string) string { return strings.Replace(query, "'%s'", "'"+issue+"'", 1) }

// timelineStatement is the statement that holds start in the newest migration that holds one: the
// timeline migration's, or a later migration's that makes the view again, as the store holds it.
func timelineStatement(t *testing.T, start string) string {
	t.Helper()
	return migrationStatement(t, newestMigrationHolding(t, start), start)
}

// newestMigrationHolding is the newest migration file (under schema/) that holds a statement
// holding start.
func newestMigrationHolding(t *testing.T, start string) string {
	t.Helper()
	files, err := telemetry.SchemaFiles.ReadDir("schema")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range slices.Backward(files) {
		text, err := telemetry.SchemaFiles.ReadFile("schema/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		statements, err := telemetry.Statements(string(text))
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(statements, func(s string) bool { return strings.Contains(s, start) }) {
			return file.Name()
		}
	}
	t.Fatalf("no migration holds a statement %q", start)
	return ""
}

// migrationStatement is the statement of the migration file (under schema/) that holds start.
func migrationStatement(t *testing.T, file, start string) string {
	t.Helper()
	text, err := telemetry.SchemaFiles.ReadFile("schema/" + file)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(statements, func(s string) bool { return strings.Contains(s, start) })
	if index < 0 {
		t.Fatalf("migration %s holds no statement %q", file, start)
	}
	return statements[index]
}

func changedFeed(t *testing.T, store *telemetrytest.Store, view string, replacements ...string) (restore func()) {
	t.Helper()
	original := timelineStatement(t, "CREATE MATERIALIZED VIEW IF NOT EXISTS events."+view+" ")
	modify := "ALTER TABLE events." + view + " MODIFY QUERY\n"
	var modified string
	if files, err := telemetry.SchemaFiles.ReadDir("schema"); err != nil {
		t.Fatal(err)
	} else if slices.ContainsFunc(files, func(file fs.DirEntry) bool {
		text, err := telemetry.SchemaFiles.ReadFile("schema/" + file.Name())
		return err == nil && strings.Contains(string(text), modify)
	}) {
		modified = timelineStatement(t, modify)
	}
	schema := store.Client(telemetrytest.Schema)
	exec := func(statement string) {
		t.Helper()
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec("DROP VIEW events." + view + " SYNC")
	if len(replacements) > 0 {
		changed := original
		for i := 0; i+1 < len(replacements); i += 2 {
			if !strings.Contains(changed, replacements[i]) {
				t.Fatalf("control: events.%s's statement holds no %q", view, replacements[i])
			}
			changed = strings.ReplaceAll(changed, replacements[i], replacements[i+1])
		}
		exec(changed)
	}
	return func() {
		t.Helper()
		exec("DROP VIEW IF EXISTS events." + view + " SYNC")
		exec(original)
		if modified != "" {
			exec(modified)
		}
	}
}
