package verification

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// headC is a commit that the fixtures take as an earlier head of the pull request.
const headC = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

func rangeTo(from, to string) conflicts.ForwardMergePair {
	return conflicts.ForwardMergePair{From: from, To: to}
}

// carriedReader is legionReader moved to headB by a merge of main: k1 passes at headB through a
// result recorded there, and every attestation and the acceptance are at headA. answer is the
// worker's answer for the range from headA to headB.
func carriedReader(answer CarryAnswer) *fakeReader {
	r := legionReader()
	r.checks = []Check{agentPass("k1", headB)}
	r.answers = map[conflicts.ForwardMergePair]CarryAnswer{rangeTo(headA, headB): answer}
	return r
}

func countedOf(d Decision, kind string) []Record {
	var out []Record
	for _, record := range d.Counted {
		if record.Kind == kind {
			out = append(out, record)
		}
	}
	return out
}

// TestDecideDoesNotCarryAnAttestationAcrossAnOrdinaryCommit moves the pull request from headA to
// headB by an ordinary commit: the worker reads neither ForwardMergeOnly nor BaseMergesOnly for the
// range, so no attestation and no acceptance at headA counts at headB, each item names the range and
// the base branch, and nothing at headA is counted. Carrying every range whatever the worker answers
// fails it.
func TestDecideDoesNotCarryAnAttestationAcrossAnOrdinaryCommit(t *testing.T) {
	t.Parallel()
	d := decide(t, carriedReader(CarryAnswer{}), headB)
	wantMissing(t, d,
		"attestation: task base: step 2 of task base: the attestation at aaaaaaaaaa does not reach bbbbbbbbbb by merges of main alone",
		"attestation: task impl: step 2 of task impl: the attestation at aaaaaaaaaa does not reach bbbbbbbbbb by merges of main alone",
		"acceptance: the acceptance of #7 at aaaaaaaaaa does not reach bbbbbbbbbb by merges of main alone")
	if carried := append(countedOf(d, KindAttestation), countedOf(d, KindAcceptance)...); len(carried) != 0 {
		t.Fatalf("Decide counted %+v across an ordinary commit, want nothing at %s", carried, headA)
	}
}

// TestDecideCarriesAnAttestationAcrossAMergeOfMain moves the pull request from headA to headB by a
// clean merge of main, which the worker answers ForwardMergeOnly: each attestation and the
// acceptance at headA count at headB, at headA, carried from headA with the worker's answer, and the
// decision passes with k1's result at headB.
func TestDecideCarriesAnAttestationAcrossAMergeOfMain(t *testing.T) {
	t.Parallel()
	d := decide(t, carriedReader(CarryAnswer{ForwardMergeOnly: true, BaseMergesOnly: true}), headB)
	wantMissing(t, d)
	for _, record := range append(countedOf(d, KindAttestation), countedOf(d, KindAcceptance)...) {
		if record.Commit != headA || !reflect.DeepEqual(record.Carried, &Carry{From: headA, Answer: CarryForwardMergeOnly}) {
			t.Fatalf("Decide counted %+v; want it at %s, carried from %s by %s", record, headA, headA, CarryForwardMergeOnly)
		}
	}
	if got := len(countedOf(d, KindAttestation)); got != 2 {
		t.Fatalf("Decide counted %d attestations, want both carried", got)
	}
}

// TestDecideCarriesANamedAttestationFromItsReadHead carries a named record whose ReadHead is headC,
// an earlier head of the pull request, and whose SourceHead is a commit of another repository:
// Decide asks the worker about the range from headC to headB, never about the SourceHead, and
// counts the record carried from headC. Carrying by SourceHead asks about the other repository's
// commit and fails both assertions.
func TestDecideCarriesANamedAttestationFromItsReadHead(t *testing.T) {
	t.Parallel()
	r := carriedReader(CarryAnswer{ForwardMergeOnly: true})
	r.attestations[0].ReadHead, r.attestations[0].SourceHead = headC, other
	r.answers[rangeTo(headC, headB)] = CarryAnswer{BaseMergesOnly: true}
	d := decide(t, r, headB)
	wantMissing(t, d)
	for _, call := range r.asked {
		if slices.ContainsFunc(call, func(pair conflicts.ForwardMergePair) bool { return pair.From == other }) {
			t.Fatalf("Decide asked %v, a range from the record's SourceHead %s", call, other)
		}
	}
	want := Record{Kind: KindAttestation, ID: "impl/impl.2", Commit: headC, Source: "session session-impl.2 (step step-impl.2, plan generation 1)",
		Detail: "task impl, step 2 of task impl, pass", Carried: &Carry{From: headC, Answer: CarryBaseMergesOnly}}
	if !slices.ContainsFunc(d.Counted, func(record Record) bool { return reflect.DeepEqual(record, want) }) {
		t.Fatalf("Decide counted %+v; want %+v", d.Counted, want)
	}
}

