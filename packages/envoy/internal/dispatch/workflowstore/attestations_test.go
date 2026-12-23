package workflowstore

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The attestations of an issue, which the Legion daemon records as each testing or review step
// attests the work of a task, and the acceptance an issue's assignee records beside the daemon's
// runs (PutOwnAcceptance), told apart by the actor that made each run (Step.MadeBy).

// alice is the assignee of LEG-1 in these tests, acting through her agent's session.
var alice = model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: "alice-agent"}, Proven: true}

// bob is another person.
var bob = model.Actor{Kind: "user", ID: "bob", Proven: true}

// commitOf is a commit id of 40 hexadecimal digits that repeats digit.
func commitOf(digit string) string { return strings.Repeat(digit, 40) }

// testerOfA is the attestation step 1 of task c gives on task a of LEG-1's generation 1: it read
// a's head aaaa… at cccc… and failed it, the run's entry and attempt 1.
func testerOfA(step string) AttestationWrite {
	return AttestationWrite{
		Issue: "LEG-1", Project: "LEG", Generation: 1, Task: "a", Attester: "c", Place: 1, Step: step,
		Entry: 1, Attempt: 1, SourceHead: commitOf("a"), ReadHead: commitOf("c"), Verdict: VerdictFail,
		Report: uuid.NewString(),
	}
}

func putAttestation(t *testing.T, pool *store.Pool, write AttestationWrite, at time.Time) Attestation {
	t.Helper()
	written, err := tryPutAttestation(pool, write, at)
	if err != nil {
		id := AttestationID(write.Issue, write.Generation, write.Task, write.Attester, write.Place, write.TaskBlockID, write.AttesterBlockID, write.PullRequest)
		t.Fatalf("write attestation %s: %v", id, err)
	}
	return written
}

func tryPutAttestation(pool *store.Pool, write AttestationWrite, at time.Time) (Attestation, error) {
	return committed(pool, func(ctx context.Context, tx pgx.Tx) (Attestation, error) {
		return PutAttestation(ctx, tx, write, daemon, at)
	})
}

func issueAttestations(t *testing.T, pool *store.Pool, issue string) []Attestation {
	t.Helper()
	read, err := IssueAttestations(context.Background(), pool, issue)
	if err != nil {
		t.Fatalf("read the attestations of %s: %v", issue, err)
	}
	return read
}

// attestationOf is write as the read answers it, written by the daemon at at.
func attestationOf(write AttestationWrite, at time.Time) Attestation {
	return Attestation{
		ID:    AttestationID(write.Issue, write.Generation, write.Task, write.Attester, write.Place, write.TaskBlockID, write.AttesterBlockID, write.PullRequest),
		Issue: write.Issue, TaskBlockID: write.TaskBlockID, AttesterBlockID: write.AttesterBlockID,
		Project: write.Project, Generation: write.Generation, Task: write.Task, Attester: write.Attester,
		Place: write.Place, PullRequest: write.PullRequest, Step: write.Step, Entry: write.Entry, Attempt: write.Attempt,
		SourceHead: write.SourceHead, ReadHead: write.ReadHead, Verdict: write.Verdict, Report: write.Report,
		Writer: daemon, WrittenAt: at,
	}
}

// An attestation is one node per key, part of its issue: the write answers it, the read lists it
// with its writer and its moment, and a second attestation of the same task by another step is a
// node of its own, listed in key order. The same write again appends nothing. A write of a lower
// attempt changes nothing, though its entry is higher. A write of the same attempt and entry
// replaces the fact, as the daemon's own row is replaced, and a write of a higher attempt replaces
// it whole, a report it names none of included, the writer's moment with it.
func TestAnAttestationIsReplacedOnlyByAWriteWhoseAttemptIsNotBelowIt(t *testing.T) {
	pool := storetest.Open(t).Pool
	first := testerOfA(uuid.NewString())

	written := putAttestation(t, pool, first, minute(0))
	if want := attestationOf(first, minute(0)); !reflect.DeepEqual(written, want) {
		t.Fatalf("the write answered %+v, want %+v", written, want)
	}
	reviewer := first
	reviewer.Attester, reviewer.Place, reviewer.Verdict, reviewer.Step = "b", 2, VerdictPass, uuid.NewString()
	putAttestation(t, pool, reviewer, minute(1))
	if read := issueAttestations(t, pool, "LEG-1"); !reflect.DeepEqual(read, []Attestation{attestationOf(reviewer, minute(1)), attestationOf(first, minute(0))}) {
		t.Fatalf("the read lists %+v, want the attestation of b's step 2, then c's step 1", read)
	}
	if read := issueAttestations(t, pool, "LEG-2"); len(read) != 0 {
		t.Fatalf("the read of LEG-2 lists %+v, want none", read)
	}

	before := wholeLog(t, pool)
	putAttestation(t, pool, first, minute(2))
	lower := first
	lower.Attempt, lower.Entry, lower.Verdict = 0, 9, VerdictPass
	putAttestation(t, pool, lower, minute(3))
	if after := wholeLog(t, pool); !reflect.DeepEqual(after, before) {
		t.Fatalf("the same write and a lower attempt appended %d tuples, want none", len(after)-len(before))
	}

	same := first
	same.Verdict = VerdictPass
	if replaced := putAttestation(t, pool, same, minute(4)); !reflect.DeepEqual(replaced, attestationOf(same, minute(4))) {
		t.Fatalf("a write of the same attempt and entry answered %+v, want its verdict %s", replaced, VerdictPass)
	}
	if tuples := len(wholeLog(t, pool)) - len(before); tuples != 1 {
		t.Fatalf("replacing the verdict alone appended %d tuples, want 1", tuples)
	}

	// The same attempt orders by entry: a lower entry changes nothing, a higher one replaces.
	held := wholeLog(t, pool)
	lowerEntry := same
	lowerEntry.Entry, lowerEntry.Verdict = 0, VerdictFail
	putAttestation(t, pool, lowerEntry, minute(5))
	if after := wholeLog(t, pool); !reflect.DeepEqual(after, held) {
		t.Fatalf("a write of the same attempt and a lower entry appended %d tuples, want none", len(after)-len(held))
	}
	higherEntry := same
	higherEntry.Entry, higherEntry.Verdict = 2, VerdictFail
	if replaced := putAttestation(t, pool, higherEntry, minute(6)); !reflect.DeepEqual(replaced, attestationOf(higherEntry, minute(6))) {
		t.Fatalf("a write of the same attempt and a higher entry answered %+v, want its fact, %+v", replaced, attestationOf(higherEntry, minute(6)))
	}

	later := first
	later.Attempt, later.Entry, later.SourceHead, later.ReadHead, later.Verdict, later.Report, later.Step =
		2, 1, commitOf("d"), commitOf("e"), VerdictRead, "", uuid.NewString()
	if replaced := putAttestation(t, pool, later, minute(5)); !reflect.DeepEqual(replaced, attestationOf(later, minute(5))) {
		t.Fatalf("a higher attempt answered %+v, want its whole fact, %+v", replaced, attestationOf(later, minute(5)))
	}
}

