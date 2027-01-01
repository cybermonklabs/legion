package workflowstore

// R24Reconcile's probe of candidate 14328913: stored (daemon-written) and derived
// (Dispatch-computed) attestations of one key, read together by readAttestations, the
// function IssueAttestationsWithCurrentPulls calls with the derived map.
//
// Expected outcomes come from INFRA-4843 v-attest-pr (Verification v278) and R24/R27, not
// from the candidate's code: a pass P under a pull request stands unless a fail or a
// reviewer's read of the same key, under any pull request or under none, has an attempt and
// entry at or above P's; a write below P's attempt and entry leaves P unchanged; two
// conflicting facts of one run are no pass.

import (
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type r24Fact struct {
	pull           int // 0 names no pull request
	attempt, entry int64
	verdict        string
}

type r24Case struct {
	name      string
	stored    []r24Fact // written in order through PutAttestation as the daemon
	derived   *r24Fact  // the derived map's one fact
	wantPass  bool      // the verdict #12 must read
	storeOnly bool      // control: read without the derived map
}

func TestR24ProbeStoredAndDerivedPrecedence(t *testing.T) {
	pool := storetest.Open(t).Pool
	pass := func(pull int, a, e int64) r24Fact { return r24Fact{pull, a, e, VerdictPass} }
	fail := func(pull int, a, e int64) r24Fact { return r24Fact{pull, a, e, VerdictFail} }
	read := func(pull int, a, e int64) r24Fact { return r24Fact{pull, a, e, VerdictRead} }
	ptr := func(f r24Fact) *r24Fact { return &f }
	cases := []r24Case{
		// Controls: the instrument sees each source alone.
		{name: "C1 stored fail #12 alone", stored: []r24Fact{fail(12, 2, 6)}, wantPass: false, storeOnly: true},
		{name: "C2 derived pass #12 alone", derived: ptr(pass(12, 2, 5)), wantPass: true},
		{name: "C3 same fact stored and derived", stored: []r24Fact{pass(12, 2, 5)}, derived: ptr(pass(12, 2, 5)), wantPass: true},
		{name: "C4 stored fail #13 older than derived pass #12", stored: []r24Fact{fail(13, 2, 4)}, derived: ptr(pass(12, 2, 5)), wantPass: true},
		{name: "C5 stored unnamed fail older than derived pass #12", stored: []r24Fact{fail(0, 1, 99)}, derived: ptr(pass(12, 2, 5)), wantPass: true},
		// Same pull request, one id.
		{name: "S1 stored fail #12 newer entry, derived pass #12", stored: []r24Fact{fail(12, 2, 6)}, derived: ptr(pass(12, 2, 5)), wantPass: false},
		{name: "S2 stored fail #12 newer attempt, derived pass #12", stored: []r24Fact{fail(12, 3, 0)}, derived: ptr(pass(12, 2, 5)), wantPass: false},
		{name: "S3 stored read #12 newer, derived pass #12", stored: []r24Fact{read(12, 2, 6)}, derived: ptr(pass(12, 2, 5)), wantPass: false},
		{name: "S4 stored fail #12 equal run, derived pass #12", stored: []r24Fact{fail(12, 2, 5)}, derived: ptr(pass(12, 2, 5)), wantPass: false},
		{name: "S5 stored pass #12, derived fail #12 newer", stored: []r24Fact{pass(12, 2, 5)}, derived: ptr(fail(12, 2, 6)), wantPass: false},
		{name: "S6 stored pass #12 newer, derived fail #12 older", stored: []r24Fact{pass(12, 2, 6)}, derived: ptr(fail(12, 2, 5)), wantPass: true},
		{name: "S7 stored fail #12 older, derived pass #12 newer", stored: []r24Fact{fail(12, 2, 4)}, derived: ptr(pass(12, 2, 5)), wantPass: true},
		// No pull request named.
		{name: "U1 stored unnamed fail newer, derived pass #12", stored: []r24Fact{fail(0, 2, 6)}, derived: ptr(pass(12, 2, 5)), wantPass: false},
		{name: "U2 stored unnamed read equal, derived pass #12", stored: []r24Fact{read(0, 2, 5)}, derived: ptr(pass(12, 2, 5)), wantPass: false},
		// Another pull request.
		{name: "O1 stored read #13 equal, derived pass #12", stored: []r24Fact{read(13, 2, 5)}, derived: ptr(pass(12, 2, 5)), wantPass: false},
		{name: "O2 stored read #13 newer, derived pass #12", stored: []r24Fact{read(13, 3, 0)}, derived: ptr(pass(12, 2, 5)), wantPass: false},
		{name: "O3 stored fail #13 equal, derived pass #12", stored: []r24Fact{fail(13, 2, 5)}, derived: ptr(pass(12, 2, 5)), wantPass: false},
		{name: "O4 stored pass #12, derived fail #13 equal", stored: []r24Fact{pass(12, 2, 5)}, derived: ptr(fail(13, 2, 5)), wantPass: false},
		{name: "O5 stored pass #12, derived fail #13 newer", stored: []r24Fact{pass(12, 2, 5)}, derived: ptr(fail(13, 3, 0)), wantPass: false},
		{name: "O6 stored pass #12, derived fail #13 older", stored: []r24Fact{pass(12, 2, 5)}, derived: ptr(fail(13, 2, 4)), wantPass: true},
		// Stored history under #12 with a derived run of the same pull at the stored fail's run.
		{name: "H1 stored fail #12 (2,5) then stored pass #12 (2,6); derived pass #12 (2,5)", stored: []r24Fact{fail(12, 2, 5), pass(12, 2, 6)}, derived: ptr(pass(12, 2, 5)), wantPass: true},
		{name: "H2 stored pass #12 (2,5) then stored fail #12 (2,6); derived pass #12 (2,5)", stored: []r24Fact{pass(12, 2, 5), fail(12, 2, 6)}, derived: ptr(pass(12, 2, 5)), wantPass: false},
	}
	step := uuid.NewString()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			issue := "LEG-" + uuid.NewString()
			write := func(f r24Fact) AttestationWrite {
				w := testerOfA(step)
				w.Issue, w.Attempt, w.Entry, w.Verdict = issue, f.attempt, f.entry, f.verdict
				w.Report = ""
				if f.pull != 0 {
					w.PullRequest = &StepPullRequest{Repo: "acme/widgets", Number: f.pull}
				}
				return w
			}
			for i, f := range c.stored {
				putAttestation(t, pool, write(f), minute(i))
			}
			var current map[string]Attestation
			if c.derived != nil && !c.storeOnly {
				d := attestationOf(write(*c.derived), minute(30))
				d.Writer = model.Actor{Kind: "system", ID: "dispatch-task-workflow"}
				current = map[string]Attestation{d.ID: d}
			}
			rows, err := readAttestations(t.Context(), pool, issue, nil, nil, current)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			var got *Attestation
			for i := range rows {
				if p := rows[i].PullRequest; p != nil && p.Number == 12 {
					got = &rows[i]
				}
			}
			var dump string
			for _, r := range rows {
				pull := "none"
				if r.PullRequest != nil {
					pull = fmt.Sprint("#", r.PullRequest.Number)
				}
				dump += fmt.Sprintf(" [%s %s a%d e%d by %s/%s]", pull, r.Verdict, r.Attempt, r.Entry, r.Writer.Kind, r.Writer.ID)
			}
			gotPass := got != nil && got.Verdict == VerdictPass
			t.Logf("R24PROBE case=%q want_pass=%t got_pass=%t rows=%s", c.name, c.wantPass, gotPass, dump)
			if gotPass != c.wantPass {
				t.Errorf("R24PROBE MISMATCH case=%q: #12 reads pass=%t, want pass=%t", c.name, gotPass, c.wantPass)
			}
		})
	}
}
