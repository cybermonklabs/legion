package delivery

// The merge window's rules observation (merge_window_rules_observations, mergewindow's rules.go;
// dispatch://INFRA-7889): one row per repository named to the window. The reconcile writes the
// rules half at each rules read of a repository (recordRules); the evaluator writes the writer half
// at each pass (mergewindow.Evaluator); WindowRulesSource answers the row to the API's check of a
// merge_after write and to the evaluator's Load, and GET /api/v1/merge-window/rules reads the rows
// and the window trunks itself (ReadWindowRules, ReadWindowTrunks).

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// branchRules is what a read of a branch's rules answers: the names they require (required, each
// required_status_checks context and each code_scanning rule's tools), whether a
// required_status_checks rule requires the merge-window check (windowRequired), and the App each
// such entry binds it to, in rule order, the entries that bind none left out (windowApps).
type branchRules struct {
	required       []string
	windowRequired bool
	windowApps     []int64
}

// addStatusCheck notes one required_status_checks entry of a rules read (readRules): the context
// it requires (check) and the App it binds that context to (integration_id), 0 where it names
// none, which GitHub's schema allows. Only an entry that requires the merge-window check changes b.
func (b *branchRules) addStatusCheck(check string, integrationID int64) {
	if check != mergewindow.CheckRunName {
		return
	}
	b.windowRequired = true
	if integrationID != 0 {
		b.windowApps = append(b.windowApps, integrationID)
	}
}

// recordRulesStatement writes a repository's rules half: $1 the repository, $2 the trunk read, $3
// whether the read answered, $4 what it met where it did not, $5 whether merge-window is required,
// $6 the Apps the rules bind it to, in rule order, and $7 the read's time. Of several Apps it keeps
// the writer's where one is the writer's (writer_app_id, the evaluator's half), else the first, else
// 0 (mergewindow.RulesObservation.IntegrationID). Where the facts the window judges change, it
// notifies $8, mergewindow.MergeWindowChannel, naming the repository, so the evaluator judges the
// window's coverage again at once; a read that confirms them changes only observed_at and wakes
// nothing. The prior row is read in the statement's own snapshot, before its write.
const recordRulesStatement = `
	with prior as (
		select trunk, known, unread, required_check, integration_id
		from merge_window_rules_observations where repo = $1
	), written as (
		insert into merge_window_rules_observations as o (repo, trunk, known, unread, required_check, integration_id, observed_at)
		values ($1, $2, $3, $4, $5, coalesce(($6::bigint[])[1], 0), $7)
		on conflict (repo) do update set trunk = excluded.trunk, known = excluded.known, unread = excluded.unread,
			required_check = excluded.required_check,
			integration_id = case when o.writer_app_id = any($6::bigint[]) then o.writer_app_id else excluded.integration_id end,
			observed_at = excluded.observed_at
		returning trunk, known, unread, required_check, integration_id
	)
	select pg_notify($8, $1) from written w
	where not exists (select 1 from prior p
		where (p.trunk, p.known, p.unread, p.required_check, p.integration_id) = (w.trunk, w.known, w.unread, w.required_check, w.integration_id))`

