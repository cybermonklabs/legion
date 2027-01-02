package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// BranchAnswerHeldFor bounds the hold of a stored answer that a branch does not carry a commit: such an
// answer stands past BranchCommitStaleAfter with no new comparison only while nothing that can change it
// reached Dispatch, and never from this long after the last comparison that GitHub answered (asked_at).
// A push that Dispatch missed holds the answer for no longer than that.
const BranchAnswerHeldFor = 55 * time.Minute

// branchStamp is what a comparison that GitHub answered records beside its answer: the generation of
// the pushes of the branch that the intake applied (branch_push_generations) and that of the
// repository (github_repository_generations), both read before the ask, so that a push or an
// authority event that the intake applies while the ask runs ends the hold of its answer. A nil
// generation is one that has no row.
type branchStamp struct {
	push, repository *int64
}

// branchHold says whether a stored answer that the branch does not carry the commit holds past
// BranchCommitStaleAfter, where main's rule asks GitHub again. Where it does not, reason says why.
type branchHold struct {
	held    bool
	reason  string
	current branchStamp // the generations now: what a comparison asked now records
	askedAt *time.Time  // the row's last comparison that GitHub answered, nil where it records none
	err     error
}

// The reasons a stored answer does not hold, in the order readBranchHold tries them.
const (
	holdReadFailed             = "hold read failed"
	holdsOff                   = "holds off"
	holdNoRow                  = "no row"
	holdCarryAnswered          = "carry answered"
	holdNoAsk                  = "no ask recorded"
	holdNoPushGeneration       = "no push generation"
	holdPushMoved              = "push generation changed"
	holdNoRepositoryGeneration = "no repository generation"
	holdRepositoryMoved        = "repository generation changed"
	holdPastItsBound           = "past 55 minutes"
)

// readBranchHold reads what decides whether the stored answer of sha on branch holds at now: the row's
// last comparison and the generations it recorded, the branch's push generation, and the repository's
// generation through the server's own read (github.GenerationsForNobody). Its caller has found the row
// missing or past BranchCommitStaleAfter. The answer holds only where the row says the branch does not
// carry the commit, records an ask less than BranchAnswerHeldFor before now, and both generations
// have a row and equal those the ask recorded. A read that fails holds nothing: the caller asks as
// main does. noHolds holds nothing either (Branches.noHolds).
func readBranchHold(ctx context.Context, q store.Queryer, repoFull, branch, sha string, now time.Time, noHolds bool) branchHold {
	var hold branchHold
	var onBranch *bool
	var stored branchStamp
	err := q.QueryRow(ctx, `
		select (select generation from branch_push_generations where repo = lower($1) and branch = $2),
			b.on_branch, b.asked_at, b.push_generation, b.repository_generation
		from (values (1)) k
		left join branch_commits b on b.repo = lower($1) and b.branch = $2 and b.sha = $3
	`, repoFull, branch, sha).Scan(&hold.current.push, &onBranch, &hold.askedAt, &stored.push, &stored.repository)
	if err == nil {
		repo := strings.ToLower(repoFull)
		var generations map[string]int64
		if generations, err = github.GenerationsForNobody(ctx, q, []string{repo}); err == nil {
			if generation, ok := generations[repo]; ok {
				hold.current.repository = &generation
			}
		}
	}
	switch {
	case err != nil:
		hold.current = branchStamp{}
		hold.reason, hold.err = holdReadFailed, fmt.Errorf("read whether the answer whether %s@%s is on %s holds: %w", repoFull, sha, branch, err)
	case noHolds:
		hold.reason = holdsOff
	case onBranch == nil:
		hold.reason = holdNoRow
	case *onBranch:
		hold.reason = holdCarryAnswered
	case hold.askedAt == nil:
		hold.reason = holdNoAsk
	case hold.current.push == nil:
		hold.reason = holdNoPushGeneration
	case !sameGeneration(stored.push, hold.current.push):
		hold.reason = holdPushMoved
	case hold.current.repository == nil:
		hold.reason = holdNoRepositoryGeneration
	case !sameGeneration(stored.repository, hold.current.repository):
		hold.reason = holdRepositoryMoved
	case now.Sub(*hold.askedAt) >= BranchAnswerHeldFor:
		hold.reason = holdPastItsBound
	default:
		hold.held = true
	}
	return hold
}

func sameGeneration(stored, current *int64) bool {
	return stored != nil && current != nil && *stored == *current
}

