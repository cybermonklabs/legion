package workflowstore

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Row security hides the report of an issue that the reader may not see, and its answer then has no
// issue, run or start. A receipt whose report is missing gives the same row.
func TestAReceiptWhoseReportIsHiddenGivesNoAnswer(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	key := ReportKey{Owner: "owner", Key: "key", Digest: "digest"}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		return KeepReportReceipt(ctx, tx, key, nil, "session", uuid.NewString(), []byte(`{}`))
	}); err != nil {
		t.Fatal(err)
	}
	if answer, err := ReadReportAnswer(ctx, pool, key.Owner, key.Key); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the answer is %+v (%v), want no row", answer, err)
	}
}
