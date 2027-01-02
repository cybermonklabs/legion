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
// generation is one that had no row before the ask.
type branchStamp struct {
	push, repository *int64
}

// branchHold is how a stored answer of a commit on a branch stands at a read, and what a comparison
// asked at that read records (current). A row stands while main's rule keeps it: it says the branch
// carries the commit, or the last comparison that GitHub answered is less than BranchCommitStaleAfter
// old (asked_at; checked_at for a row that records no asked_at). A row that says the branch does not
// carry the commit stands past that too while it holds (held). Where a row does not stand, reason says
// why it does not hold.
type branchHold struct {
	stands  bool
	held    bool
	reason  string
	current branchStamp // the generations now; repository is nil where its row is missing
	askedAt *time.Time  // the row's last comparison that GitHub answered, nil where it records none
	// marked says a writer's read held this answer where main's writer asked and recorded: checked_at
	// is later than asked_at (branchRecord). A comparison of a marked row is recorded whoever asks.
	marked bool
	// mainAsks says main's rule on checked_at asks GitHub at this read: the row is missing, or it says
	// the branch does not carry the commit and checked_at is BranchCommitStaleAfter old.
	mainAsks bool
	// started is the generation of the repository's row that a writer made just before its ask
	// (startRepositoryGeneration), which the ask does not record.
	started *int64
	err     error
}

// The reasons a stored answer does not hold, in the order readBranchHold tries them.
const (
	holdReadFailed             = "hold read failed"
	holdsOff                   = "holds off"
	holdNoRow                  = "no row"
	holdNoAsk                  = "no ask recorded"
	holdNoPushGeneration       = "no push generation"
	holdPushMoved              = "push generation changed"
	holdNoRepositoryGeneration = "no repository generation"
	holdRepositoryStarted      = "repository generation started by the ask"
	holdRepositoryMoved        = "repository generation changed"
	holdRepositoryRebound      = "repository generation of another repository id"
	holdPastItsBound           = "past 55 minutes"
)

// readBranchHold reads how the stored answer of sha on branch stands at now (branchHold), where the
// caller found no row or one that says the branch does not carry the commit: the row's last comparison
// and the generations it recorded, the branch's push generation, and where the row does not stand by
// main's rule, the repository's generation row through the server's own read
// (github.ComparedGenerationForNobody). The answer holds only where the row records an ask less than
// BranchAnswerHeldFor before now, both generations equal those the ask recorded, the ask did not make
// the repository's row, and that row is bound to no GitHub id or to id, the one this process's metadata
// read answered for the repository (0 where it has none). A read that fails holds nothing, and its row
// does not stand: the caller asks. noHolds holds nothing either (Branches.noHolds).
func readBranchHold(ctx context.Context, q store.Queryer, repoFull, branch, sha string, id int64, now time.Time, noHolds bool) branchHold {
	var hold branchHold
	var onBranch *bool
	var checkedAt *time.Time
	var stored branchStamp
	err := q.QueryRow(ctx, `
		select (select generation from branch_push_generations where repo = lower($1) and branch = $2),
			b.on_branch, b.checked_at, b.asked_at, b.push_generation, b.repository_generation
		from (values (1)) k
		left join branch_commits b on b.repo = lower($1) and b.branch = $2 and b.sha = $3
	`, repoFull, branch, sha).Scan(&hold.current.push, &onBranch, &checkedAt, &hold.askedAt, &stored.push, &stored.repository)
	if err != nil {
		return failedHold(hold, repoFull, branch, sha, err)
	}
	switch {
	case onBranch == nil:
		hold.reason, hold.mainAsks = holdNoRow, true
	case *onBranch:
		hold.stands = true
		return hold
	default:
		hold.mainAsks = now.Sub(*checkedAt) >= BranchCommitStaleAfter
		if hold.askedAt == nil {
			if hold.stands = !hold.mainAsks; hold.stands {
				return hold
			}
			hold.reason = holdNoAsk
		} else {
			hold.marked = checkedAt.After(*hold.askedAt)
			if hold.stands = now.Sub(*hold.askedAt) < BranchCommitStaleAfter; hold.stands {
				return hold
			}
		}
	}
	repo := strings.ToLower(repoFull)
	generation, found, err := github.ComparedGenerationForNobody(ctx, q, repo)
	if err != nil {
		return failedHold(hold, repoFull, branch, sha, err)
	}
	if found {
		hold.current.repository = &generation.Generation
	}
	switch {
	case hold.reason != "":
	case noHolds:
		hold.reason = holdsOff
	case hold.current.push == nil:
		hold.reason = holdNoPushGeneration
	case !sameGeneration(stored.push, hold.current.push):
		hold.reason = holdPushMoved
	case hold.current.repository == nil:
		hold.reason = holdNoRepositoryGeneration
	case stored.repository == nil:
		hold.reason = holdRepositoryStarted
	case *stored.repository != *hold.current.repository:
		hold.reason = holdRepositoryMoved
	case generation.RepositoryID != nil && *generation.RepositoryID != id:
		hold.reason = holdRepositoryRebound
	case now.Sub(*hold.askedAt) >= BranchAnswerHeldFor:
		hold.reason = holdPastItsBound
	default:
		hold.stands, hold.held = true, true
	}
	return hold
}