// startRepositoryGeneration makes the generation row of the repository where a writer is about to ask
// GitHub and the row is missing, and puts its generation in the stamp the ask records, before the ask
// is sent: an authority event that the intake applies after this moment moves the generation, so the
// answer never holds on a generation older than the ask. A read-only ask records no answer, so it
// makes no row, and neither does a read whose hold read failed, whose stamp holds nothing.
func (c *Branches) startRepositoryGeneration(ctx context.Context, q store.Queryer, repoFull string, hold *branchHold) {
	if hold.held || hold.err != nil || hold.current.repository != nil || c.noHolds {
		return
	}
	generation, err := github.StartGenerationForNobody(ctx, q, strings.ToLower(repoFull))
	if err != nil {
		c.logger().Warn("dispatch: start the generation of a compared repository",
			append([]any{"repo", repoFull}, apirefusal.LogFields(err)...)...)
		return
	}
	hold.current.repository = &generation
}

// logDecision writes the line of one compare decision, where main's rule asks GitHub: the row is
// missing, or past BranchCommitStaleAfter and not a carry. decision is asked or held.
func (c *Branches) logDecision(hold branchHold, repoFull, branch, sha string) {
	if hold.err != nil {
		c.logger().Warn("dispatch: read whether a stored branch answer holds",
			append([]any{"repo", repoFull, "branch", branch, "commit", sha}, apirefusal.LogFields(hold.err)...)...)
	}
	fields := []any{"repo", repoFull, "branch", branch, "commit", sha,
		"push_generation", generationField(hold.current.push), "repository_generation", generationField(hold.current.repository)}
	if hold.askedAt != nil {
		fields = append(fields, "asked_at", hold.askedAt.UTC())
	}
	if hold.held {
		c.logger().Info("dispatch: compare decision", append([]any{"decision", "held"}, fields...)...)
		return
	}
	c.logger().Info("dispatch: compare decision", append([]any{"decision", "asked", "reason", hold.reason}, fields...)...)
}

func generationField(generation *int64) any {
	if generation == nil {
		return nil
	}
	return *generation
}

func (c *Branches) logger() *slog.Logger {
	if c.log != nil {
		return c.log
	}
	return slog.Default()
}

// branchRecord is what a writer's read records of one comparison. An asked record stores GitHub's
// answer with its stamp and now as asked_at, as main stores the answer. A held record moves
// checked_at to now and keeps the rest, so that the row's timeline is the one main's ask at that read
// would have made.
type branchRecord struct {
	onBranch bool
	held     bool
	stamp    branchStamp
}

func (r branchRecord) write(ctx context.Context, db refs.Execer, repoFull, branch, sha string, now time.Time) error {
	if r.held {
		_, err := db.Exec(ctx, `
			update branch_commits set checked_at = $4
			where repo = lower($1) and branch = $2 and sha = $3 and not on_branch
		`, repoFull, branch, sha, now)
		if err != nil {
			return fmt.Errorf("record that the answer whether %s@%s is on %s holds: %w", repoFull, sha, branch, err)
		}
		return nil
	}
	_, err := db.Exec(ctx, `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at, asked_at, push_generation, repository_generation)
		values (lower($1), $2, $3, $4, $5, $5, $6, $7)
		on conflict (repo, branch, sha) do update set on_branch = excluded.on_branch, checked_at = excluded.checked_at,
			asked_at = excluded.asked_at, push_generation = excluded.push_generation, repository_generation = excluded.repository_generation
		where not branch_commits.on_branch or excluded.on_branch
	`, repoFull, branch, sha, r.onBranch, now, r.stamp.push, r.stamp.repository)
	if err != nil {
		return fmt.Errorf("record whether %s@%s is on %s: %w", repoFull, sha, branch, err)
	}
	return nil
}

// bumpBranchPushGeneration adds one to the count of the pushes of branch that the intake applied, in
// the transaction that claims the push's delivery, and answers the new count.
func bumpBranchPushGeneration(ctx context.Context, tx pgx.Tx, repo, branch string) (int64, error) {
	var generation int64
	if err := tx.QueryRow(ctx, `
		insert into branch_push_generations (repo, branch, generation) values (lower($1), $2, 1)
		on conflict (repo, branch) do update set generation = branch_push_generations.generation + 1
		returning generation
	`, repo, branch).Scan(&generation); err != nil {
		return 0, fmt.Errorf("count the push of %s of %s: %w", branch, repo, err)
	}
	return generation, nil
}