func TestAttestationKeysKeepLegacyAndDistinguishBlockIDPairs(t *testing.T) {
	legacy := AttestationID("LEG-1", 1, "a", "c", 1, "", "", nil)
	if legacy != "LEG-1/1/a/c/1" {
		t.Fatalf("legacy key = %q, want LEG-1/1/a/c/1", legacy)
	}
	seen := map[string]bool{legacy: true}
	for _, pair := range [][2]string{
		{"a/attester:b", "c"}, {"a", "b/attester:c"}, {"a%2Fattester:b", "c"},
		{"", "a"}, {"a", ""},
	} {
		id := AttestationID("LEG-1", 1, "a", "c", 1, pair[0], pair[1], nil)
		if seen[id] {
			t.Fatalf("block ID pair %q reused key %q", pair, id)
		}
		seen[id] = true
	}
	const scoped = "LEG-1/1/a/c/1/task:a%2Fb/attester:c-id"
	if got := AttestationID("LEG-1", 1, "a", "c", 1, "a/b", "c-id", nil); got != scoped {
		t.Fatalf("block-scoped key = %q, want %q", got, scoped)
	}
	pull := &StepPullRequest{Repo: "AcMe/WidGets", Number: 12}
	if got, want := AttestationID("LEG-1", 1, "a", "c", 1, "a/b", "c-id", pull), scoped+"/acme/widgets/12"; got != want {
		t.Fatalf("named block-scoped key = %q, want %q", got, want)
	}
}

func TestAttestationVisibilityUsesTheRegisteredPlanOfItsGeneration(t *testing.T) {
	pool := storetest.Open(t).Pool
	legacy := testerOfA(uuid.NewString())
	scoped := legacy
	scoped.TaskBlockID, scoped.AttesterBlockID = uuid.NewString(), uuid.NewString()
	scoped.Step, scoped.Attempt = uuid.NewString(), 0
	putAttestation(t, pool, legacy, minute(0))
	putAttestation(t, pool, scoped, minute(1))

	assertVisible := func(want ...Attestation) {
		t.Helper()
		if got := issueAttestations(t, pool, legacy.Issue); !reflect.DeepEqual(got, want) {
			t.Fatalf("visible attestations = %+v, want %+v", got, want)
		}
	}
	assertVisible(attestationOf(legacy, minute(0)))

	plan := PlanWrite{
		ID: uuid.NewString(), Issue: legacy.Issue, Generation: new(legacy.Generation), Source: new(PlanSourceOwner),
		Document: PlanDocument{ArtifactID: uuid.NewString(), Version: 1},
		Tasks:    []PlanTask{{ID: "a", Steps: []string{"implementer"}}, {ID: "c", Steps: []string{"tester"}}},
	}
	putPlan(t, pool, plan, minute(2))
	assertVisible(attestationOf(legacy, minute(0)))

	partial := plan
	partial.Document.Version++
	partial.Tasks = []PlanTask{plan.Tasks[0], plan.Tasks[1], {ID: "d", BlockID: uuid.NewString(), Steps: []string{"reviewer"}}}
	putPlan(t, pool, partial, minute(2))
	assertVisible()

	plan.Document.Version = partial.Document.Version + 1
	plan.Tasks[0].BlockID = scoped.TaskBlockID
	plan.Tasks[1].BlockID = scoped.AttesterBlockID
	plan.Tasks[1].Steps = []string{"implementer"}
	putPlan(t, pool, plan, minute(3))
	assertVisible(attestationOf(scoped, minute(1)))

	wrongTarget, wrongAttester := scoped, scoped
	wrongTarget.TaskBlockID, wrongAttester.AttesterBlockID = uuid.NewString(), uuid.NewString()
	putAttestation(t, pool, wrongTarget, minute(4))
	putAttestation(t, pool, wrongAttester, minute(5))
	otherGeneration := legacy
	otherGeneration.Generation++
	putAttestation(t, pool, otherGeneration, minute(6))
	putPlan(t, pool, defaultPlan(uuid.NewString(), legacy.Issue, otherGeneration.Generation), minute(7))
	assertVisible(attestationOf(scoped, minute(1)), attestationOf(otherGeneration, minute(6)))

	named := scoped
	named.PullRequest = &StepPullRequest{Repo: "acme/widgets", Number: 12}
	putAttestation(t, pool, named, minute(8))
	wrongTarget.PullRequest, wrongAttester.PullRequest = named.PullRequest, named.PullRequest
	wrongTarget.Verdict, wrongAttester.Verdict = VerdictPass, VerdictRead
	putAttestation(t, pool, wrongTarget, minute(9))
	putAttestation(t, pool, wrongAttester, minute(10))
	assertVisible(attestationOf(scoped, minute(1)), attestationOf(named, minute(8)), attestationOf(otherGeneration, minute(6)))
}

