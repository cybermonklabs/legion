package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/poolguard"
)

// RepositoryRekeysChannel is the LISTEN channel triggered when repo_projects changes owe batched rekey work.
const RepositoryRekeysChannel = "dispatch_repository_rekeys"

// ErrRepositoryOwnerPrivate refuses moving or clearing a repository owned by a private project.
var ErrRepositoryOwnerPrivate = errors.New("a private project keeps its repository owner")

// ErrRepositoryProjectNotFound is an ownership operation naming no project.
var ErrRepositoryProjectNotFound = errors.New("repository owner project not found")

// ErrRepositoryRekeysPending refuses completing a privacy switch before every owned repository's rekey batches commit.
var ErrRepositoryRekeysPending = errors.New("repository key propagation is incomplete")

// ErrRepositoryOwnershipCaseCollision refuses legacy mappings whose names collide without case.
var ErrRepositoryOwnershipCaseCollision = errors.New("repository ownership names collide without case")

var (
	repositoryOwnerPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}$`)
	repositoryNamePattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

// NormalizeRepository validates a GitHub repository and returns its lowercase owner/name without a trailing .git.
func NormalizeRepository(repository string) (string, error) {
	trimmed := strings.TrimSpace(repository)
	owner, name, ok := strings.Cut(trimmed, "/")
	if !ok || strings.Contains(name, "/") {
		return "", fmt.Errorf("repository %q must be owner/name", repository)
	}
	owner = strings.ToLower(owner)
	name = strings.ToLower(name)
	if !repositoryOwnerPattern.MatchString(owner) || !repositoryNamePattern.MatchString(name) || name == "." || name == ".." {
		return "", fmt.Errorf("repository %q must be owner/name", repository)
	}
	name = strings.TrimSuffix(name, ".git")
	withoutGit := strings.TrimSuffix(name, ".git")
	if !repositoryNamePattern.MatchString(name) || name == "." || name == ".." || withoutGit == "" || withoutGit == "." || withoutGit == ".." {
		return "", fmt.Errorf("repository %q must be owner/name", repository)
	}
	return owner + "/" + name, nil
}

// RepositoryOwner reads a repository's owner through the system store, including owners hidden from a request viewer.
func (s *Store) RepositoryOwner(ctx context.Context, repository string) (string, error) {
	repository, err := NormalizeRepository(repository)
	if err != nil {
		return "", err
	}
	var project string
	err = s.Pool.QueryRow(ctx, `select project from repo_projects where repo = $1`, repository).Scan(&project)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return project, err
}

// RepositoryOwnership records one repository used by a project and the owner the operator checks before turning it private.
type RepositoryOwnership struct {
	Repository string `json:"repository"`
	Project    string `json:"project"`
	Owned      bool   `json:"owned"`
}

// CheckRepositoryOwners lists every repository the project works in, including its default, issues, pull requests and sources.
func (s *Store) CheckRepositoryOwners(ctx context.Context, project string) ([]RepositoryOwnership, error) {
	var exists bool
	if err := s.Pool.QueryRow(ctx, `select exists (select from projects where key = $1)`, project).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrRepositoryProjectNotFound
	}
	rows, err := s.Pool.Query(ctx, `
		select source.repo, coalesce(owner.project, ''), coalesce(owner.project = $1, false)
		from repository_project_repositories($1) source
		left join repo_projects owner on owner.repo = source.repo
		order by source.repo`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[RepositoryOwnership])
}

// SetRepositoryOwner assigns or clears a repository's owner and propagates its new key in committed batches.
func (s *Store) SetRepositoryOwner(ctx context.Context, repository, project string, actor []byte) error {
	repository, err := NormalizeRepository(repository)
	if err != nil {
		return err
	}
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('repository-owner:' || $1, 0))`, repository); err != nil {
		return err
	}
	var current string
	if err := tx.QueryRow(ctx, `select project from repo_projects where repo = $1 for update`, repository).Scan(&current); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if current != "" && current != project {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared(hashtextextended('repository-privacy:' || $1, 0))`, current); err != nil {
			return err
		}
		var private bool
		if err := tx.QueryRow(ctx, `select visibility = 'private' from projects where key = $1`, current).Scan(&private); err != nil {
			return err
		}
		if private {
			return ErrRepositoryOwnerPrivate
		}
	}
	if project == "" {
		if _, err := tx.Exec(ctx, `delete from repo_projects where repo = $1`, repository); err != nil {
			if pgErr := ReadSQLState(err).PgError(); pgErr != nil && pgErr.ConstraintName == "repository_owner_private" {
				return ErrRepositoryOwnerPrivate
			}
			return err
		}
		if _, err := tx.Exec(ctx, `insert into repository_owner_clears (repo) values ($1) on conflict do nothing`, repository); err != nil {
			return err
		}
	} else {
		var exists bool
		if err := tx.QueryRow(ctx, `select exists (select from projects where key = $1)`, project).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrRepositoryProjectNotFound
		}
		if _, err := tx.Exec(ctx, `delete from repository_owner_clears where repo = $1`, repository); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into repo_projects (repo, project, created_by, inferred_owner)
			values ($1, $2, $3::jsonb, false)
			on conflict (repo) do update set project = excluded.project, inferred_owner = false,
				is_default = case when repo_projects.project = excluded.project then repo_projects.is_default else false end`, repository, project, actor); err != nil {
			if pgErr := ReadSQLState(err).PgError(); pgErr != nil && pgErr.ConstraintName == "repository_owner_private" {
				return ErrRepositoryOwnerPrivate
			}
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return s.DrainRepositoryRekey(ctx, repository)
}