// TestDecideCarriesAnAcceptanceAcrossAMergeOfMain decides a pull request off Legion whose assignee
// accepted headA, at headB: it counts the acceptance where the worker reads the range as merges of
// main alone, as forward-merge-only or, for a merge that resolved a conflict, base-merges-only, and
// misses it after a commit of another kind.
func TestDecideCarriesAnAcceptanceAcrossAMergeOfMain(t *testing.T) {
	t.Parallel()
	owner := model.Actor{Kind: "user", ID: "owner@example.com"}
	for name, c := range map[string]struct {
		answer  CarryAnswer
		carried *Carry
	}{
		"a clean merge of main":                    {CarryAnswer{ForwardMergeOnly: true, BaseMergesOnly: true}, &Carry{From: headA, Answer: CarryForwardMergeOnly}},
		"a merge of main that resolved a conflict": {CarryAnswer{BaseMergesOnly: true}, &Carry{From: headA, Answer: CarryBaseMergesOnly}},
		"an ordinary commit":                       {CarryAnswer{}, nil},
	} {
		r := &fakeReader{checks: []Check{agentPass("k1", headB)}, steps: []workflowstore.StepRead{accepted(headA, owner)},
			answers: map[conflicts.ForwardMergePair]CarryAnswer{rangeTo(headA, headB): c.answer}}
		d := decideOn(t, r, headB, "feature/widgets")
		accepted := countedOf(d, KindAcceptance)
		if c.carried == nil {
			if d.Pass || len(accepted) != 0 {
				t.Errorf("%s: Decide %+v; want the acceptance of %s missing at %s", name, d, headA, headB)
			}
			continue
		}
		if !d.Pass || len(accepted) != 1 || accepted[0].Commit != headA || !reflect.DeepEqual(accepted[0].Carried, c.carried) {
			t.Errorf("%s: Decide %+v; want the acceptance counted at %s, carried %+v", name, d, headA, c.carried)
		}
	}
}

// ownPullReader is legionReader at headB, a merge of main into headC that the worker answers
// ForwardMergeOnly: k1, impl's attestation and the acceptance name #7 at headB, and base's
// attestation names #8 at headC. impl, whose runs name #7, needs base.
func ownPullReader() *fakeReader {
	r := carriedReader(CarryAnswer{})
	r.answers = map[conflicts.ForwardMergePair]CarryAnswer{rangeTo(headC, headB): {ForwardMergeOnly: true}}
	r.attestations = []workflowstore.Attestation{pass("impl", 2, headB), pass("base", 2, headC)}
	r.attestations[1].PullRequest = pullNumber(number + 1)
	r.steps[3] = accepted(headB, daemon)
	return r
}

func pullNumber(n int) *workflowstore.StepPullRequest {
	return &workflowstore.StepPullRequest{Repo: repo, Number: n}
}

