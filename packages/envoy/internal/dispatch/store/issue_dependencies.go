package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// LockProjectIssueDependencies serializes blocker and parent changes before any owner, row or rank
// lock. The two-key namespace is separate from Dispatch's one-key rank, document and event locks.
// It is the one statement of a project's dependency lock: the api package's
// lockIssueDependencyWrite takes each project's lock through it, and its id is hashtext of the
// project key, so a caller holding several takes them in ProjectsInLockOrder's order. Every
// dependency lock wait lifts the session's default statement_timeout while keeping any bound the
// transaction set of its own (ExecLockWait), since another dependency write holds it through its
// walk.
func LockProjectIssueDependencies(ctx context.Context, tx pgx.Tx, project string) error {
	if err := ExecLockWait(ctx, tx, `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))
	`, project); err != nil {
		return fmt.Errorf("lock project issue dependencies: %w", err)
	}
	return nil
}

// LockDeploymentIssueDependencies is the one dependency lock that is not a project's, and the
// last dependency lock every dependency write takes. Every writer of this build takes it
// exclusively, so no two dependency walks of this build ever run at once and no ring can be
// closed by two writes of this build that each walk a graph the other is changing — whatever
// projects their components touch, and with nothing read before a lock deciding it. What it
// costs is that dependency writes — a blocked_by write and a reparent — serialize across the
// deployment rather than per project; every other write takes neither this lock nor a project's.
//
// It serializes every dependency write only while one build serves: a server of the build
// before this one takes only its own project's dependency lock and never this one. The
// deployment this repository describes holds that, because gcp:Dispatch rolls the app
// Deployment with the Recreate strategy at one replica (infra/gcp/dispatch.go,
// dispatchStrategyFor, minDispatchReplicas), so the old pod stops before the new one starts. A
// deployment that serves two builds at once — a rolling update above one replica — must not
// serve a build before this one beside it, since such a writer shares no lock with a writer of
// this build across three projects.
//
// The project locks are kept for two reasons. Beside the exclusive deployment lock they decide
// nothing among writers of this build; what they still do is fence a writer of an earlier
// build, which holds only its project's lock, on every project this write names (its own and
// each target's), so even with two builds serving only a ring through a project this write does
// not name could close. And the test gates use them: a caller that holds a project's dependency
// lock fences that project's dependency writes
// (TestDependencyWaitDoesNotHoldIssueRankOrNumberLocks, api/issue_dependencies_test.go).
//
// The key is its own name rather than LockProjectIssueDependencies' namespace with a literal
// second key, so a project whose key happens to hash to that literal cannot collide with it.
func LockDeploymentIssueDependencies(ctx context.Context, tx pgx.Tx) error {
	if err := ExecLockWait(ctx, tx, `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)
	`); err != nil {
		return fmt.Errorf("lock deployment issue dependencies: %w", err)
	}
	return nil
}

// LockIssueDependencies takes the dependency locks every write of an issue's dependency list
// takes: each of projects in ProjectsInLockOrder's order (ascending lock id, then key), then the
// deployment's dependency lock. Every owner, rank-allocation and row lock of the write follows.
// Project lock ids are hashtext of their keys, and the id is what Postgres waits on: two key sets
// whose keys collide in hashtext would, in key order, take the same two ids in opposite orders.
// Two colliding keys take the same id twice in a row, harmless because an advisory lock is
// re-entrant within one session. Taking the project locks first in id order and the deployment
// lock last never inverts, so no two writes can hold what the other waits for.
func LockIssueDependencies(ctx context.Context, tx pgx.Tx, projects []string) error {
	ordered, err := ProjectsInLockOrder(ctx, tx, projects)
	if err != nil {
		return err
	}
	for _, project := range ordered {
		if err := LockProjectIssueDependencies(ctx, tx, project); err != nil {
			return err
		}
	}
	return LockDeploymentIssueDependencies(ctx, tx)
}

// ProjectsInLockOrder returns each of projects once, ordered by hashtext of the key and then by
// key. It is the one order every caller holding several projects' locks takes them in: the copy
// lock (docs.lockProjectCopies, whose second key is that hashtext) and the API's dependency lock
// (LockProjectIssueDependencies, whose id is the same hashtext). Postgres computes the order so it
// is hashtext's own; ties break by key so two colliding keys sit next to each other.
func ProjectsInLockOrder(ctx context.Context, tx pgx.Tx, projects []string) ([]string, error) {
	if len(projects) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select p from unnest($1::text[]) as p group by p order by hashtext(p), p`, projects)
	if err != nil {
		return nil, fmt.Errorf("read project lock order: %w", err)
	}
	ordered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read project lock order: %w", err)
	}
	return ordered, nil
}
