package proof

import "testing"

var allowedAxioms = map[string]bool{"propext": true, "Quot.sound": true}

func mustBuild(t *testing.T) Built {
	t.Helper()
	dir := t.TempDir()
	if err := MaterializeSources(dir); err != nil {
		t.Fatalf("MaterializeSources: %v", err)
	}
	b, err := Build(t.Context(), dir, dir)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return b
}

func TestProofAxioms(t *testing.T) {
	b := mustBuild(t)
	for _, th := range ExpectedTheorems {
		axs, ok := b.Axioms[th]
		if !ok {
			t.Fatalf("no axioms line for %s", th)
		}
		t.Logf("theorem %s uses axioms %v", th, axs)
	}
	for th, axs := range b.Axioms {
		for _, a := range axs {
			if !allowedAxioms[a] {
				t.Errorf("theorem %s uses forbidden axiom %s", th, a)
			}
		}
	}
}

func TestOracleCases(t *testing.T) {
	o := NewOracle(mustBuild(t))
	cases := []string{
		"no-record\ta=1\t",
		"holds\ta=1\t1:ok:a=1",
		"answer-differs\ta=2\t1:ok:a=1",
		"incomplete-before-complete\ta=1\t0:stale:a=1;1:ok:a=1",
		"second-question-differs\ta=1,b=2\t1:ok:a=1,b=3",
	}
	want := []Answer{
		{ID: "no-record", Reuse: false},
		{ID: "holds", Reuse: true, Result: "ok"},
		{ID: "answer-differs", Reuse: false},
		{ID: "incomplete-before-complete", Reuse: true, Result: "ok"},
		{ID: "second-question-differs", Reuse: false},
	}
	got, err := o.Answer(t.Context(), cases)
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("got %d answers, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("case %q: got %+v, want %+v", cases[i], got[i], want[i])
		}
	}
	t.Logf("oracle answered %d hand-written cases: %d reuse, %d run", len(got),
		countReuse(got), len(got)-countReuse(got))
}

func countReuse(answers []Answer) int {
	n := 0
	for _, a := range answers {
		if a.Reuse {
			n++
		}
	}
	return n
}
