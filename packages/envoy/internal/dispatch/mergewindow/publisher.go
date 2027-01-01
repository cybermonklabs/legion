package mergewindow

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type PublicationTables struct{ Verdicts, Attempts string }

var (
	WindowTables     = PublicationTables{"merge_window_verdicts", "merge_window_post_attempts"}
	CheckRunTables   = PublicationTables{"check_run_verdicts", "check_run_post_attempts"}
	windowJournal    = publicationJournal{WindowTables, checknames.MergeWindowCheck, "dispatch: merge window:"}
	legacyJournalSQL = strings.NewReplacer("/*check*/", "", "/*a.check*/", "", "/*h.check*/", "")
)

type publicationJournal struct {
	tables    PublicationTables
	checkName string
	logPrefix string
}

func (j publicationJournal) named() bool { return j.tables == CheckRunTables }

// Scope markers keep the legacy SQL unchanged without allowing a check name to become SQL.
func (j publicationJournal) bind(query string, args []any) (string, []any) {
	if !j.named() {
		return legacyJournalSQL.Replace(query), args
	}
	bind := "=$" + strconv.Itoa(len(args)+1)
	return strings.NewReplacer(
		"merge_window_verdicts", j.tables.Verdicts, "merge_window_post_attempts", j.tables.Attempts,
		"/*check*/", " and check_name"+bind, "/*a.check*/", " and a.check_name"+bind, "/*h.check*/", " and h.check_name"+bind,
	).Replace(query), append(args, j.checkName)
}

func (j publicationJournal) exec(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, query string, args ...any) (pgconn.CommandTag, error) {
	query, args = j.bind(query, args)
	return q.Exec(ctx, query, args...)
}

func (j publicationJournal) query(ctx context.Context, q store.Queryer, query string, args ...any) (pgx.Rows, error) {
	query, args = j.bind(query, args)
	return q.Query(ctx, query, args...)
}

func (j publicationJournal) storeVerdict(ctx context.Context, tx pgx.Tx, repo, head string, row verdictRow) error {
	if j.named() {
		_, err := tx.Exec(ctx, `insert into check_run_verdicts
			(repo,head_sha,check_name,check_run_id,conclusion,title,summary_sha256,posted_at,confirmed,decision_revision,app_id)
			values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
			on conflict (repo,head_sha,check_name) do update set check_run_id=excluded.check_run_id, conclusion=excluded.conclusion,
				title=excluded.title, summary_sha256=excluded.summary_sha256, posted_at=excluded.posted_at, confirmed=excluded.confirmed,
				decision_revision=excluded.decision_revision, app_id=excluded.app_id`,
			repo, head, j.checkName, row.id, row.conclusion, row.title, row.summary, row.postedAt, row.confirmed, row.revision, row.appID)
		return err
	}
	_, err := tx.Exec(ctx, `insert into merge_window_verdicts (repo,head_sha,check_run_id,conclusion,title,summary_sha256,posted_at,confirmed)
		values ($1,$2,$3,$4,$5,$6,$7,$8)
		on conflict (repo,head_sha) do update set check_run_id=excluded.check_run_id, conclusion=excluded.conclusion,
			title=excluded.title, summary_sha256=excluded.summary_sha256, posted_at=excluded.posted_at, confirmed=excluded.confirmed`,
		repo, head, row.id, row.conclusion, row.title, row.summary, row.postedAt, row.confirmed)
	return err
}

func (j publicationJournal) readNamedVerdicts(ctx context.Context, lease *pgxpool.Conn, repo string, appID int64, heads []string) (map[string]verdictRow, error) {
	rows, err := lease.Query(ctx, `select v.head_sha, v.check_run_id, v.conclusion, v.title, v.summary_sha256,
		v.confirmed and not exists (select 1 from check_run_post_attempts a
			where a.repo=v.repo and a.head_sha=v.head_sha and a.check_name=v.check_name and a.unresolved and a.creates_run
				and a.received_run_id>v.check_run_id), v.posted_at, v.decision_revision
		from check_run_verdicts v where v.repo=$1 and v.check_name=$2 and v.app_id=$3 and v.head_sha=any($4::text[])`, repo, j.checkName, appID, heads)
	if err != nil {
		return nil, err
	}
	byHead := map[string]verdictRow{}
	var head string
	row := verdictRow{appID: appID}
	_, err = pgx.ForEachRow(rows, []any{&head, &row.id, &row.conclusion, &row.title, &row.summary, &row.confirmed, &row.postedAt, &row.revision}, func() error {
		byHead[head] = row
		return nil
	})
	return byHead, err
}