// TestDecideCountsANeededTasksAttestationOnItsOwnPullRequest: under a plan of steps, a task that the
// pull request's own tasks need but that is none of them runs on its own pull request, and its
// attestation there counts for the pull request whose task needs it (spec R25 (2)), carried across a
// merge of main as any attestation is. It counts only where a daemon run of that task names that
// pull request: where a run of a third task names it, or where the task is one of the pull
// request's own tasks, the attestation decides nothing for #7 (spec R25). Nor does one whose own
// attesting run names a pull request that is neither #7 nor the needed task's own, whichever pull
// request the attestation names. Refusing every other pull request fails the first row; counting
// any pull request fails the second; counting it for an own task fails the third; not reading the
// attesting run fails the last two.
func TestDecideCountsANeededTasksAttestationOnItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		edit    func(r *fakeReader)
		missing []string
	}{
		"the needed task's own pull request": {edit: func(r *fakeReader) {
			r.steps[2].PullRequest = pullNumber(number + 1)
			r.steps = append(r.steps, run("base", 1, "implementer"))
			r.steps[len(r.steps)-1].PullRequest = pullNumber(number + 1)
		}},
		"a third task's pull request": {edit: func(r *fakeReader) {
			r.steps[2].PullRequest = nil
			r.steps = append(r.steps, run("third", 1, "implementer"))
			r.steps[len(r.steps)-1].PullRequest = pullNumber(number + 1)
		}, missing: []string{"attestation: task base: step 2 of task base has no attestation record at bbbbbbbbbb"}},
		"an own task on another pull request": {edit: func(r *fakeReader) {
			r.attestations[0], r.attestations[1] = pass("impl", 2, headC), pass("base", 2, headB)
			r.attestations[0].PullRequest = pullNumber(number + 1)
			r.steps = append(r.steps, run("impl", 3, "implementer"))
			r.steps[len(r.steps)-1].PullRequest = pullNumber(number + 1)
		}, missing: []string{"attestation: task impl: step 2 of task impl has no attestation record at bbbbbbbbbb"}},
		"the needed task's own pull request, attested by a run on a third": {edit: func(r *fakeReader) {
			r.steps[2].PullRequest = pullNumber(number + 2)
			r.steps = append(r.steps, run("base", 1, "implementer"))
			r.steps[len(r.steps)-1].PullRequest = pullNumber(number + 1)
		}, missing: []string{"attestation: task base: step 2 of task base has no attestation record at bbbbbbbbbb"}},
		"this pull request, attested by a run on another": {edit: func(r *fakeReader) {
			r.attestations[1] = pass("base", 2, headB)
			r.steps[2].PullRequest = pullNumber(number + 1)
		}, missing: []string{"attestation: task base: step 2 of task base has no attestation record at bbbbbbbbbb"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := ownPullReader()
			c.edit(r)
			d := decide(t, r, headB)
			wantMissing(t, d, c.missing...)
			if c.missing != nil {
				return
			}
			want := Record{Kind: KindAttestation, ID: "base/base.2", Commit: headC, Source: "session session-base.2 (step step-base.2, plan generation 1)",
				Detail: "task base, step 2 of task base, pass", Carried: &Carry{From: headC, Answer: CarryForwardMergeOnly}}
			if !slices.ContainsFunc(d.Counted, func(record Record) bool { return reflect.DeepEqual(record, want) }) {
				t.Fatalf("Decide counted %+v; want %+v", d.Counted, want)
			}
		})
	}
}

// TestDecideTakesTheNewestAttestationThatReachesTheHead: of one attester's records that count for
// the pull request, the decision takes the newest that reaches the head, at it or carried there, so
// a newer pass of a needed task on its own pull request at a commit the head does not hold leaves an
// older pass at the head standing (spec R25 (2)). A newer failure still decides, wherever it is.
func TestDecideTakesTheNewestAttestationThatReachesTheHead(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		verdict string
		missing []string
	}{
		"a newer pass that does not reach the head": {verdict: workflowstore.VerdictPass},
		"a newer failure": {verdict: workflowstore.VerdictFail,
			missing: []string{"attestation: task base: step 2 of task base attested fail at eeeeeeeeee"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := ownPullReader()
			r.answers = map[conflicts.ForwardMergePair]CarryAnswer{rangeTo(headC, headB): {}}
			r.steps[2].PullRequest = nil
			r.steps = append(r.steps, run("base", 1, "implementer"))
			r.steps[len(r.steps)-1].PullRequest = pullNumber(number + 1)
			older := pass("base", 2, headB)
			newer := r.attestations[1]
			newer.Verdict, newer.WrittenAt = c.verdict, older.WrittenAt.Add(time.Minute)
			r.attestations[1] = newer
			r.attestations = append(r.attestations, older)
			d := decide(t, r, headB)
			wantMissing(t, d, c.missing...)
			if c.missing != nil {
				return
			}
			want := Record{Kind: KindAttestation, ID: "base/base.2", Commit: headB, Source: "session session-base.2 (step step-base.2, plan generation 1)",
				Detail: "task base, step 2 of task base, pass"}
			if !slices.ContainsFunc(d.Counted, func(record Record) bool { return reflect.DeepEqual(record, want) }) {
				t.Fatalf("Decide counted %+v; want the older pass at the head %+v", d.Counted, want)
			}
		})
	}
}

