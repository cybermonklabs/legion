//go:build testhooks

package delivery_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestMergeBotTellRepeatsItsWholeGeneratedCommentUntilNoInstallOvertakesIt(t *testing.T) {
	for _, moves := range []int{1, 2} {
		t.Run(map[int]string{1: "one install", 2: "two installs"}[moves], func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			teller, database, left := newTellerCase(t, mergebot.ModeStage)
			installs := []pmdoc.BlockSchema{pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2)}
			checks := apitest.InstallAtDirectCommit(t, installs[:moves]...)
			if told, err := teller.Tell(t.Context(), left); !told || err != nil {
				t.Fatalf("Tell=%t error=%v, want one accepted tell after the installs", told, err)
			}
			if got := int(checks.Load()); got <= moves {
				t.Fatalf("the tell reached %d commit checks, want one more attempt after each of %d installs", got, moves)
			}
			var tells, comments, events, indexed int
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from merge_bot_tells),
				(select count(*) from comments where author ->> 'id' = 'merge-bot'),
				(select count(*) from events where type = 'comment.created' and actor ->> 'id' = 'merge-bot'),
				(select count(distinct comment_id) from comment_blocks)`).Scan(&tells, &comments, &events, &indexed); err != nil {
				t.Fatal(err)
			}
			if tells != 1 || comments != 1 || events != 1 || indexed != 1 {
				t.Fatalf("tells=%d comments=%d events=%d indexed=%d, want one of each", tells, comments, events, indexed)
			}
			docs.OnTransactionSchemaCheckForTest(nil)
			if told, err := teller.Tell(t.Context(), left); told || err != nil {
				t.Fatalf("duplicate tell=%t error=%v, want no second comment", told, err)
			}
		})
	}
}
