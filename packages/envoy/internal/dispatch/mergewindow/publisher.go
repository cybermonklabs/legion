package mergewindow

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/checknames"
)

type publicationJournal struct {
	checkName string
	logPrefix string

	createsTakeHalf  bool
	everyWriteHolds  bool
	createsUnconfirm bool
	wakes            bool
}

var windowJournal = publicationJournal{checkName: checknames.MergeWindowCheck, logPrefix: "dispatch: merge window:",
	createsUnconfirm: true, wakes: true}

func inTurn(condition string) string {
	return `id = any((select check_run_attempts_in_turn(array(select a.id from check_run_post_attempts a where ` + condition +
		`)))::bigint[]) and (` + condition + `)`
}

func (j publicationJournal) window() bool { return j.checkName == checknames.MergeWindowCheck }

func (j publicationJournal) storeVerdict(ctx context.Context, tx pgx.Tx, repo, head string, row verdictRow) error {
	_, err := tx.Exec(ctx, `insert into check_run_verdicts
		(repo,head_sha,check_name,check_run_id,conclusion,title,summary_sha256,posted_at,confirmed,decision_revision,app_id)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		on conflict (repo,head_sha,check_name) do update set check_run_id=excluded.check_run_id, conclusion=excluded.conclusion,
			title=excluded.title, summary_sha256=excluded.summary_sha256, posted_at=excluded.posted_at, confirmed=excluded.confirmed,
			decision_revision=excluded.decision_revision, app_id=excluded.app_id`,
		repo, head, j.checkName, row.id, row.conclusion, row.title, row.summary, row.postedAt, row.confirmed, row.revision, row.appID)
	return err
}

func (j publicationJournal) readVerdicts(ctx context.Context, lease *pgxpool.Conn, repo string, appID int64, heads []string) (map[string]verdictRow, error) {
	rows, err := lease.Query(ctx, `select v.head_sha, v.check_run_id, v.conclusion, v.title, v.summary_sha256,
		v.confirmed and not exists (select 1 from check_run_post_attempts a
			where a.repo=v.repo and a.head_sha=v.head_sha and a.check_name=v.check_name and a.unresolved and a.creates_run
				and a.received_run_id>v.check_run_id), v.posted_at, v.decision_revision
		from check_run_verdicts v where v.repo=$1 and v.check_name=$2 and ($3::bigint=0 or v.app_id in ($3,0))
			and ($4::text[] is null or v.head_sha=any($4))`, repo, j.checkName, appID, heads)
	if err != nil {
		return nil, err
	}
	byHead := map[string]verdictRow{}
	var head string
	var row verdictRow
	_, err = pgx.ForEachRow(rows, []any{&head, &row.id, &row.conclusion, &row.title, &row.summary, &row.confirmed, &row.postedAt, &row.revision}, func() error {
		byHead[head] = row
		return nil
	})
	return byHead, err
}