// A named pull request's attestation orders its writes as one without a pull request does:
// attempt first, then entry. The moment of a write decides nothing, so a later write with a lower
// pair changes nothing and an earlier one with a higher pair replaces the fact.
func TestANamedAttestationOrdersWritesByAttemptThenEntry(t *testing.T) {
	pool := storetest.Open(t).Pool
	named := testerOfA(uuid.NewString())
	named.PullRequest = &StepPullRequest{Repo: "AcMe/WidGets", Number: 12}
	normalized := &StepPullRequest{Repo: "acme/widgets", Number: 12}
	var kept AttestationWrite
	var want Attestation
	for _, tc := range []struct {
		name           string
		minute         int
		attempt, entry int64
		head           string
		wins           bool
	}{
		{"first write", 2, 4, 6, "1", true},
		{"later write with a lower attempt and entry", 3, 1, 1, "2", false},
		{"earlier write with a higher attempt and entry", 1, 9, 9, "3", true},
		{"higher attempt despite lower entry", 2, 10, 2, "4", true},
		{"same attempt, lower entry", 3, 10, 1, "5", false},
		{"same attempt, higher entry", 2, 10, 5, "6", true},
		{"same attempt and entry with a different fact", 2, 10, 5, "7", true},
	} {
		write := named
		write.Attempt, write.Entry, write.ReadHead = tc.attempt, tc.entry, commitOf(tc.head)
		at := minute(tc.minute)
		if tc.wins {
			kept = write
			kept.PullRequest = normalized
			want = attestationOf(kept, at)
		}
		if got := putAttestation(t, pool, write, at); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: answered %+v, want %+v for %+v", tc.name, got, want, *normalized)
		}
	}

	before := wholeLog(t, pool)
	if got := putAttestation(t, pool, kept, minute(4)); !reflect.DeepEqual(got, want) {
		t.Fatalf("retrying the winning fact answered %+v, want %+v", got, want)
	}
	if after := wholeLog(t, pool); !reflect.DeepEqual(after, before) {
		t.Fatalf("retrying the winning fact appended %d tuples, want none", len(after)-len(before))
	}
	if got := issueAttestations(t, pool, named.Issue); !reflect.DeepEqual(got, []Attestation{want}) {
		t.Fatalf("read lists %+v, want one record for %+v with head %s", got, *normalized, want.ReadHead)
	}
}

// earlierAttestationRead is the statement with which every Dispatch before the pull request's
// fields lists an issue's attestations, copied from main's readAttestations at a181b884
// (workflowstore/attestations.go:178-191). The release of the task block IDs adds filters to it,
// never a kind.
const earlierAttestationRead = `
	select n.id, n.attributes, written.who, written.at
	from workflow_tuples t
	join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
	cross join lateral (
		select v.who, v.at from workflow_tuples v
		where v.from_kind = n.kind and v.from_id = n.id and v.to_kind = 'value' and v.asserted
		order by v.seq desc
		limit 1
	) written
	where t.to_kind = 'issue' and t.to_id = $1 and t.kind = 'part_of'
		and t.from_kind = 'attestation' and t.asserted
		and ($2::text is null or n.id = $2)`