// FillRepositoryOwners infers each default repository's sole or single private owner and drains queued rekey work.
func (s *Store) FillRepositoryOwners(ctx context.Context) error {
	if err := s.normalizeRepositoryOwners(ctx); err != nil {
		return err
	}
	rows, err := s.Pool.Query(ctx, `select repo from (
		select lower(default_repo) as repo from projects where default_repo is not null
		union select repo from repo_projects where inferred_owner
	) repositories order by repo`)
	if err != nil {
		return err
	}
	repositories, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, repository := range repositories {
		if _, err := s.Pool.Exec(ctx, `select repository_infer_owner($1, null, false)`, repository); err != nil {
			return err
		}
	}
	return s.DrainRepositoryRekeys(ctx)
}

func (s *Store) normalizeRepositoryOwners(ctx context.Context) error {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `lock table repo_projects in share row exclusive mode`); err != nil {
		return err
	}
	var collisions []string
	rows, err := tx.Query(ctx, `select lower(repo) from repo_projects group by lower(repo) having count(*) > 1 order by lower(repo)`)
	if err != nil {
		return err
	}
	collisions, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(collisions) > 0 {
		return fmt.Errorf("%w: %s", ErrRepositoryOwnershipCaseCollision, strings.Join(collisions, ", "))
	}
	if _, err := tx.Exec(ctx, `update repo_projects set repo = lower(repo) where repo <> lower(repo)`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// PrepareRepositoryPrivacy applies default-repository inference for project turning private and drains
// the final rekey batches for every repository project owns before the visibility switch transaction runs.
func (s *Store) PrepareRepositoryPrivacy(ctx context.Context, project string) error {
	var repository *string
	if err := s.Pool.QueryRow(ctx, `select default_repo from projects where key = $1`, project).Scan(&repository); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRepositoryProjectNotFound
		}
		return err
	}
	if repository != nil && *repository != "" {
		if _, err := s.Pool.Exec(ctx, `select repository_infer_owner($1, $2, true)`, *repository, project); err != nil {
			return err
		}
	}
	return s.DrainProjectRepositoryRekeys(ctx, project)
}

// CheckRepositoryPrivacy verifies inside a visibility-switch transaction that no owned repository has
// pending key propagation left uncommitted.
func CheckRepositoryPrivacy(ctx context.Context, q Queryer, project string) error {
	var locked bool
	if err := q.QueryRow(ctx, `select true from (select pg_advisory_xact_lock(hashtextextended('repository-privacy:' || $1, 0))) held`, project).Scan(&locked); err != nil {
		return err
	}
	var pending []string
	rows, err := q.Query(ctx, `
		select pending.repo from repository_rekeys pending
		join repo_projects owner on owner.repo = pending.repo
		where owner.project = $1
		order by pending.repo`, project)
	if err != nil {
		return err
	}
	pending, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(pending) > 0 {
		return fmt.Errorf("%w for %s: %s", ErrRepositoryRekeysPending, project, strings.Join(pending, ", "))
	}
	return nil
}

// DrainRepositoryRekey finishes queued key propagation for one repository, keeping its queue row if ownership moves mid-pass.
func (s *Store) DrainRepositoryRekey(ctx context.Context, repository string) error {
	repository, err := NormalizeRepository(repository)
	if err != nil {
		return err
	}
	for {
		var token string
		err := s.Pool.QueryRow(ctx, `select token::text from repository_rekeys where repo = $1`, repository).Scan(&token)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.CopyKeysInBatches(ctx, "repo_projects", map[string]any{"repo": repository}); err != nil {
			return fmt.Errorf("rekey repository %s: %w", repository, err)
		}
		tag, err := s.Pool.Exec(ctx, `delete from repository_rekeys where repo = $1 and token = $2::uuid`, repository, token)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			return nil
		}
	}
}

// DrainProjectRepositoryRekeys finishes queued key propagation for every repository owned by project.
func (s *Store) DrainProjectRepositoryRekeys(ctx context.Context, project string) error {
	for {
		rows, err := s.Pool.Query(ctx, `
			select pending.repo from repository_rekeys pending
			join repo_projects owner on owner.repo = pending.repo
			where owner.project = $1
			order by pending.repo`, project)
		if err != nil {
			return err
		}
		repositories, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(repositories) == 0 {
			return nil
		}
		var errs []error
		for _, repository := range repositories {
			if err := s.DrainRepositoryRekey(ctx, repository); err != nil {
				errs = append(errs, err)
			}
		}
		if len(errs) > 0 {
			return errors.Join(errs...)
		}
	}
}

// DrainRepositoryRekeys repeats interrupted propagation across all queued repositories so one failure cannot starve others.
func (s *Store) DrainRepositoryRekeys(ctx context.Context) error {
	for {
		rows, err := s.Pool.Query(ctx, `select repo from repository_rekeys order by repo`)
		if err != nil {
			return err
		}
		repositories, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(repositories) == 0 {
			return nil
		}
		var errs []error
		for _, repository := range repositories {
			if err := s.DrainRepositoryRekey(ctx, repository); err != nil {
				errs = append(errs, err)
			}
		}
		if len(errs) > 0 {
			return errors.Join(errs...)
		}
	}
}
