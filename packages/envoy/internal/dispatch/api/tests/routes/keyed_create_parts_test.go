//go:build testhooks

package routes_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

// The keyed-create proof sends each create, the same create again and another body under the same key. Under Bazel one
// test may take 60 seconds (docs/testing/running-tests-with-bazel.md), so these tests share the cases.
func createProofParts() []func(*testing.T) {
	return []func(*testing.T){
		TestEveryKeyedCreateReplaysWithoutAnotherCreation1,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation2,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation3,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation4,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation5,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation6,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation7,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation8,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation9,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation10,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation11,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation12,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation13,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation14,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation15,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation16,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation17,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation18,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation19,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation20,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation21,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation22,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation23,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation24,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation25,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation26,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation27,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation28,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation29,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation30,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation31,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation32,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation33,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation34,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation35,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation36,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation37,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation38,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation39,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation40,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation41,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation42,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation43,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation44,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation45,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation46,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation47,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation48,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation49,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation50,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation51,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation52,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation53,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation54,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation55,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation56,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation57,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation58,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation59,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation60,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation61,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation62,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation63,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation64,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation65,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation66,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation67,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation68,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation69,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation70,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation71,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation72,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation73,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation74,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation75,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation76,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation77,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation78,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation79,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation80,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation81,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation82,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation83,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation84,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation85,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation86,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation87,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation88,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation89,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation90,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation91,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation92,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation93,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation94,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation95,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation96,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation97,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation98,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation99,
		TestEveryKeyedCreateReplaysWithoutAnotherCreation100,
	}
}

// TestEveryKeyedCreateHasACaseInOnePart holds the cases to the routes that the server composes, and the parts to the
// cases: together they run each case once.
func TestEveryKeyedCreateHasACaseInOnePart(t *testing.T) {
	t.Parallel()
	registry := createProofRegistry(t)
	fixtures, calls := createProofCases(registry)
	if len(fixtures) == 0 {
		t.Fatal("the full route registry supplied no create fixtures")
	}
	createProofCensus(t, registry, fixtures, calls)
	cases, parts := slices.Concat(fixtures, calls), createProofParts()
	runs := map[string]int{}
	for part, test := range parts {
		if name, want := apitest.TestName(test), fmt.Sprintf("TestEveryKeyedCreateReplaysWithoutAnotherCreation%d", part+1); name != want {
			t.Errorf("part %d is %s, want %s", part+1, name, want)
		}
		for _, fixture := range createProofShare(cases, part, len(parts)) {
			runs[fixture.Route+"/"+fixture.Variant]++
		}
	}
	for _, fixture := range cases {
		if name := fixture.Route + "/" + fixture.Variant; runs[name] != 1 {
			t.Errorf("the parts run the case %s %d times, want once", name, runs[name])
		}
	}
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation1(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation2(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation3(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation4(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation5(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation6(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation7(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation8(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation9(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation10(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation11(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation12(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation13(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation14(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation15(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation16(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation17(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation18(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation19(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation20(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation21(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation22(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation23(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation24(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation25(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation26(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation27(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation28(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation29(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation30(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation31(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation32(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation33(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation34(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation35(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation36(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation37(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation38(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation39(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation40(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation41(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation42(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation43(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation44(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation45(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation46(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation47(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation48(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation49(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation50(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation51(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation52(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation53(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation54(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation55(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation56(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation57(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation58(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation59(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation60(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation61(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation62(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation63(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation64(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation65(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation66(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation67(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation68(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation69(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation70(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation71(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation72(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation73(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation74(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation75(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation76(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation77(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation78(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation79(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation80(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation81(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation82(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation83(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation84(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation85(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation86(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation87(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation88(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation89(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation90(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation91(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation92(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation93(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation94(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation95(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation96(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation97(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation98(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation99(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}

func TestEveryKeyedCreateReplaysWithoutAnotherCreation100(t *testing.T) {
	t.Parallel()
	createProofPart(t)
}
