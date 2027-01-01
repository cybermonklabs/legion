package codegraphsched

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/buildersettings"
)

type Admin struct {
	db           DB
	tx           pgx.Tx
	now          func() time.Time
	buildProfile func(repositoryID int64, engineHash string) error
}

func NewAdmin(db DB, now func() time.Time) *Admin {
	return &Admin{db: db, now: clockOrWall(now)}
}

// NewAdminTx joins the caller's transaction so that a keyed write commits with its own receipt.
func NewAdminTx(tx pgx.Tx, now func() time.Time) *Admin {
	return &Admin{tx: tx, now: clockOrWall(now)}
}

// WithBuildProfileCheck checks new build pairings under the same lock that enrolls them.
func (a *Admin) WithBuildProfileCheck(check func(int64, string) error) *Admin {
	a.buildProfile = check
	return a
}

func clockOrWall(now func() time.Time) func() time.Time {
	if now == nil {
		return time.Now
	}
	return now
}

func (a *Admin) reader() queries {
	if a.tx != nil {
		return a.tx
	}
	return a.db
}

func (a *Admin) write(ctx context.Context, test bool, change func(pgx.Tx) error) error {
	if a.tx != nil {
		if err := lockTenant(ctx, a.tx, test); err != nil {
			return err
		}
		return change(a.tx)
	}
	return writeTenant(ctx, a.db, test, change)
}

func lockTenant(ctx context.Context, tx pgx.Tx, test bool) error {
	_, err := tx.Exec(ctx, `select revision from codegraph_lists where test = $1 for update`, test)
	return err
}

func writeTenant(ctx context.Context, db DB, test bool, change func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, test); err != nil {
			return err
		}
		return change(tx)
	})
}

var (
	repoPattern    = regexp.MustCompile(`^github\.com/[a-z0-9][a-z0-9-]{0,38}/[a-z0-9_.-]{1,100}$`)
	hashPattern    = buildersettings.EngineHashPattern
	commitPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	idPattern      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	releasePattern = regexp.MustCompile(`^v[0-9][A-Za-z0-9._-]{0,127}$`)
)

func githubRepo(repo string) (string, error) {
	repo = strings.ToLower(repo)
	if strings.Count(repo, "/") == 1 {
		repo = "github.com/" + repo
	}
	if !repoPattern.MatchString(repo) || strings.Contains(repo, "/..") || strings.HasSuffix(repo, "/.") {
		return "", fmt.Errorf("%w: expected a GitHub repository", ErrInvalid)
	}
	return repo, nil
}

