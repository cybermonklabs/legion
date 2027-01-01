//go:build testhooks

package store

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
)

//nolint:paralleltest // it sets the process-wide accesslog.SetOutput.
func TestASnapshotsAccessTimeCountsTheSettingOfItsRights(t *testing.T) {
	_, request := openRequestProbe(t)
	logged := captureRequestLines(t)
	serveLogged(func(_ http.ResponseWriter, r *http.Request) {
		ctx := WithViewerSource(r.Context(), func(context.Context) (*PreparedViewer, error) { return Prepare(Viewer{}) })
		ctx = WithTransactionViewerSource(ctx, func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			prepared, err := Prepare(Viewer{Sees: []string{"PUB"}})
			return ctx, prepared, err
		})
		tx, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Errorf("open a snapshot: %v", err)
			return
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Errorf("end the snapshot: %v", err)
		}
	})
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 1 {
		t.Fatalf("want one access-log line, got %d:\n%s", len(lines), logged.String())
	}
	if spent := accesslogtest.Field(lines[0], "access_check_ns"); spent == "" || spent == "0" {
		t.Errorf("a snapshot whose grant read records no time logs no access time for the setting of its rights: %s", lines[0])
	}
}