// A Dispatch rolled back below the pull request's fields reads with its own statement, which lists
// the attestation that names no pull request and neither of the two that name one: a linked pull
// request's verdict never reads there as a verdict without a pull request, which a reader would
// count for the task's own. This build's read, the control, lists all three.
func TestAnEarlierDispatchListsNoAttestationThatNamesAPullRequest(t *testing.T) {
	pool := storetest.Open(t).Pool
	legacy := testerOfA(uuid.NewString())
	gadgets, widgets := legacy, legacy
	gadgets.PullRequest, gadgets.ReadHead = &StepPullRequest{Repo: "acme/gadgets", Number: 42}, commitOf("d")
	widgets.PullRequest, widgets.ReadHead = &StepPullRequest{Repo: "acme/widgets", Number: 42}, commitOf("e")
	for i, write := range []AttestationWrite{legacy, gadgets, widgets} {
		putAttestation(t, pool, write, minute(i))
	}
	if read := issueAttestations(t, pool, "LEG-1"); len(read) != 3 {
		t.Fatalf("this build lists %d attestations (%+v), want the one without a pull request and both named ones", len(read), read)
	}
	rows, err := pool.Query(context.Background(), earlierAttestationRead, "LEG-1", nil)
	if err != nil {
		t.Fatalf("the earlier build's read: %v", err)
	}
	ids, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var id string
		var attributes, writer []byte
		var at time.Time
		err := row.Scan(&id, &attributes, &writer, &at)
		return id, err
	})
	if err != nil {
		t.Fatalf("the earlier build's read: %v", err)
	}
	if want := []string{attestationOf(legacy, minute(0)).ID}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("the earlier build lists %v, want only the attestation that names no pull request, %v", ids, want)
	}
}

// Each field of an attestation is held to its form, and a write outside it is refused naming the
// field and writes nothing; the same write in its form lands, which is the control.
func TestAnAttestationWriteRefusesAValueOutsideItsForm(t *testing.T) {
	pool := storetest.Open(t).Pool
	for _, tc := range []struct {
		field string
		bad   func(*AttestationWrite)
	}{
		{"issue", func(w *AttestationWrite) { w.Issue = " " }},
		{"generation", func(w *AttestationWrite) { w.Generation = 0 }},
		{"task", func(w *AttestationWrite) { w.Task = "A/b" }},
		{"attester", func(w *AttestationWrite) { w.Attester = "" }},
		{"place", func(w *AttestationWrite) { w.Place = 0 }},
		{"step", func(w *AttestationWrite) { w.Step = "run-1" }},
		{"entry", func(w *AttestationWrite) { w.Entry = -1 }},
		{"attempt", func(w *AttestationWrite) { w.Attempt = -1 }},
		{"source_head", func(w *AttestationWrite) { w.SourceHead = "a1" }},
		{"read_head", func(w *AttestationWrite) { w.ReadHead = strings.ToUpper(commitOf("c")) }},
		{"verdict", func(w *AttestationWrite) { w.Verdict = "approved" }},
		{"report", func(w *AttestationWrite) { w.Report = "rec-c" }},
		{"pull_request", func(w *AttestationWrite) { w.PullRequest = &StepPullRequest{Repo: "acme/widgets", Number: -1} }},
		{"repo", func(w *AttestationWrite) { w.PullRequest = &StepPullRequest{Repo: "acme", Number: 12} }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			write := testerOfA(uuid.NewString())
			tc.bad(&write)
			before := wholeLog(t, pool)
			_, err := tryPutAttestation(pool, write, minute(0))
			if !errors.Is(err, ErrAttestationInput) || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("the write answered %v, want ErrAttestationInput naming %s", err, tc.field)
			}
			if after := wholeLog(t, pool); len(after) != len(before) {
				t.Fatalf("the refused write appended %d tuples, want none", len(after)-len(before))
			}
		})
	}
	putAttestation(t, pool, testerOfA(uuid.NewString()), minute(0))
}

// An attestation's heads are commits as every commit Dispatch takes is (commitid.Valid): a task in
// a SHA-256 repository has heads of 64 lowercase hex digits, so an attestation at two such heads
// lands and reads back as written. Only the two lengths of a whole commit id are a head: one of 63
// or 65 digits is refused naming the field, and writes nothing.
func TestAnAttestationAtTheHeadsOfASHA256RepositoryLands(t *testing.T) {
	pool := storetest.Open(t).Pool
	write := testerOfA(uuid.NewString())
	write.SourceHead, write.ReadHead = strings.Repeat("a", 64), strings.Repeat("c", 64)
	if got, want := putAttestation(t, pool, write, minute(0)), attestationOf(write, minute(0)); !reflect.DeepEqual(got, want) {
		t.Fatalf("the write answered %+v, want %+v", got, want)
	}
	if got, want := issueAttestations(t, pool, "LEG-1"), []Attestation{attestationOf(write, minute(0))}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the read answered %+v, want %+v", got, want)
	}
	for _, tc := range []struct{ field, head string }{
		{"source_head", strings.Repeat("a", 63)}, {"read_head", strings.Repeat("c", 65)},
	} {
		bad := testerOfA(uuid.NewString())
		bad.Attester = "d"
		if tc.field == "source_head" {
			bad.SourceHead = tc.head
		} else {
			bad.ReadHead = tc.head
		}
		before := wholeLog(t, pool)
		if _, err := tryPutAttestation(pool, bad, minute(1)); !errors.Is(err, ErrAttestationInput) || !strings.Contains(err.Error(), tc.field) {
			t.Fatalf("a %s of %d digits answered %v, want ErrAttestationInput naming %s", tc.field, len(tc.head), err, tc.field)
		}
		if after := wholeLog(t, pool); len(after) != len(before) {
			t.Fatalf("the refused write appended %d tuples, want none", len(after)-len(before))
		}
	}
}

