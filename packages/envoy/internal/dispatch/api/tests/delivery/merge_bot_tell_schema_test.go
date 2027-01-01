//go:build testhooks

package delivery_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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

//nolint:paralleltest // it installs a process-wide block schema.
func TestAQuietForkTellRunsOnceWhenASchemaInstallFollowsItsCommit(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	teller, database, left := newTellerCaseLeaving(t, mergebot.ModeLand, func(left *mergebot.StagingLeft) {
		left.Reason, left.Test = mergebot.LeftNotReady, mergebot.LeftFromFork
	})
	if told, err := teller.Tell(t.Context(), left); !told || err != nil {
		t.Fatalf("the first tell of the fork=%t error=%v", told, err)
	}
	afterCommit := new(storetest.AfterCommit)
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = afterCommit })
	served := pmdoc.ServedSchema()
	afterCommit.Arm(func() {
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
			t.Errorf("install after the tell's commit: %v", err)
		}
	})
	again := left
	again.Staging = uuid.Must(uuid.NewV7())
	told, err := delivery.NewMergeBotTeller(core.Deps{Store: traced}).Tell(t.Context(), again)
	if !told || err != nil {
		t.Fatalf("the quiet tell=%t error=%v, want it told by its one attempt", told, err)
	}
	if pmdoc.ServedSchema() == served {
		t.Fatal("no schema was installed after the commit")
	}
	var tells, comments int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from merge_bot_tells),
		(select count(*) from comments where author ->> 'id' = 'merge-bot')`).Scan(&tells, &comments); err != nil {
		t.Fatal(err)
	}
	if tells != 2 || comments != 1 {
		t.Fatalf("tells=%d comments=%d, want 2 and 1", tells, comments)
	}
}
