package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestTheVersionPassRunsBesideTheKeyFill: the pass turns old versions into deltas, and the fill gives the same rows their
// keys. One call of the pass runs beside each batch of the fill, over documents that an earlier build stored without keys.
func TestTheVersionPassRunsBesideTheKeyFill(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openMigratedTestStore(t, latestVersion)
	const documents, numbers = 24, 6
	text := func(number int) string {
		return fmt.Sprintf("# A spec\n\nVersion %d.\n\n", number) + strings.Repeat("A line that every version of the document holds.\n", 60)
	}
	var texts []string
	for number := range numbers {
		texts = append(texts, text(number+1))
	}
	for document := range documents {
		seedPrimaryDocument(t, store, fmt.Sprintf("DEM-%d", document+1), texts...)
	}
	if err := pgx.BeginFunc(ctx, store.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `set local session_replication_role = replica;
			update artifact_versions set project_key = null, owner = null;
			update artifact_version_forms set project_key = null, owner = null`)
		return err
	}); err != nil {
		t.Fatalf("take the keys of every version away: %v", err)
	}
	counted := func(what, statement string, want int) {
		t.Helper()
		var got int
		if err := store.Pool.QueryRow(ctx, statement).Scan(&got); err != nil {
			t.Fatalf("count %s: %v", what, err)
		}
		if got != want {
			t.Errorf("%d %s, want %d", got, what, want)
		}
	}
	const unkeyed = `select (select count(*) from artifact_versions where project_key is distinct from 'DEM')
		+ (select count(*) from artifact_version_forms where project_key is distinct from 'DEM')`
	counted("rows without their key before the fill", unkeyed, 2*documents*numbers)

	everyBuildReads := func(context.Context, versions.Querier) ([]string, error) { return nil, nil }
	tryRoom := func(ctx context.Context, tx pgx.Tx, artifactID string) (bool, error) {
		return advisorystore.LockDocumentRoom(artifactID, advisorystore.Tried, advisorystore.Transaction).Try(ctx, tx)
	}
	pass := func() versions.PassReport {
		report, err := versions.Pass(ctx, store.Pool, everyBuildReads, ExecLockWait, tryRoom, versions.PassLimits{Documents: 4, Rows: 12, TextBytes: 1 << 20}, discardLog)
		if err != nil || report.Failed != 0 {
			t.Errorf("a call of the pass beside the fill ends with %v and %d failed documents %v", err, report.Failed, report.FailedArtifacts)
		}
		return report
	}
	pass()
	var besides, changedBeside int
	beside := func(_ context.Context, batch func() (bool, error)) (bool, error) {
		reported := make(chan versions.PassReport, 1)
		go func() { reported <- pass() }()
		done, err := batch()
		if report := <-reported; report.Changed > 0 {
			besides++
			changedBeside += report.Changed
		}
		return done, err
	}
	if err := store.fillKeys(ctx, discardLog, RowSecurityClasses, []keyFill{{table: "artifact_versions", around: beside}, {table: "artifact_version_forms", around: beside}}); err != nil {
		t.Fatalf("the fill beside the pass: %v", err)
	}
	if besides < 2 {
		t.Errorf("%d calls of the pass changed rows beside a batch, so this test proves nothing", besides)
	}
	t.Logf("%d calls of the pass changed %d rows beside the fill", besides, changedBeside)
	for left := 1; left > 0; {
		report := pass()
		if left = report.OwedLeft; left > 0 && report.Changed == 0 && report.Documents == 0 {
			t.Fatalf("the pass stands still with %d documents owed", left)
		}
	}

	counted("rows without their key after the fill and the pass", unkeyed, 0)
	counted("whole versions after the pass", `select count(*) from artifact_versions where markdown is not null`, documents)
	for number := range numbers {
		counted(fmt.Sprintf("documents that read version %d back", number+1), fmt.Sprintf(`select count(*) from artifact_versions
			where number = %d and artifact_version_text(artifact_id, number) = %s`, number+1, QuoteLiteral(text(number+1))), documents)
	}
}