// TestDecideNamesTheEarlierCommitAndTheAnswerOfEachCarriedRecord names, for each record a merge of
// main that resolved a conflict carries, the earlier commit and the worker's answer, and keeps its
// own source: it is listed as the attestation or acceptance recorded at headA, never a new one.
func TestDecideNamesTheEarlierCommitAndTheAnswerOfEachCarriedRecord(t *testing.T) {
	t.Parallel()
	d := decide(t, carriedReader(CarryAnswer{BaseMergesOnly: true}), headB)
	wantMissing(t, d)
	carried := &Carry{From: headA, Answer: CarryBaseMergesOnly}
	want := []Record{
		{Kind: KindDesignGate, ID: issue, Commit: headB, Source: "the design gate the daemon published", Detail: "open"},
		{Kind: KindCheck, ID: "k1", Commit: headB, Source: "session s1 (tester)", Detail: "pass"},
		{Kind: KindAttestation, ID: "base/base.2", Commit: headA, Source: "session session-base.2 (step step-base.2, plan generation 1)", Detail: "task base, step 2 of task base, pass", Carried: carried},
		{Kind: KindAttestation, ID: "impl/impl.2", Commit: headA, Source: "session session-impl.2 (step step-impl.2, plan generation 1)", Detail: "task impl, step 2 of task impl, pass", Carried: carried},
		{Kind: KindAcceptance, ID: "accept-1", Commit: headA, Source: "session legion-daemon:ACME, acting through session-accept (task none, plan generation 1)", Detail: "role acceptance, passed", Carried: carried},
	}
	if !reflect.DeepEqual(d.Counted, want) {
		t.Fatalf("Decide counted %+v\nwant %+v", d.Counted, want)
	}
}

// TestDecideReadsAnUnreadCarryAsMissing reads a range whose answer is unread, and a base that is
// unread, as no carry, and names the unread carry. With an unread base the worker is not asked.
func TestDecideReadsAnUnreadCarryAsMissing(t *testing.T) {
	t.Parallel()
	r := carriedReader(CarryAnswer{ForwardMergeOnly: true, Unread: "the conflict worker answered fetch failed"})
	wantMissing(t, decide(t, r, headB),
		"attestation: task base: step 2 of task base: the carry of the attestation from aaaaaaaaaa to bbbbbbbbbb is unread: the conflict worker answered fetch failed",
		"attestation: task impl: step 2 of task impl: the carry of the attestation from aaaaaaaaaa to bbbbbbbbbb is unread: the conflict worker answered fetch failed",
		"acceptance: the carry of the acceptance of #7 from aaaaaaaaaa to bbbbbbbbbb is unread: the conflict worker answered fetch failed")

	for name, base := range map[string]Base{
		"unread":   {Ref: "main", Unread: "a push deleted the branch"},
		"all-zero": {Ref: "main", SHA: "0000000000000000000000000000000000000000"},
	} {
		r := carriedReader(CarryAnswer{ForwardMergeOnly: true})
		r.base = &base
		d := decide(t, r, headB)
		reason := base.Unread
		if reason == "" {
			reason = "Dispatch holds no commit of main"
		}
		wantMissing(t, d,
			"attestation: task base: step 2 of task base: the carry of the attestation from aaaaaaaaaa to bbbbbbbbbb is unread: the base main is unread: "+reason,
			"attestation: task impl: step 2 of task impl: the carry of the attestation from aaaaaaaaaa to bbbbbbbbbb is unread: the base main is unread: "+reason,
			"acceptance: the carry of the acceptance of #7 from aaaaaaaaaa to bbbbbbbbbb is unread: the base main is unread: "+reason)
		if len(r.asked) != 0 {
			t.Fatalf("with a base %s: Decide asked the worker %v, want no call", name, r.asked)
		}
	}
}