// recordRules writes repo's rules half after its rules read of branch, made at readAt: what rules
// holds where readErr is nil, and otherwise the repository unread, naming readErr, with none of
// the facts, so no older fact stays current. It writes on a context of its own, as
// markReviewsUnread does, so a read its pass's deadline cut short is still recorded unread.
func (r *WindowReconcile) recordRules(ctx context.Context, repo windowRepo, branch string, rules branchRules, readAt time.Time, readErr error) error {
	known, unread := readErr == nil, ""
	if readErr != nil {
		rules, unread = branchRules{}, readErr.Error()
	}
	apps := rules.windowApps
	if apps == nil {
		apps = []int64{}
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err := r.pool.Exec(writeCtx, recordRulesStatement, repo.full, "refs/heads/"+branch, known, unread, rules.windowRequired, apps, readAt,
		mergewindow.MergeWindowChannel)
	return err
}

// WindowRules is one repository's row of merge_window_rules_observations as stored: the rules
// half the reconcile writes at each rules read (Trunk, Known, Unread, RequiredCheck,
// IntegrationID, ObservedAt, nil before the first read) and the writer half the evaluator writes at
// each pass (WriterAppID, WriterRevision, WriterSeenAt, nil before the first pass).
type WindowRules struct {
	Repo           string     `json:"repo"`
	Trunk          string     `json:"trunk"`
	Known          bool       `json:"known"`
	Unread         string     `json:"unread"`
	RequiredCheck  bool       `json:"required_check"`
	IntegrationID  int64      `json:"integration_id"`
	ObservedAt     *time.Time `json:"observed_at"`
	WriterAppID    int64      `json:"writer_app_id"`
	WriterRevision string     `json:"writer_revision"`
	WriterSeenAt   *time.Time `json:"writer_seen_at"`
}

// Observation is w as the window judges it at now: its facts, with WriterRevision "" where the
// writer half is absent or older than mergewindow.CoverageFresh, so mergewindow.CoverageOf answers
// no_writer for a writer that no longer runs. A row with no writer half has WriterAppID 0, which
// CoverageOf answers wrong_app, as it tests the App before the build.
func (w WindowRules) Observation(now time.Time) mergewindow.RulesObservation {
	observation := mergewindow.RulesObservation{
		Repo: w.Repo, Trunk: w.Trunk, Known: w.Known, Unread: w.Unread, RequiredCheck: w.RequiredCheck,
		IntegrationID: w.IntegrationID, WriterAppID: w.WriterAppID,
	}
	if w.ObservedAt != nil {
		observation.ObservedAt = *w.ObservedAt
	}
	if w.WriterSeenAt != nil && now.Sub(*w.WriterSeenAt) <= mergewindow.CoverageFresh {
		observation.WriterRevision = w.WriterRevision
	}
	return observation
}

// ReadWindowRules reads the row of each of repos that has one, by repository.
func ReadWindowRules(ctx context.Context, q refs.Queryer, repos []string) (map[string]WindowRules, error) {
	rows, err := q.Query(ctx, `
		select repo, trunk, known, unread, required_check, integration_id, observed_at,
			writer_app_id, writer_revision, writer_seen_at
		from merge_window_rules_observations where repo = any($1::text[])`, repos)
	if err != nil {
		return nil, err
	}
	read := make(map[string]WindowRules, len(repos))
	var row WindowRules
	if _, err := pgx.ForEachRow(rows, []any{&row.Repo, &row.Trunk, &row.Known, &row.Unread, &row.RequiredCheck, &row.IntegrationID,
		&row.ObservedAt, &row.WriterAppID, &row.WriterRevision, &row.WriterSeenAt}, func() error {
		read[row.Repo] = row
		return nil
	}); err != nil {
		return nil, err
	}
	return read, nil
}

// ReadWindowTrunks reads the window trunk of each of repos the window has read whole, in one
// statement, by repository: "refs/heads/" and the default branch its last complete read recorded
// (merge_window_repositories). A repository the window never read whole has none.
func ReadWindowTrunks(ctx context.Context, q refs.Queryer, repos []string) (map[string]string, error) {
	rows, err := q.Query(ctx, `select repo, 'refs/heads/' || default_branch from merge_window_repositories where repo = any($1::text[])`, repos)
	if err != nil {
		return nil, err
	}
	read := make(map[string]string, len(repos))
	var repo, trunk string
	if _, err := pgx.ForEachRow(rows, []any{&repo, &trunk}, func() error {
		read[repo] = trunk
		return nil
	}); err != nil {
		return nil, err
	}
	return read, nil
}

// WindowRulesSource answers the merge window's rules observation of a repository
// (mergewindow.RulesSource: its row of merge_window_rules_observations, as WindowRules.Observation
// judges it at the source's now) and its window trunk (mergewindow.TrunkSource: "refs/heads/" and
// the default branch the window's last complete read recorded in merge_window_repositories). A
// repository with no row answers the zero observation, and one the window never read whole the
// empty trunk, which mergewindow.CoverageOf judges unread or wrong_trunk.
type WindowRulesSource struct {
	q   refs.Queryer
	now func() time.Time
}

var (
	_ mergewindow.RulesSource = (*WindowRulesSource)(nil)
	_ mergewindow.TrunkSource = (*WindowRulesSource)(nil)
)

// NewWindowRulesSource is the source over q, judging the writer half's age at now's time
// (time.Now where nil).
func NewWindowRulesSource(q refs.Queryer, now func() time.Time) *WindowRulesSource {
	if now == nil {
		now = time.Now
	}
	return &WindowRulesSource{q: q, now: now}
}

// On is s reading through q with s's clock: a caller inside one of the pool's transactions, as an
// API write's check of a merge order is, reads in that transaction, since the pool refuses it a
// second connection while it holds one (store.ErrNestedAcquire).
func (s *WindowRulesSource) On(q refs.Queryer) *WindowRulesSource {
	return &WindowRulesSource{q: q, now: s.now}
}

// Rules answers repo's observation; an error is a read that failed.
func (s *WindowRulesSource) Rules(ctx context.Context, repo string) (mergewindow.RulesObservation, error) {
	read, err := ReadWindowRules(ctx, s.q, []string{repo})
	if err != nil {
		return mergewindow.RulesObservation{}, err
	}
	row, ok := read[repo]
	if !ok {
		return mergewindow.RulesObservation{}, nil
	}
	return row.Observation(s.now()), nil
}

// Trunk answers repo's window trunk (ReadWindowTrunks), "" where the window has not read it; an
// error is a read that failed.
func (s *WindowRulesSource) Trunk(ctx context.Context, repo string) (string, error) {
	read, err := ReadWindowTrunks(ctx, s.q, []string{repo})
	if err != nil {
		return "", err
	}
	return read[repo], nil
}
