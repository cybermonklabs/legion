package generation_test

import (
	"context"
	"testing"
)

func TestAnIdenticalBodyUnderANewTokenNeedsItsOwnAnchorBeforeServing(t *testing.T) {
	r := newRig()
	copy := r.serving(t)
	started, err := r.d.Start(context.Background())
	must(t, err)
	r.o.Rollback(copy.Body)
	if keep, err := r.d.Recheck(context.Background()); err != nil || keep {
		t.Fatalf("a different authority token kept the former token's anchor: keep %t, %v", keep, err)
	}
	if _, ready := r.d.State(); ready {
		t.Fatal("an unanchored version remained ready")
	}
	refreshed, err := r.d.Start(context.Background())
	must(t, err)
	if !refreshed.Serving() || refreshed.Copy.Token == started.Copy.Token || r.o.anchorCalls != 2 {
		t.Fatalf("the rewritten body did not obtain its own exact-token anchor: %+v after %d anchor reads", refreshed, r.o.anchorCalls)
	}
}
