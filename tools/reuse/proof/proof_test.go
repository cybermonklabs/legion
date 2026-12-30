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
		"no-record\tdecl_a=#1\t",
		"holds\tdecl_a=#1\t1:value~ok:decl_a=#1",
		"answer-differs\tdecl_a=#2\t1:value~ok:decl_a=#1",
		"incomplete-before-complete\tdecl_a=#1\t0:value~stale:decl_a=#1;1:value~ok:decl_a=#1",
		"second-question-differs\tdecl_a=#1,decl_b=#2\t1:value~ok:decl_a=#1,decl_b=#3",
	}
	want := []Answer{
		{ID: "no-record", Reuse: false},
		{ID: "holds", Reuse: true, Result: "value~ok"},
		{ID: "answer-differs", Reuse: false},
		{ID: "incomplete-before-complete", Reuse: true, Result: "value~ok"},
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
	for _, adrift := range []string{
		"untagged\tdecl_a=1\t",
		"unescaped\tdecl_a=#1\t1:value~ok:decl_a=#1=2",
		"no-kind\ta=#1\t",
	} {
		if _, err := o.Answer(t.Context(), []string{adrift}); err == nil {
			t.Errorf("the oracle answered %q, a line that is not in the form it reads", adrift)
		} else {
			t.Logf("the oracle refuses %q: %s", adrift, firstLine(err.Error()))
		}
	}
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