// TestDecideNamesARetryWhereACarryReadFailedForNow: a missing item that a carry read which failed
// for now caused sets the decision's Retry, so a writer stores and posts nothing and decides again
// later (spec R27): the worker's call failed, the worker left the range out, or the base is unread
// until GitHub is read again. A carry read that no retry changes, such as no worker, and an ordinary
// commit, still fail the decision and set no Retry.
func TestDecideNamesARetryWhereACarryReadFailedForNow(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		edit  func(r *fakeReader)
		retry string
	}{
		"the worker's call failed": {edit: func(r *fakeReader) {
			r.answers[rangeTo(headA, headB)] = CarryAnswer{Unread: "the conflict worker did not answer", Retry: true}
		}, retry: "is unread: the conflict worker did not answer"},
		"the worker left the range out": {edit: func(r *fakeReader) {
			r.leaveOut = true
		}, retry: "is unread: the conflict worker left the range unanswered"},
		"the base is unread for now": {edit: func(r *fakeReader) {
			r.base = &Base{Ref: "main", Unread: "two events of one second named different base branches", Retry: true}
		}, retry: "is unread: the base main is unread: two events of one second named different base branches"},
		"no worker": {edit: func(r *fakeReader) {
			r.answers[rangeTo(headA, headB)] = CarryAnswer{Unread: "Dispatch has no conflict worker"}
		}},
		"an unread base that no retry changes": {edit: func(r *fakeReader) {
			r.base = &Base{Ref: "main", Unread: "a push deleted the branch"}
		}},
		"an ordinary commit": {edit: func(*fakeReader) {}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := carriedReader(CarryAnswer{})
			c.edit(r)
			d := decide(t, r, headB)
			if d.Pass || (c.retry == "") != (d.Retry == "") || !strings.Contains(d.Retry, c.retry) {
				t.Fatalf("Decide = pass %t, retry %q, missing %q; want a failure whose retry names %q (none where empty)", d.Pass, d.Retry, missingDetails(d), c.retry)
			}
		})
	}
	// A read that failed for now and that no missing item rests on asks for no retry: every record
	// is at the head, so the decision asks the worker nothing.
	at := legionReader()
	at.answers = map[conflicts.ForwardMergePair]CarryAnswer{rangeTo(headA, headB): {Unread: "the conflict worker did not answer", Retry: true}}
	if d := decide(t, at, headA); !d.Pass || d.Retry != "" {
		t.Fatalf("with every record at the head: Decide = pass %t, retry %q; want a pass with no retry", d.Pass, d.Retry)
	}
}

// TestDecideAsksOneCarryForEveryPair decides a pull request whose attestations sit at two earlier
// commits and whose acceptance sits at one of them: one Carries call asks both ranges, each once.
// Where every record is at the head, no base and no carry is read.
func TestDecideAsksOneCarryForEveryPair(t *testing.T) {
	t.Parallel()
	r := carriedReader(CarryAnswer{ForwardMergeOnly: true})
	r.attestations[1].ReadHead = headC
	r.answers[rangeTo(headC, headB)] = CarryAnswer{ForwardMergeOnly: true}
	wantMissing(t, decide(t, r, headB))
	want := [][]conflicts.ForwardMergePair{{rangeTo(headA, headB), rangeTo(headC, headB)}}
	if !reflect.DeepEqual(r.asked, want) || r.reads["carry base"] != 1 {
		t.Fatalf("Decide asked %v and read the base %d times, want %v in one call and the base once", r.asked, r.reads["carry base"], want)
	}
	at := legionReader()
	wantMissing(t, decide(t, at, headA))
	if len(at.asked) != 0 || at.reads["carry base"] != 0 {
		t.Fatalf("with every record at the head: Decide asked %v and read the base %d times, want neither", at.asked, at.reads["carry base"])
	}
}

// TestDecideCarriesNoCheckPassByItself moves the pull request by a clean merge of main: k1 passed at
// headA, and no result of k1 is at headB, so k1 is missing at headB, while the attestations and the
// acceptance carry; no range the decision asks about is k1's.
func TestDecideCarriesNoCheckPassByItself(t *testing.T) {
	t.Parallel()
	r := carriedReader(CarryAnswer{ForwardMergeOnly: true})
	r.checks = []Check{{ID: "k1", State: "no", Reason: "no_result"}}
	wantMissing(t, decide(t, r, headB), "check: k1 reads no (no_result) at bbbbbbbbbb")
	if want := [][]conflicts.ForwardMergePair{{rangeTo(headA, headB)}}; !reflect.DeepEqual(r.asked, want) {
		t.Fatalf("Decide asked %v, want only the range of the attestations and the acceptance %v", r.asked, want)
	}
}

// TestDecideNamesTheSourceCommitOfACarriedResult counts a pass of k1 at the head whose stored
// carried_from is headC as the agent's result and names headC as its source.
func TestDecideNamesTheSourceCommitOfACarriedResult(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.checks = []Check{{ID: "k1", Pass: true, State: "yes", Results: []CheckResult{
		{ID: "result-1", Commit: headA, Source: "session s2 (merger)", Detail: "carried from " + headC + ": the merge changes no file k1 drives", CarriedFrom: headC},
	}}}
	d := decide(t, r, headA)
	wantMissing(t, d)
	if checks := countedOf(d, KindCheck); len(checks) != 1 || !reflect.DeepEqual(checks[0].Carried, &Carry{From: headC, Answer: CarryAgent}) {
		t.Fatalf("Decide counted the checks %+v; want k1 carried from %s by the agent", checks, headC)
	}
}

