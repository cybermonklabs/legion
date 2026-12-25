package delivery

import (
	"reflect"
	"slices"
	"testing"
)

// TestTheCandidatesMemoKeysTheTitleOnlyKeys: two attributions of one pull request in one read, whose
// texts give every input alike but whether the title alone names the issue (TitleOnlyKeys), each
// take the candidates their own inputs resolve: the title's sole key ranks as the title's, and the
// body's mention of the same key ranks below the commit trailers. The second answers as a read with
// no memo answers it.
func TestTheCandidatesMemoKeysTheTitleOnlyKeys(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 12)
	url := "https://github.com/" + deliveryRepo + "/pull/12"
	inTitle := attributionFacts{Repo: deliveryRepo, URL: url, Title: issue + ": tidy the popup", HeadRef: "fix"}
	inBody := attributionFacts{Repo: deliveryRepo, URL: url, Title: "Tidy the popup", Body: "Follows " + issue + ".", HeadRef: "fix"}
	titleInputs, bodyInputs := attributionInputsFrom(inTitle), attributionInputsFrom(inBody)
	if slices.Equal(titleInputs.TitleOnlyKeys, bodyInputs.TitleOnlyKeys) {
		t.Fatalf("premise: both attributions' title-only keys are %q, want them to differ", titleInputs.TitleOnlyKeys)
	}
	bodyInputs.TitleOnlyKeys = titleInputs.TitleOnlyKeys
	if !reflect.DeepEqual(titleInputs, bodyInputs) {
		t.Fatalf("premise: the inputs differ beyond the title-only keys:\n\t%+v\n\t%+v", titleInputs, bodyInputs)
	}

	attributor := NewAttributor()
	alone, err := attributor.headAttribution(ctx, silentLog, pool, nil, inBody, deliveryRepo)
	if err != nil {
		t.Fatalf("attribute the body's mention with no memo: %v", err)
	}
	scope := &ReadScope{}
	first, err := attributor.headAttribution(ctx, silentLog, pool, scope, inTitle, deliveryRepo)
	if err != nil {
		t.Fatalf("attribute the title's key in the read: %v", err)
	}
	second, err := attributor.headAttribution(ctx, silentLog, pool, scope, inBody, deliveryRepo)
	if err != nil {
		t.Fatalf("attribute the body's mention in the read: %v", err)
	}
	if first.rank != rankSingleTitle || alone.rank != rankTitleBodyMention {
		t.Fatalf("premise: the title's key ranks %d and the body's mention alone %d, want %d and %d",
			first.rank, alone.rank, rankSingleTitle, rankTitleBodyMention)
	}
	if second.rank != alone.rank || second.reason != alone.reason {
		t.Errorf("the body's mention after the title's key in one read ranks %d by %q, want %d by %q, as with no memo",
			second.rank, second.reason, alone.rank, alone.reason)
	}
}