func failedHold(hold branchHold, repoFull, branch, sha string, err error) branchHold {
	return branchHold{reason: holdReadFailed, askedAt: hold.askedAt, mainAsks: true,
		err: fmt.Errorf("read whether the answer whether %s@%s is on %s holds: %w", repoFull, sha, branch, err)}
}

func sameGeneration(stored, current *int64) bool {
	return stored != nil && current != nil && *stored == *current
}

// startRepositoryGeneration makes the generation row of the repository where a writer is about to ask
// GitHub and the row is missing, so that a later ask records a generation. The ask that makes the row
// records none (its stamp keeps a nil repository), so its own answer never holds: an authority event
// whose transaction looked for the row before it existed moves no generation when it commits. A
// read-only ask makes no row, and neither does a read whose hold read failed.
func (c *Branches) startRepositoryGeneration(ctx context.Context, q store.Queryer, repoFull string, carry *BranchCarry, hold *branchHold) {
	if carry != nil || hold.err != nil || hold.current.repository != nil || c.noHolds {
		return
	}
	generation, err := github.StartGenerationForNobody(ctx, q, strings.ToLower(repoFull))
	if err != nil {
		c.logger().Warn("dispatch: start the generation of a compared repository",
			append([]any{"repo", repoFull}, apirefusal.LogFields(err)...)...)
		return
	}
	hold.started = &generation
}

// logDecision writes the line of one compare decision, where main's rule asks GitHub or the row does
// not stand: decision is asked or held.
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
	if hold.started != nil {
		fields = append(fields, "repository_generation_started", *hold.started)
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

// branchRecord is what a read records of one comparison. An asked record stores GitHub's answer with
// its stamp, askedAt as asked_at (when the ask began, which a prefetch's ask can precede the read by)
// and now as checked_at, as main stores the answer. A held record is a writer's where main's writer
// would have asked: it moves checked_at to now and keeps the rest, so that checked_at stays where
// main's ask at that read would have put it, and marks the row (branchHold.marked). askedAt is then
// the asked_at the hold read, so a row that a comparison recorded since is left as it is. A mainRule
// record is an asked one of a branch other than the repository's default branch, which main's
// statement stores (writeBranchCommit) with no asked_at or stamp.
type branchRecord struct {
	onBranch bool
	held     bool
	mainRule bool
	stamp    branchStamp
	askedAt  time.Time
}

func (r branchRecord) write(ctx context.Context, db refs.Execer, repoFull, branch, sha string, now time.Time) error {
	if r.mainRule {
		return writeBranchCommit(ctx, db, repoFull, branch, sha, r.onBranch, now)
	}
	if r.held {
		_, err := db.Exec(ctx, `
			update branch_commits set checked_at = $4
			where repo = lower($1) and branch = $2 and sha = $3 and not on_branch and asked_at = $5 and checked_at < $4
		`, repoFull, branch, sha, now, r.askedAt)
		if err != nil {
			return fmt.Errorf("record that the answer whether %s@%s is on %s holds: %w", repoFull, sha, branch, err)
		}
		return nil
	}
	_, err := db.Exec(ctx, `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at, asked_at, push_generation, repository_generation)
		values (lower($1), $2, $3, $4, $5, $6, $7, $8)
		on conflict (repo, branch, sha) do update set on_branch = excluded.on_branch, checked_at = excluded.checked_at,
			asked_at = excluded.asked_at, push_generation = excluded.push_generation, repository_generation = excluded.repository_generation
		where not branch_commits.on_branch or excluded.on_branch
	`, repoFull, branch, sha, r.onBranch, now, r.askedAt, r.stamp.push, r.stamp.repository)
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