// acceptanceOf is the identity of an acceptance run of task default of LEG-1, at place 4, with the
// pull request acme/widgets#12 it accepts.
func acceptanceOf(id string) StepWrite {
	return StepWrite{
		ID: id, Issue: "LEG-1", Task: new("default"), Place: new(4), Kind: new(StepKindStep),
		Role: new(RoleAcceptance), Generation: new(int64(1)),
		PullRequest: &StepPullRequest{Repo: "acme/widgets", Number: 12},
	}
}

func tryPutOwn(pool *store.Pool, write StepWrite, actor model.Actor, at time.Time) (Step, error) {
	return committed(pool, func(ctx context.Context, tx pgx.Tx) (Step, error) {
		step, _, err := PutOwnAcceptance(ctx, tx, write, actor, at)
		return step, err
	})
}

// A run answers the actor that made it: the daemon for a run it wrote, and the assignee, with the
// session she acted through, for the acceptance she recorded. A later write by another actor does
// not change the maker.
func TestAStepNamesTheActorThatMadeIt(t *testing.T) {
	pool := storetest.Open(t).Pool
	daemons, hers := uuid.NewString(), uuid.NewString()
	put(t, pool, startOf(implementer(daemons), minute(0)), minute(0))
	if _, err := tryPutOwn(pool, acceptanceOf(hers), alice, minute(1)); err != nil {
		t.Fatalf("alice's acceptance: %v", err)
	}
	put(t, pool, endOf(implementer(daemons), ResultPassed, minute(2)), minute(2))
	for id, want := range map[string]model.Actor{daemons: daemon, hers: alice} {
		if got := stepOf(t, pool, "LEG-1", id).MadeBy; !reflect.DeepEqual(got, want) {
			t.Errorf("run %s answers its maker %+v, want %+v", id, got, want)
		}
	}
}

// The assignee's acceptance is a run she makes and alone writes: her first write makes it, her
// later write adds its end commit, and the read lists both with the pull request it names. Another
// person's write of it, and her write of a run the daemon made (an acceptance among them), of
// another role or of another kind, are each refused as another writer's record and append nothing.
func TestAnOwnAcceptanceWritesOnlyARunOfAcceptanceItsWriterMade(t *testing.T) {
	pool := storetest.Open(t).Pool
	hers, daemons, implemented := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := tryPutOwn(pool, acceptanceOf(hers), alice, minute(0)); err != nil {
		t.Fatalf("alice makes her acceptance: %v", err)
	}
	ended := acceptanceOf(hers)
	ended.Result, ended.EndedAt, ended.EndCommit = new(ResultPassed), new(minute(1)), new(commitOf("e"))
	if _, err := tryPutOwn(pool, ended, model.Actor{Kind: "user", ID: "alice", Proven: true}, minute(1)); err != nil {
		t.Fatalf("alice, through another session, ends her acceptance: %v", err)
	}
	read := stepOf(t, pool, "LEG-1", hers)
	if read.Role != RoleAcceptance || read.EndCommit != commitOf("e") || read.Result != ResultPassed ||
		read.PullRequest == nil || *read.PullRequest != (StepPullRequest{Repo: "acme/widgets", Number: 12}) {
		t.Fatalf("the read lists %+v, want her acceptance of acme/widgets#12 ended passed at eeee…", read.Step)
	}
	put(t, pool, acceptanceOf(daemons), minute(2))
	put(t, pool, startOf(implementer(implemented), minute(2)), minute(2))

	for _, tc := range []struct {
		name  string
		write StepWrite
		actor model.Actor
		want  error
	}{
		{"another person's write of her run", ended, bob, ErrStepOtherWriter},
		{"her write of the daemon's acceptance", func() StepWrite { w := acceptanceOf(daemons); w.EndCommit = new(commitOf("f")); return w }(), alice, ErrStepOtherWriter},
		{"her write of the daemon's implementer run", acceptanceOf(implemented), alice, ErrStepOtherWriter},
		{"her write of a run of another role", func() StepWrite { w := acceptanceOf(uuid.NewString()); w.Role = new("reviewer"); return w }(), alice, ErrStepOtherWriter},
		{"her write of a retro", func() StepWrite {
			w := acceptanceOf(uuid.NewString())
			w.Kind, w.Place = new(StepKindRetro), new(0)
			return w
		}(), alice, ErrStepOtherWriter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := wholeLog(t, pool)
			if _, err := tryPutOwn(pool, tc.write, tc.actor, minute(4)); !errors.Is(err, tc.want) {
				t.Fatalf("the write answered %v, want %v", err, tc.want)
			}
			if after := wholeLog(t, pool); len(after) != len(before) {
				t.Fatalf("the refused write appended %d tuples, want none", len(after)-len(before))
			}
		})
	}
}

