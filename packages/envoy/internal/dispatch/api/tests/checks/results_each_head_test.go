//go:build testhooks

package checks_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

const (
	eachHeadH2     = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	eachHeadH3     = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	eachHeadH4     = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	eachHeadMerged = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
)

func eachHeadSame(got, want []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

func TestEachOpenHeadHoldsTheStateOfItsOwnResults(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH2, "open", rig.Issue)

	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", apitest.EachHeadH1)
	check := apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", "")
	apitest.EachHeadWants(t, "a pass at H1 alone", apitest.EachHeadAt(t, check, apitest.EachHeadH1), "yes", "")
	apitest.EachHeadWants(t, "no result at H2", apitest.EachHeadAt(t, check, eachHeadH2), "no", "no_result")

	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "fail", eachHeadH2)
	check = apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", "")
	apitest.EachHeadWants(t, "the pass at H1 beside a fail at H2", apitest.EachHeadAt(t, check, apitest.EachHeadH1), "yes", "")
	apitest.EachHeadWants(t, "the fail at H2", apitest.EachHeadAt(t, check, eachHeadH2), "no", "fail")
	if len(check.PassStands.Subjects) != 2 {
		t.Fatalf("k1 has %d subjects, want one for each of the two open heads: %+v", len(check.PassStands.Subjects), check.PassStands)
	}
}

func TestTheStateAtAHeadComesOnlyFromItsCommit(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH2, "open", rig.Issue)

	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", apitest.EachHeadH1)
	check := apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", "")
	apitest.EachHeadWants(t, "nothing at H2", apitest.EachHeadAt(t, check, eachHeadH2), "no", "no_result")
	if check.PassStands.Answer != "no" {
		t.Fatalf("with no result at H2, k1 answers %+v, want no", check.PassStands)
	}

	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, apitest.EachHeadH1, "open", rig.Issue)
	check = apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", "")
	for _, subject := range check.PassStands.Subjects {
		apitest.EachHeadWants(t, "two pull requests at H1", subject, "yes", "")
	}
	if len(check.PassStands.Subjects) == 0 || check.PassStands.Answer != "yes" {
		t.Fatalf("with both pull requests at H1, which holds a pass, k1 answers %+v, want yes at each head", check.PassStands)
	}

	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "fail", eachHeadH3)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, eachHeadH3, "open", rig.Issue)
	check = apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", "")
	apitest.EachHeadWants(t, "#70 at H3, which holds a fail", apitest.EachHeadAt(t, check, eachHeadH3), "no", "fail")

	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, eachHeadH4, "open", rig.Issue)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", eachHeadH4)
	check = apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", "")
	apitest.EachHeadWants(t, "#70 at H4, which holds a pass", apitest.EachHeadAt(t, check, eachHeadH4), "yes", "")
	if at := apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", eachHeadH3); at.PassStands.Answer != "no" {
		t.Fatalf("a read at H3, which holds the fail alone, answers %+v for k1, want no", at.PassStands)
	}
}

func TestAPassStandsForTheCheckOnlyWhenEachOpenHeadReadsYes(t *testing.T) {
	t.Parallel()
	open := []string{apitest.EachHeadH1, eachHeadH2, eachHeadH3}
	newRig := func(t *testing.T) apitest.HeadRuleRig {
		t.Helper()
		rig := testserver.NewHeadRuleRig(t)
		for index, head := range open {
			apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70+index, head, "open", rig.Issue)
		}
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 69, eachHeadMerged, "merged", rig.Issue)
		return rig
	}

	t.Run("a pass at each open head in turn", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t)
		for index, head := range open {
			testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", head)
			check := apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", "")
			want := "no"
			if index == len(open)-1 {
				want = "yes"
			}
			if check.PassStands.Answer != want {
				t.Fatalf("with passes at %d of %d open heads, k1 answers %+v, want %s", index+1, len(open), check.PassStands, want)
			}
			if got := len(check.PassStands.Subjects); got != len(open) {
				t.Fatalf("k1 has %d subjects, want one for each of the %d open heads and none for the merged one: %+v",
					got, len(open), check.PassStands)
			}
		}
	})
	t.Run("the head with no pass is last", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewHeadRuleRig(t)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH2, "open", rig.Issue)
		apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 72, eachHeadH3, "open", rig.Issue)
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", eachHeadH3)
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", eachHeadH2)
		check := apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", "")
		if check.PassStands.Answer != "no" {
			t.Fatalf("passes at the first two heads, with the no head last, answer %+v, want no", check.PassStands)
		}
		subjects := check.PassStands.Subjects
		if len(subjects) != 3 || subjects[2].Basis.Commit != apitest.EachHeadH1 {
			t.Fatalf("the no head is not last: %+v", subjects)
		}
	})

	t.Run("a pass at the merged head alone", func(t *testing.T) {
		t.Parallel()
		rig := newRig(t)
		testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", eachHeadMerged)
		if check := apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", ""); check.PassStands.Answer != "no" {
			t.Fatalf("a pass at the merged head alone answers %+v, want no", check.PassStands)
		}
	})
}

func TestTheRolesOfAHeadAreThePassesAtThatHead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", rig.Issue)
	apitest.WriteHead(t, rig.Database, apitest.CiJobRepository, 71, eachHeadH2, "open", rig.Issue)

	implementerAtH1 := testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "implementer", "pass", apitest.EachHeadH1)
	testerAtH2 := testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", eachHeadH2)
	check := apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", "")
	if check.PassStands.Answer != "yes" || len(check.PassStands.Roles) != 0 {
		t.Fatalf("with the implementer's pass at H1 alone and the tester's at H2 alone, k1 answers %+v, want yes with no role", check.PassStands)
	}
	for _, want := range []struct {
		head, role, result string
	}{{apitest.EachHeadH1, "implementer", implementerAtH1}, {eachHeadH2, "tester", testerAtH2}} {
		subject := apitest.EachHeadAt(t, check, want.head)
		if subject.Answer != "yes" || !slices.Equal(subject.Roles, []string{want.role}) || !slices.Equal(subject.Results, []string{want.result}) {
			t.Fatalf("the head at %s reads %+v, want yes from %s alone, decided by %s", want.head, subject, want.role, want.result)
		}
	}

	testerAtH1 := testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", apitest.EachHeadH1)
	check = apitest.EachHeadRead(t, rig.Handler, rig.Issue, "k1", "")
	if check.PassStands.Answer != "yes" || !slices.Equal(check.PassStands.Roles, []string{"tester"}) {
		t.Fatalf("with the tester's pass at each head, k1 answers %+v, want yes from the tester alone", check.PassStands)
	}
	if subject := apitest.EachHeadAt(t, check, apitest.EachHeadH1); !eachHeadSame(subject.Roles, []string{"implementer", "tester"}) ||
		!eachHeadSame(subject.Results, []string{implementerAtH1, testerAtH1}) {
		t.Fatalf("the head at H1 reads %+v, want the roles implementer and tester, decided by %s and %s", subject, implementerAtH1, testerAtH1)
	}
}
