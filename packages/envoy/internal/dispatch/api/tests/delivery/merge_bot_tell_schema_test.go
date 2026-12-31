//go:build testhooks

package delivery_test

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestMergeBotTellRepeatsItsWholeGeneratedCommentOrCommitsNothing(t *testing.T) {
	for _, moves := range []int{1, 2} {
		t.Run(map[int]string{1: "retry", 2: "refuse"}[moves], func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			teller, database, left := newTellerCase(t, mergebot.ModeStage)
			schema := pmdoc.ServedSchema()
			installs := []pmdoc.BlockSchema{pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2)}
			apitest.InstallAtDirectCommit(t, installs[:moves]...)
			told, err := teller.Tell(t.Context(), left)
			want := 1
			if moves == 2 {
				want = 0
				if told || !errors.Is(err, docs.ErrSchemaChangedDuringWrite) {
					t.Fatalf("Tell=%t error=%v, want retryable refusal", told, err)
				}
			} else if !told || err != nil || pmdoc.ServedSchema() == schema {
				t.Fatalf("Tell=%t error=%v, want one accepted tell after an install", told, err)
			}
			var tells, comments, events, indexed int
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from merge_bot_tells),
				(select count(*) from comments where author ->> 'id' = 'merge-bot'),
				(select count(*) from events where type = 'comment.created' and actor ->> 'id' = 'merge-bot'),
				(select count(distinct comment_id) from comment_blocks)`).Scan(&tells, &comments, &events, &indexed); err != nil {
				t.Fatal(err)
			}
			if tells != want || comments != want || events != want || indexed != want {
				t.Fatalf("tells=%d comments=%d events=%d indexed=%d, want each %d", tells, comments, events, indexed, want)
			}
			docs.OnTransactionSchemaCheckForTest(nil)
			if moves == 2 {
				if told, err := teller.Tell(t.Context(), left); !told || err != nil {
					t.Fatalf("same tell on the next pass=%t error=%v", told, err)
				}
			}
			if told, err := teller.Tell(t.Context(), left); told || err != nil {
				t.Fatalf("duplicate tell=%t error=%v, want no second comment", told, err)
			}
		})
	}
}