// The plan's acceptance step is the daemon's run alone (AcceptanceSteps, the merge bot's read):
// alice's acceptance at that very place, passed with an end commit, is no run of the step, which
// answers its planned identity with no result. The daemon's run there, the control, is answered.
func TestAnAssigneesAcceptanceIsNoRunOfThePlansAcceptanceStep(t *testing.T) {
	pool := storetest.Open(t).Pool
	putPlan(t, pool, PlanWrite{ID: uuid.NewString(), Issue: "LEG-1", Generation: new(int64(1)), Source: new(PlanSourceDefault),
		Tasks: []PlanTask{{ID: "default", Steps: []string{"implementer", "reviewer", "acceptance:owner"}}}}, minute(0))
	passedAt := func(id string) StepWrite {
		w := acceptanceOf(id)
		w.Place, w.Result, w.EndedAt, w.EndCommit = new(3), new(ResultPassed), new(minute(1)), new(commitOf("e"))
		return w
	}
	if _, err := tryPutOwn(pool, passedAt(uuid.NewString()), alice, minute(1)); err != nil {
		t.Fatalf("alice's acceptance at the plan's acceptance step: %v", err)
	}
	read, err := AcceptanceSteps(context.Background(), pool, "LEG-1")
	planned := Step{Task: "default", Place: 3, Generation: 1, Kind: StepKindStep, Role: RoleAcceptance}
	if err != nil || len(read) != 1 || !reflect.DeepEqual(read[0].Step, planned) {
		t.Fatalf("the plan's acceptance after alice's = %+v, %v; want its planned identity alone, %+v", read, err, planned)
	}

	daemons := uuid.NewString()
	put(t, pool, passedAt(daemons), minute(2))
	read, err = AcceptanceSteps(context.Background(), pool, "LEG-1")
	if err != nil || len(read) != 1 || read[0].ID != daemons || read[0].Result != ResultPassed {
		t.Fatalf("the plan's acceptance after the daemon's run = %+v, %v; want the daemon's run %s, passed", read, err, daemons)
	}
}

func TestAcceptanceStepsSelectsTheNewerUnprovenDaemonRun(t *testing.T) {
	pool := storetest.Open(t).Pool
	putPlan(t, pool, PlanWrite{ID: uuid.NewString(), Issue: "LEG-1", Generation: new(int64(1)), Source: new(PlanSourceDefault),
		Tasks: []PlanTask{{ID: "default", Steps: []string{"implementer", "reviewer", "acceptance:owner"}}}}, minute(0))

	older := acceptedAt(uuid.NewString(), commitOf("e"))
	older.Place, older.StartedAt = new(3), new(minute(0))
	proven := daemon
	proven.Proven = true
	if _, err := committed(pool, func(ctx context.Context, tx pgx.Tx) (Step, error) {
		step, _, err := PutStep(ctx, tx, older, proven, minute(1))
		return step, err
	}); err != nil {
		t.Fatalf("record the older proven run: %v", err)
	}
	selected, err := AcceptanceSteps(t.Context(), pool, "LEG-1")
	if err != nil || len(selected) != 1 || selected[0].ID != older.ID ||
		!selected[0].MadeBy.Proven || selected[0].Result != ResultPassed {
		t.Fatalf("acceptance before the new run = %+v, %v; want proven passed run %s", selected, err, older.ID)
	}

	newer := startOf(acceptanceOf(uuid.NewString()), minute(2))
	newer.Place = new(3)
	put(t, pool, newer, minute(2))
	selected, err = AcceptanceSteps(t.Context(), pool, "LEG-1")
	if err != nil || len(selected) != 1 || selected[0].ID != newer.ID ||
		selected[0].MadeBy.Proven || selected[0].Result != "" {
		t.Fatalf("acceptance after the new run = %+v, %v; want newer unproven run %s, not older pass %s", selected, err, newer.ID, older.ID)
	}
}

// acceptedAt is alice's acceptance of acme/widgets#12 at head, passed, under id: the write a client
// that names the head in the write that makes the run sends (DISP's acceptance clients).
func acceptedAt(id, head string) StepWrite {
	w := acceptanceOf(id)
	w.Result, w.EndedAt, w.EndCommit = new(ResultPassed), new(minute(1)), new(head)
	return w
}