// TestDecideTreatsLookalikeTextAsAnOrdinaryPass counts a pass of k1 at the head with no
// carried_from, whose observed text reads like a carry, as an ordinary pass that names no source.
func TestDecideTreatsLookalikeTextAsAnOrdinaryPass(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.checks = []Check{{ID: "k1", Pass: true, State: "yes", Results: []CheckResult{
		{ID: "result-1", Commit: headA, Source: "session s1 (tester)", Detail: "carried from " + headC + ": still good"},
	}}}
	d := decide(t, r, headA)
	wantMissing(t, d)
	if checks := countedOf(d, KindCheck); len(checks) != 1 || checks[0].Carried != nil {
		t.Fatalf("Decide counted the checks %+v; want k1 as an ordinary pass with no source commit", checks)
	}
}

// TestDecideAnswersAFailedCarryReadAsItsError answers no decision where the base read or the
// Carries read fails, as for any other read.
func TestDecideAnswersAFailedCarryReadAsItsError(t *testing.T) {
	t.Parallel()
	for _, read := range []string{"carry base", "carries"} {
		r := carriedReader(CarryAnswer{ForwardMergeOnly: true})
		r.fail = read
		d, err := Decide(t.Context(), r, issue, PR{Repo: repo, Number: number, Head: headB, HeadRef: "legion/" + issue})
		if err == nil || !reflect.DeepEqual(d, Decision{}) {
			t.Errorf("Decide with the %s read failing = %+v, %v; want no decision and its error", read, d, err)
		}
	}
}

// TestAnswerOfReadsTheWorkersAnswerWithItsGuards reads a worker's answer as the merge gate does:
// an error, another range or no conflict_merges list is unread; a missing base_merges_only key on a
// range that is not forward-merge-only names the resolution unread. An error and another range are
// reads a later call can answer; an older worker's answer stays unread until the worker changes.
func TestAnswerOfReadsTheWorkersAnswerWithItsGuards(t *testing.T) {
	t.Parallel()
	pair := rangeTo(headA, headB)
	decode := func(raw string) conflicts.ForwardMergeAnswer {
		var got conflicts.ForwardMergeAnswer
		if err := got.UnmarshalJSON([]byte(raw)); err != nil {
			t.Fatal(err)
		}
		return got
	}
	for name, c := range map[string]struct {
		got     conflicts.ForwardMergeAnswer
		carries bool
		unread  string
		retry   bool
	}{
		"forward-merge-only": {decode(`{"pair":{"from":"` + headA + `","to":"` + headB + `"},"forward_merge_only":true,"base_merges_only":true,"conflict_merges":[]}`), true, "", false},
		"base-merges-only":   {decode(`{"pair":{"from":"` + headA + `","to":"` + headB + `"},"forward_merge_only":false,"base_merges_only":true,"conflict_merges":["` + headB + `"]}`), true, "", false},
		"ordinary":           {decode(`{"pair":{"from":"` + headA + `","to":"` + headB + `"},"forward_merge_only":false,"base_merges_only":false,"conflict_merges":["` + headB + `"]}`), false, "", false},
		"old worker":         {decode(`{"pair":{"from":"` + headA + `","to":"` + headB + `"},"forward_merge_only":true,"base_merges_only":true}`), false, "the conflict worker's answer has no conflict_merges list", false},
		"no base_merges_only": {decode(`{"pair":{"from":"` + headA + `","to":"` + headB + `"},"forward_merge_only":false,"conflict_merges":["` + headB + `"]}`), false,
			"the conflict worker's answer has no base_merges_only", false},
		"error":         {decode(`{"pair":{"from":"` + headA + `","to":"` + headB + `"},"error":"fetch failed","conflict_merges":[]}`), false, "the conflict worker answered fetch failed", true},
		"another range": {decode(`{"pair":{"from":"` + headC + `","to":"` + headB + `"},"forward_merge_only":true,"conflict_merges":[]}`), false, "the conflict worker answered another range", true},
	} {
		answer := AnswerOf(pair, c.got)
		if answer.Carries() != c.carries || answer.Unread != c.unread || answer.Retry != c.retry {
			t.Errorf("%s: AnswerOf = %+v (carries %t); want carries %t, unread %q, retry %t", name, answer, answer.Carries(), c.carries, c.unread, c.retry)
		}
	}
}