func literalBranch(branch string) bool {
	if branch == "" || len(branch) > 1024 || branch == "@" || strings.HasPrefix(branch, "refs/") || strings.HasPrefix(branch, "-") ||
		strings.HasSuffix(branch, ".") || strings.Contains(branch, "..") || strings.Contains(branch, "@{") ||
		strings.ContainsAny(branch, " ~^:?*[\\") || strings.IndexFunc(branch, func(r rune) bool { return r <= 32 || r == 127 }) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(branch, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func (a *Admin) AddSource(ctx context.Context, source Source) error {
	repo, err := githubRepo(source.Repo)
	if err != nil {
		return err
	}
	if source.RepositoryID <= 0 {
		return fmt.Errorf("%w: expected a positive GitHub repository ID", ErrInvalid)
	}
	if source.AuthorizationOnly && !source.Test {
		return fmt.Errorf("%w: authorization-only sources require the test scope", ErrInvalid)
	}
	if (!source.AuthorizationOnly || source.DefaultBranch != "") && !literalBranch(source.DefaultBranch) {
		return fmt.Errorf("%w: expected a literal branch name", ErrInvalid)
	}
	return a.write(ctx, source.Test, func(tx pgx.Tx) error {
		var conflict, renamed bool
		if err := tx.QueryRow(ctx, `select exists (
			select 1 from codegraph_sources where test = $1
			and ((enabled and repo = $2 and repository_id <> $3)
			     or (repository_id = $3 and authorization_only <> $4))
			), exists (
			select 1 from codegraph_sources where test = $1 and repository_id = $3 and repo <> $2
			)`, source.Test, repo, source.RepositoryID, source.AuthorizationOnly).Scan(&conflict, &renamed); err != nil {
			return err
		}
		if conflict {
			return ErrConflict
		}
		if !source.AuthorizationOnly {
			if err := a.requireSourceProfiles(ctx, tx, source); err != nil {
				return err
			}
		}
		changed, err := tx.Exec(ctx, `
			insert into codegraph_sources (test, repository_id, repo, default_branch, authorization_only) values ($1, $2, $3, $4, $5)
			on conflict (test, repository_id) do update set repo = excluded.repo, default_branch = excluded.default_branch, enabled = true
			where not codegraph_sources.enabled or codegraph_sources.repo <> excluded.repo
			    or codegraph_sources.default_branch <> excluded.default_branch`,
			source.Test, source.RepositoryID, repo, source.DefaultBranch, source.AuthorizationOnly)
		if err != nil || changed.RowsAffected() == 0 || source.AuthorizationOnly {
			return err
		}
		if _, err := tx.Exec(ctx, `update codegraph_chains c
			set due_version = c.due_version + 1,
			    indexes_initialized_at = case when $3 then (
				select min(a.finished_at)
				from codegraph_runs r join codegraph_attempts a using (run_id)
				where r.test = c.test and r.chain_id = c.chain_id and r.kind = 'initialize-index'
				  and r.request->'Source'->>'repo' = $4 and a.outcome = 'ok'
			    ) else c.indexes_initialized_at end
			where c.test = $1 and c.repository_id = $2`, source.Test, source.RepositoryID, renamed, repo); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into codegraph_chains (test, repository_id, engine_hash, next_gc_at)
			select $1, $2, hash, $3 from codegraph_engines
			where test = $1 and state <> 'retired' on conflict (test, repository_id, engine_hash) do nothing`, source.Test, source.RepositoryID, a.now().Add(gcInterval)); err != nil {
			return err
		}
		// A new or changed source is due at once and needs no push (ruling 213 item 5).
		if err := notifyDue(ctx, tx); err != nil {
			return err
		}
		return enqueueList(ctx, tx, source.Test, a.now())
	})
}

func (a *Admin) requireSourceProfiles(ctx context.Context, tx pgx.Tx, source Source) error {
	if a.buildProfile == nil {
		return nil
	}
	rows, err := tx.Query(ctx, `select hash from codegraph_engines where test = $1 and state <> 'retired' order by hash`, source.Test)
	if err != nil {
		return err
	}
	hashes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, hash := range hashes {
		if err := a.buildProfile(source.RepositoryID, hash); err != nil {
			return err
		}
	}
	return nil
}

func (a *Admin) RemoveSource(ctx context.Context, repo string, test bool) error {
	repo, err := githubRepo(repo)
	if err != nil {
		return err
	}
	return a.write(ctx, test, func(tx pgx.Tx) error {
		var authorizationOnly bool
		err := tx.QueryRow(ctx, `update codegraph_sources set enabled = false, fault = null
			where test = $1 and repo = $2 and enabled returning authorization_only`, test, repo).Scan(&authorizationOnly)
		if err != nil || authorizationOnly {
			return notFound(err)
		}
		return enqueueList(ctx, tx, test, a.now())
	})
}

func enqueueList(ctx context.Context, tx pgx.Tx, test bool, now time.Time) error {
	if _, err := tx.Exec(ctx, `update codegraph_lists set revision = revision + 1 where test = $1`, test); err != nil {
		return err
	}
	list, err := sources(ctx, tx, test)
	if err != nil {
		return err
	}
	request := JobRequest{Kind: KindList, Test: test, List: list}
	_, err = insertRun(ctx, tx, request, "list:"+strconv.FormatInt(list.Revision, 10), now)
	return err
}

func (a *Admin) ListSources(ctx context.Context, test bool) (SourceList, error) {
	return sources(ctx, a.reader(), test)
}

// LookupSource reads the enabled enrollment for an independently verified GitHub identity and scope.
func (a *Admin) LookupSource(ctx context.Context, repo string, repositoryID int64, test bool) (Source, error) {
	repo, err := githubRepo(repo)
	if err != nil {
		return Source{}, err
	}
	if repositoryID <= 0 {
		return Source{}, fmt.Errorf("%w: expected a positive GitHub repository ID", ErrInvalid)
	}
	source := Source{Repo: repo, RepositoryID: repositoryID, Test: test, Enabled: true}
	err = a.reader().QueryRow(ctx, `select default_branch, authorization_only
		from codegraph_sources where test = $1 and repository_id = $2 and repo = $3 and enabled`,
		test, repositoryID, repo).Scan(&source.DefaultBranch, &source.AuthorizationOnly)
	if err != nil {
		return Source{}, notFound(err)
	}
	return source, nil
}

func sources(ctx context.Context, db queries, test bool) (SourceList, error) {
	rows, err := db.Query(ctx, `
		select l.revision, s.repo, s.repository_id, s.default_branch
		from codegraph_lists l left join codegraph_sources s on s.test = l.test and s.enabled and not s.authorization_only
		where l.test = $1 order by s.repo`, test)
	list := SourceList{Sources: []Source{}}
	if err != nil {
		return list, err
	}
	defer rows.Close()
	for rows.Next() {
		var repo, branch *string
		var repositoryID *int64
		if err := rows.Scan(&list.Revision, &repo, &repositoryID, &branch); err != nil {
			return list, err
		}
		if repo != nil {
			list.Sources = append(list.Sources, Source{Repo: *repo, RepositoryID: *repositoryID, DefaultBranch: *branch, Test: test, Enabled: true})
		}
	}
	return list, rows.Err()
}

// DueChannel is the database notification that wakes the codegraph-bases role. Each write that
// marks a chain due sends it in the same transaction, so the role reads the mark once it commits
// and a rolled-back mark wakes nothing.
const DueChannel = "dispatch_codegraph_due"

// notifyDue wakes the role when the transaction commits.
func notifyDue(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select pg_notify($1, '')`, DueChannel)
	return err
}

// Push is one push event of a branch, as GitHub's own envelope names it: the repository's name
// and immutable ID, the branch without `refs/heads/`, the before and after commits, and GitHub's
// push time (`repository.pushed_at`).
type Push struct {
	Repo         string
	Branch       string
	RepositoryID int64
	Before       string
	After        string
	PushedAt     time.Time
}

const zeroCommit = "0000000000000000000000000000000000000000"

// Pushed is the CodeGraph hand-off of a push event. In one transaction it marks each chain of the
// source whose default branch the push moved due, records the event's after commit and push time
// on the source, and wakes the role (DueChannel). The event is a wake-up, not a build target: a
// run's target is the tip that its first attempt's fetch finds, and the recorded push serves lag
// and alerts only (ruling 213). An event replaces the recorded push only at a later push time, or
// at an equal push time when its before commit is the recorded commit, so a redelivery or an event
// out of order marks the chains due again and changes nothing else. An event without a full after
// commit and push time, such as a deletion of the branch, marks the chains due and records nothing.
// The immutable repository ID names the source, so a push that GitHub sends under a renamed
// repository's new name marks its chains as before: a rename changes no chain.
func (a *Admin) Pushed(ctx context.Context, push Push) (int64, error) {
	if _, err := githubRepo(push.Repo); err != nil || !literalBranch(push.Branch) || push.RepositoryID <= 0 {
		return 0, nil
	}
	recordable := commitPattern.MatchString(push.After) && push.After != zeroCommit && !push.PushedAt.IsZero()
	var count int64
	mark := func(tx pgx.Tx) error {
		for _, test := range [...]bool{false, true} {
			if err := lockTenant(ctx, tx, test); err != nil {
				return err
			}
		}
		result, err := tx.Exec(ctx, `
			update codegraph_chains c set due_version = c.due_version + 1
			from codegraph_sources s, codegraph_engines e
			where (c.test, c.repository_id) = (s.test, s.repository_id) and (c.test, c.engine_hash) = (e.test, e.hash)
			and s.default_branch = $1 and s.repository_id = $2 and s.enabled and not s.authorization_only
			and e.state in ('active', 'preparing')`, push.Branch, push.RepositoryID)
		if err != nil {
			return err
		}
		count = result.RowsAffected()
		if recordable {
			if _, err := tx.Exec(ctx, `
				update codegraph_sources s set pushed_commit = $3, pushed_at = $4
				where s.default_branch = $1 and s.repository_id = $2 and s.enabled and not s.authorization_only
				and (s.pushed_at is null or s.pushed_at < $4 or (s.pushed_at = $4 and s.pushed_commit = $5))`,
				push.Branch, push.RepositoryID, push.After, push.PushedAt, push.Before); err != nil {
				return err
			}
		}
		if count == 0 {
			return nil
		}
		return notifyDue(ctx, tx)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if a.tx != nil {
		err := mark(a.tx)
		return count, err
	}
	err := pgx.BeginTxFunc(ctx, a.db, pgx.TxOptions{}, mark)
	return count, err
}

// MarkDue is the hand-off of a push event that names no commits or push time.
func (a *Admin) MarkDue(ctx context.Context, repo, branch string, repositoryID int64) (int64, error) {
	return a.Pushed(ctx, Push{Repo: repo, Branch: branch, RepositoryID: repositoryID})
}

func (a *Admin) SetFault(ctx context.Context, repo string, fault Fault) error {
	repo, err := githubRepo(repo)
	if err != nil {
		return err
	}
	if fault.Until != nil || fault.Bucket != "" && fault.Bucket != "us-west1" && fault.Bucket != "us-central1" {
		return fmt.Errorf("%w: invalid fault bucket or deadline", ErrInvalid)
	}
	valid := false
	switch fault.Kind {
	case "invariant":
		valid = fault.Bucket == "" && fault.Seconds == 0
	case "fail-upload":
		valid = fault.Bucket != "" && fault.Seconds == 0
	case "hold-publish":
		valid = fault.Seconds > 0 && fault.Seconds <= 1800
	case "hold-publish-until":
		valid = fault.Bucket == "" && fault.Seconds > 0 && int64(fault.Seconds) <= int64((1<<63-1)/time.Second)
		if valid {
			until := a.now().Add(time.Duration(fault.Seconds) * time.Second).UTC()
			fault.Until = &until
		}
	}
	if !valid {
		return fmt.Errorf("%w: invalid fault kind, bucket or duration", ErrInvalid)
	}
	return a.write(ctx, true, func(tx pgx.Tx) error {
		changed, err := tx.Exec(ctx, `update codegraph_sources set fault = $2 where test and enabled and not authorization_only and repo = $1`, repo, fault)
		if err == nil && changed.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func (a *Admin) AddEngine(ctx context.Context, engine Engine) error {
	if !hashPattern.MatchString(engine.Hash) || !hashPattern.MatchString(engine.ArchiveSHA256) || !releasePattern.MatchString(engine.Release) ||
		!json.Valid(engine.JSON) || !strings.HasPrefix(strings.TrimSpace(string(engine.JSON)), "{") {
		return fmt.Errorf("%w: expected engine hash, release, archive digest and JSON object", ErrInvalid)
	}
	for name := range engine.Settings {
		if err := codegraphbases.CheckEngineSetting(name); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	if engine.Settings == nil {
		engine.Settings = map[string]string{}
	}
	return a.write(ctx, engine.Test, func(tx pgx.Tx) error {
		if err := a.requireEngineProfiles(ctx, tx, engine.Hash, engine.Test); err != nil {
			return err
		}
		changed, err := tx.Exec(ctx, `
			insert into codegraph_engines (test, hash, release, archive_sha256, engine_json, settings, state)
			values ($1, $2, $3, $4, $5, $6, 'preparing')
			on conflict (test, hash) do update set release = excluded.release,
			archive_sha256 = excluded.archive_sha256, engine_json = excluded.engine_json, settings = excluded.settings
			where codegraph_engines.state = 'broken'`, engine.Test, engine.Hash, engine.Release, engine.ArchiveSHA256, string(engine.JSON), engine.Settings)
		if err != nil {
			return err
		}
		if changed.RowsAffected() == 0 {
			return ErrConflict
		}
		_, err = tx.Exec(ctx, `
			insert into codegraph_chains (test, repository_id, engine_hash, next_gc_at)
			select $1, repository_id, $2, $3 from codegraph_sources where test = $1 and enabled and not authorization_only
			on conflict (test, repository_id, engine_hash) do nothing`, engine.Test, engine.Hash, a.now().Add(gcInterval))
		return err
	})
}

func (a *Admin) requireEngineProfiles(ctx context.Context, tx pgx.Tx, hash string, test bool) error {
	if a.buildProfile == nil {
		return nil
	}
	rows, err := tx.Query(ctx, `select repository_id from codegraph_sources where test = $1 and enabled and not authorization_only order by repository_id`, test)
	if err != nil {
		return err
	}
	repositories, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, repositoryID := range repositories {
		if err := a.buildProfile(repositoryID, hash); err != nil {
			return err
		}
	}
	return nil
}

func (a *Admin) ListEngines(ctx context.Context, test bool) ([]Engine, error) {
	rows, err := a.reader().Query(ctx, `select hash, release, archive_sha256, engine_json, settings, test, state, version, activated_at, retire_at from codegraph_engines where test = $1 order by hash`, test)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	engines := []Engine{}
	for rows.Next() {
		var e Engine
		var raw string
		if err := rows.Scan(&e.Hash, &e.Release, &e.ArchiveSHA256, &raw, &e.Settings, &e.Test, &e.State, &e.Version, &e.ActivatedAt, &e.RetireAt); err != nil {
			return nil, err
		}
		e.JSON = json.RawMessage(raw)
		engines = append(engines, e)
	}
	return engines, rows.Err()
}

func (a *Admin) ActivateEngine(ctx context.Context, hash string, test bool) error {
	return a.changeEngine(ctx, hash, test, func(tx pgx.Tx, state EngineState) error {
		if state == Active {
			return nil
		}
		if state != Preparing {
			return ErrConflict
		}
		if err := a.requireEngineProfiles(ctx, tx, hash, test); err != nil {
			return err
		}
		now := a.now()
		if _, err := tx.Exec(ctx, `update codegraph_engines set state = 'active', activated_at = $3, retire_at = null where test = $1 and hash = $2`, test, hash, now); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			update codegraph_engines set retire_at = $3
			where test = $1 and hash <> $2 and state in ('active','broken') and activated_at is not null and retire_at is null`, test, hash, now.Add(retireAfter))
		return err
	})
}

func (a *Admin) RetryEngine(ctx context.Context, hash string, test bool) error {
	return a.changeEngine(ctx, hash, test, func(tx pgx.Tx, state EngineState) error {
		if state != Broken {
			return ErrConflict
		}
		if err := a.requireEngineProfiles(ctx, tx, hash, test); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update codegraph_engines set state = case when activated_at is null then 'preparing' else 'active' end, version = version + 1
			where test = $1 and hash = $2`, test, hash); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update codegraph_chains set due_version = due_version + 1 where test = $1 and engine_hash = $2`, test, hash)
		return err
	})
}

func (a *Admin) RetireEngine(ctx context.Context, hash string, test bool) error {
	return a.changeEngine(ctx, hash, test, func(tx pgx.Tx, _ EngineState) error {
		_, err := tx.Exec(ctx, `update codegraph_engines set state = 'retired' where test = $1 and hash = $2`, test, hash)
		return err
	})
}

func (a *Admin) changeEngine(ctx context.Context, hash string, test bool, change func(pgx.Tx, EngineState) error) error {
	if !hashPattern.MatchString(hash) {
		return fmt.Errorf("%w: expected engine hash", ErrInvalid)
	}
	return a.write(ctx, test, func(tx pgx.Tx) error {
		var state EngineState
		if err := tx.QueryRow(ctx, `select state from codegraph_engines where test = $1 and hash = $2`, test, hash).Scan(&state); err != nil {
			return notFound(err)
		}
		return change(tx, state)
	})
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (a *Admin) Withdraw(ctx context.Context, generation string, test bool) error {
	generation = strings.ToLower(generation)
	if !idPattern.MatchString(generation) {
		return fmt.Errorf("%w: expected generation UUID", ErrInvalid)
	}
	return a.write(ctx, test, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into codegraph_withdrawals (test, generation, requested_at) values ($1, $2, $3) on conflict do nothing`, test, generation, a.now())
		return err
	})
}

func (a *Admin) EnqueueFetchProbe(ctx context.Context, repo, worker string) (string, error) {
	repo, err := githubRepo(repo)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(worker) == "" || len(worker) > 255 || strings.ContainsRune(worker, 0) {
		return "", fmt.Errorf("%w: expected a worker name", ErrInvalid)
	}
	var name string
	err = a.write(ctx, true, func(tx pgx.Tx) error {
		chain, err := readChain(tx.QueryRow(ctx, selectChains+`
			where c.test and s.enabled and not s.authorization_only and s.repo = $1 and e.state in ('active','preparing')
			order by (e.state = 'active') desc, e.hash
			limit 1`, repo))
		if err != nil {
			return notFound(err)
		}
		request := chain.request(KindFetchProbe)
		request.Worker = worker
		key := "fetch-probe:" + strconv.FormatInt(chain.Source.RepositoryID, 10) + ":" + repo + ":" + worker
		err = tx.QueryRow(ctx, `
			select a.job_name from codegraph_runs r join codegraph_attempts a using (run_id)
			where r.test and r.work_key = $1 and r.state = 'open'`, key).Scan(&name)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		now := a.now()
		run, err := insertRun(ctx, tx, request, key, now)
		if err != nil {
			return err
		}
		attempt, err := insertAttempt(ctx, tx, run, 1, "", now)
		name = attempt.request.Name
		return err
	})
	if err != nil {
		return "", err
	}
	return name, nil
}

// FetchProbe reads the receipt and result for a scheduler-managed test probe.
func (a *Admin) FetchProbe(ctx context.Context, job string) (ProbeStatus, error) {
	var status ProbeStatus
	err := a.reader().QueryRow(ctx, `
		select a.job_name, r.state, r.outcome, a.result
		from codegraph_runs r join codegraph_attempts a using (run_id)
		where r.test and r.kind = 'fetch-probe' and a.job_name = $1`, job).
		Scan(&status.Job, &status.State, &status.Outcome, &status.Result)
	return status, notFound(err)
}