// A person's acceptance may take its acceptance id (AcceptanceStepID of the record's issue, pull
// request and head) instead of a random one: the write makes the run, the same write again, a
// retry or a second click, is the same record and appends nothing, and alice through another
// session writes it again with no effect either. The control is the random id, which makes a second
// record of the same acceptance.
func TestAPersonsAcceptanceUnderItsAcceptanceIDIsOneRecordAcrossRetries(t *testing.T) {
	pool := storetest.Open(t).Pool
	id := AcceptanceStepID("LEG-1", "acme/widgets", 12, commitOf("e"))
	if parsed := uuid.MustParse(id); parsed.Version() != 5 {
		t.Fatalf("the acceptance id %s is a version %d uuid, want 5", id, parsed.Version())
	}
	if _, err := tryPutOwn(pool, acceptedAt(id, commitOf("e")), alice, minute(1)); err != nil {
		t.Fatalf("alice's acceptance under its acceptance id: %v", err)
	}
	before := wholeLog(t, pool)
	if _, err := tryPutOwn(pool, acceptedAt(id, commitOf("e")), alice, minute(2)); err != nil {
		t.Fatalf("the retry of alice's acceptance: %v", err)
	}
	if _, err := tryPutOwn(pool, acceptedAt(id, commitOf("e")), model.Actor{Kind: "user", ID: "alice", Proven: true}, minute(3)); err != nil {
		t.Fatalf("alice's second click, through another session: %v", err)
	}
	if after := wholeLog(t, pool); len(after) != len(before) {
		t.Fatalf("the retry and the second click appended %d tuples, want none", len(after)-len(before))
	}
	if _, err := tryPutOwn(pool, acceptedAt(uuid.NewString(), commitOf("e")), alice, minute(4)); err != nil {
		t.Fatalf("the control, alice's acceptance under a random id: %v", err)
	}
	runs, err := IssueSteps(context.Background(), pool, "LEG-1")
	if err != nil {
		t.Fatalf("read the runs of LEG-1: %v", err)
	}
	under := 0
	for _, run := range runs {
		if run.ID == id {
			under++
			if run.EndCommit != commitOf("e") || !reflect.DeepEqual(run.MadeBy, alice) {
				t.Fatalf("the run under the acceptance id = %+v, want alice's acceptance at eeee…", run.Step)
			}
		}
	}
	if under != 1 || len(runs) != 2 {
		t.Fatalf("LEG-1 holds %d runs, %d under the acceptance id; want 2, one under it and the control's", len(runs), under)
	}
}

// Any other version 5 id is refused ErrStepInput and makes no node: the acceptance id of another
// head than the one the write names, the acceptance id of the head named by a write that names no
// head, so the record's own head is unknown, and the Legion daemon's derived run id, a version 5
// uuid of public values, so the daemon's later write at it makes the node, which names the daemon
// as its maker. A version 3 uuid is refused too.
func TestAPersonsAcceptanceRefusesAVersion5IDThatIsNotItsOwn(t *testing.T) {
	pool := storetest.Open(t).Pool
	derived := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte("LEG-1/1/default/step/2/1")).String()
	for _, tc := range []struct {
		name, said string
		write      StepWrite
	}{
		{"the acceptance id of another head", "is not the acceptance id", acceptedAt(AcceptanceStepID("LEG-1", "acme/widgets", 12, commitOf("f")), commitOf("e"))},
		{"a write that names no head", "end_commit", acceptanceOf(AcceptanceStepID("LEG-1", "acme/widgets", 12, commitOf("e")))},
		{"the daemon's derived run id", "is not the acceptance id", acceptedAt(derived, commitOf("e"))},
		{"a version 3 uuid", "version 3", acceptedAt(uuid.NewMD5(uuid.NameSpaceOID, []byte("LEG-1")).String(), commitOf("e"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := wholeLog(t, pool)
			if _, err := tryPutOwn(pool, tc.write, alice, minute(0)); !errors.Is(err, ErrStepInput) || !strings.Contains(err.Error(), tc.said) {
				t.Fatalf("the write answered %v, want ErrStepInput saying %q", err, tc.said)
			}
			if after := wholeLog(t, pool); len(after) != len(before) {
				t.Fatalf("the refused write appended %d tuples, want none", len(after)-len(before))
			}
		})
	}
	put(t, pool, startOf(implementer(derived), minute(1)), minute(1))
	if step := stepOf(t, pool, "LEG-1", derived); !reflect.DeepEqual(step.MadeBy, daemon) {
		t.Fatalf("the daemon's run at its derived id was made by %+v, want the daemon", step.MadeBy)
	}
}

// A person's acceptance states only the fields an acceptance has: its identity, its moments, its
// result, its pull request and its commits. Each other field, every one the daemon's run of an
// agent has (its session, agent, model, set model, profile, answers, returned_to, fix_check,
// experiment, type and report), is refused as another writer's field, naming it, and writes
// nothing; the control, the acceptance without it, lands.
func TestAPersonsAcceptanceStatesNoFieldOnlyTheDaemonStates(t *testing.T) {
	pool := storetest.Open(t).Pool
	for _, tc := range []struct {
		field string
		set   func(*StepWrite)
	}{
		{"session", func(w *StepWrite) { w.Session = new("alice-agent") }},
		{"agent", func(w *StepWrite) { w.Agent = new("legion-leg-leg-1-acceptance") }},
		{"model", func(w *StepWrite) { w.Model = new("anthropic/claude-opus-5") }},
		{"set_model", func(w *StepWrite) { w.SetModel = new("anthropic/claude-opus-5") }},
		{"profile", func(w *StepWrite) { w.Profile = new("legacy") }},
		{"answers", func(w *StepWrite) { w.Answers = &[]StepAnswer{} }},
		{"returned_to", func(w *StepWrite) { w.Result, w.EndedAt, w.ReturnedTo = new(ResultFailed), new(minute(0)), new(1) }},
		{"fix_check", func(w *StepWrite) { w.FixCheck = new("b-ci-lint") }},
		{"experiment", func(w *StepWrite) { w.Experiment = &StepExperiment{Experiment: "pace", Variant: "fast"} }},
		{"type", func(w *StepWrite) { w.Type = new("review") }},
		{"report", func(w *StepWrite) { w.Report = new(uuid.NewString()) }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			write := acceptanceOf(uuid.NewString())
			tc.set(&write)
			before := wholeLog(t, pool)
			if _, err := tryPutOwn(pool, write, alice, minute(0)); !errors.Is(err, ErrStepOtherWriter) || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("the write answered %v, want ErrStepOtherWriter naming %s", err, tc.field)
			}
			if after := wholeLog(t, pool); len(after) != len(before) {
				t.Fatalf("the refused write appended %d tuples, want none", len(after)-len(before))
			}
		})
	}
	if _, err := tryPutOwn(pool, acceptanceOf(uuid.NewString()), alice, minute(1)); err != nil {
		t.Fatalf("the control, the acceptance without a daemon's field: %v", err)
	}
}

// attestedPlan is a plan of LEG-1 at version: task a, implemented and attested by its own step 2
// and by c's step 1, and task c, which needs a and whose attestation is none required.
func attestedPlan(id string, version int) PlanWrite {
	return PlanWrite{
		ID: id, Issue: "LEG-1", Generation: new(int64(1)), Source: new(PlanSourceOwner),
		Document: PlanDocument{ArtifactID: "4f1c3a52-6d8e-4b07-9a31-2c5e8f0d7b64", Version: version},
		Tasks: []PlanTask{
			{ID: "a", Steps: []string{"implementer", "reviewer"}, Attesters: &[]PlanAttester{{Task: "a", Place: 2}, {Task: "c", Place: 1}}},
			{ID: "c", Steps: []string{"tester"}, Needs: &[]string{"a"}, Attesters: &[]PlanAttester{}},
		},
	}
}

// withoutAttesters is write with every task's attesters left out, as a daemon of the release before
// writes it.
func withoutAttesters(write PlanWrite) PlanWrite {
	tasks := make([]PlanTask, len(write.Tasks))
	for index, task := range write.Tasks {
		task.Attesters = nil
		tasks[index] = task
	}
	write.Tasks = tasks
	return write
}

// A plan holds each task's attesters as written, [] included, and reads a task written without
// them as not recorded. A write at the version the plan holds fills attesters a plan holds none of;
// once filled, another write at that version changes nothing, and a later version replaces them.
func TestAPlanHoldsEachTasksAttesters(t *testing.T) {
	pool := storetest.Open(t).Pool
	id := uuid.NewString()

	written := putPlan(t, pool, withoutAttesters(attestedPlan(id, 1)), minute(0))
	for _, task := range written.Tasks {
		if task.Attesters != nil {
			t.Fatalf("task %s of a plan written without attesters answers %+v, want not recorded", task.ID, *task.Attesters)
		}
	}
	filled := putPlan(t, pool, attestedPlan(id, 1), minute(1))
	if !reflect.DeepEqual(filled.Tasks, attestedPlan(id, 1).Tasks) {
		t.Fatalf("the write at the same version answered tasks %+v, want the attesters filled in", filled.Tasks)
	}

	other := attestedPlan(id, 1)
	other.Tasks[1].Attesters = &[]PlanAttester{{Task: "a", Place: 1}}
	before := wholeLog(t, pool)
	putPlan(t, pool, other, minute(2))
	putPlan(t, pool, withoutAttesters(attestedPlan(id, 1)), minute(3))
	if after := wholeLog(t, pool); len(after) != len(before) {
		t.Fatalf("writes at the version of a plan that holds its attesters appended %d tuples, want none", len(after)-len(before))
	}
	if held := heldPlan(t, pool, id); !reflect.DeepEqual(held.Tasks, attestedPlan(id, 1).Tasks) {
		t.Fatalf("the plan holds tasks %+v, want the attesters first filled in", held.Tasks)
	}

	later := attestedPlan(id, 2)
	later.Tasks[1].Attesters = &[]PlanAttester{{Task: "a", Place: 1}}
	if replaced := putPlan(t, pool, later, minute(4)); !reflect.DeepEqual(replaced.Tasks, later.Tasks) {
		t.Fatalf("version 2 answered tasks %+v, want its own attesters", replaced.Tasks)
	}
}

// A task's attesters each name a task of the plan, a place from 1, and each pair once; a write
// outside that is refused naming the attesters and writes nothing.
func TestAPlanWriteRefusesAttestersOutsideTheirForm(t *testing.T) {
	pool := storetest.Open(t).Pool
	for _, tc := range []struct {
		name      string
		attesters []PlanAttester
	}{
		{"a task the plan does not hold", []PlanAttester{{Task: "z", Place: 1}}},
		{"place 0", []PlanAttester{{Task: "c", Place: 0}}},
		{"a pair twice", []PlanAttester{{Task: "c", Place: 1}, {Task: "c", Place: 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write := attestedPlan(uuid.NewString(), 1)
			write.Tasks[0].Attesters = &tc.attesters
			before := wholeLog(t, pool)
			if _, err := tryPutPlan(pool, write, minute(0)); !errors.Is(err, ErrPlanInput) || !strings.Contains(err.Error(), "attesters") {
				t.Fatalf("the write answered %v, want ErrPlanInput naming the attesters", err)
			}
			if after := wholeLog(t, pool); len(after) != len(before) {
				t.Fatalf("the refused write appended %d tuples, want none", len(after)-len(before))
			}
		})
	}
}
