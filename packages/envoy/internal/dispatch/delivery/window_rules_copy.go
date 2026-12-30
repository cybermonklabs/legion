package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The merge window's and the merge bot's one copy of the rulesets GitHub applies to a repository's
// branches is merge_window_readiness_policy_fences: one row for each ruleset, keyed by its id, whose
// witness is the ruleset as GitHub gave it (windowReadinessPolicy). Two things write it, and
// nothing reads GitHub's rules at an interval:
//
//   - each repository_ruleset event, which records the ruleset its body carries
//     (recordReadinessPolicy), or the ruleset one read of it gives where the delivery left the body
//     out (Intake.fillRulesetWitness);
//   - the first reconcile pass or readiness sweep of each process for each repository
//     (WindowReconcile.readRulesOnce), which reads the repository's rulesets once
//     (githubapp.Client.BranchRulesets) and writes each one that differs from the copy
//     (recordWindowRulesRead). It reads again only while the copy cannot say what a branch
//     requires, which recovers a ruleset an event named that no read has given.
//
// Row windowRulesReadID records that a read at a server start wrote the copy: a repository without
// it, or whose row says the read at a start failed or a read is owed (windowRulesUnreadAction), has
// no copy that can say what its rules require, and its rules are not read. Its updated_at and
// listed_until are the boundary of the copy: when the latest read at a server start that succeeded
// began, and when its list of the rulesets had come back (recordWindowRulesRead). Its owed_at is when
// an event of the rulesets that the copy could not take owed a read (oweWindowRulesRead): only a read
// that began after it settles it. The rule columns of merge_window_repositories are written from the
// copy alone (refreshWindowRepositoryRules and readRepository), and the merge bot and the window read
// them there.
const (
	windowRulesReadID       = 0
	windowRulesReadAction   = "read"
	windowRulesUnreadAction = "unread"
)

var errWindowRulesNotRead = errors.New("no read of the rulesets at a server start recorded the copy of the rules")

type windowRulesCopy struct {
	read     bool
	boundary time.Time
	owedAt   time.Time
	rulesets []windowReadinessPolicy
	recorded map[int64]time.Time
	policyAt time.Time
}

type windowQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func readWindowRulesCopy(ctx context.Context, q windowQueryer, repo string) (windowRulesCopy, error) {
	rows, err := q.Query(ctx, `select ruleset_id, witness, recorded_at, (witness->>'owed_at')::timestamptz
		from merge_window_readiness_policy_fences where repo = $1 order by ruleset_id`, repo)
	if err != nil {
		return windowRulesCopy{}, err
	}
	defer rows.Close()
	c := windowRulesCopy{recorded: map[int64]time.Time{}}
	for rows.Next() {
		var id int64
		var witness windowReadinessPolicy
		var at time.Time
		var owed *time.Time
		if err := rows.Scan(&id, &witness, &at, &owed); err != nil {
			return windowRulesCopy{}, err
		}
		c.recorded[id] = at
		if at.After(c.policyAt) {
			c.policyAt = at
		}
		if id == windowRulesReadID {
			c.read = witness.Action == windowRulesReadAction
			c.boundary = witness.UpdatedAt
			if owed != nil {
				c.owedAt = *owed
			}
			continue
		}
		witness.ID = id
		c.rulesets = append(c.rulesets, witness)
	}
	return c, rows.Err()
}

// rules is what the copy says the rules of branch require; isDefault is whether branch is the
// repository's default branch. It answers an error where the copy cannot say: no read at a server
// start recorded it, or a ruleset that may apply to branch is one whose conditions or rules no event
// or read gave.
func (c windowRulesCopy) rules(branch string, isDefault bool) (windowRulesRead, error) {
	if !c.read {
		return windowRulesRead{}, errWindowRulesNotRead
	}
	var live []githubapp.BranchRulesetSnapshot
	for _, p := range c.rulesets {
		switch {
		case p.Action == "deleted":
			continue
		case p.Enforcement == "":
			return windowRulesRead{}, fmt.Errorf("ruleset %d: GitHub's event named it alone, and no read gave it", p.ID)
		}
		live = append(live, p.BranchRulesetSnapshot)
	}
	result, err := githubapp.RulesetsFor(branch, isDefault, live)
	if err != nil {
		return windowRulesRead{}, err
	}
	return windowRulesRead{branch: branch, required: result.Required, checkApps: result.CheckApps, mergeQueue: result.MergeQueue,
		reviews: mergewindow.ReviewRules(result.Reviews), mergeMethods: result.MergeMethods, policyAt: c.policyAt}, nil
}

// incomplete reports whether the copy cannot say what any branch requires: no read at a server
// start recorded it, or it holds a ruleset that an event gave without what it requires and no read
// gave since: its id alone (no enforcement), or an active ruleset without its rules. One read of
// the rulesets gives those rulesets (readRulesOnce).
func (c windowRulesCopy) incomplete() bool {
	if !c.read {
		return true
	}
	for _, p := range c.rulesets {
		if p.Action != "deleted" && (p.Enforcement == "" || p.Enforcement == "active" && p.Rules == nil) {
			return true
		}
	}
	return false
}

// sameRuleset reports whether witnesses a and b record the same version of one ruleset: the same
// target, enforcement, revision and ref_name condition, and the same rules apart from their order and
// the spelling of their JSON.
func sameRuleset(a, b windowReadinessPolicy) bool {
	if a.Action == "deleted" || b.Action == "deleted" || a.Target != b.Target || a.Enforcement != b.Enforcement ||
		!a.UpdatedAt.Equal(b.UpdatedAt) || (a.Rules == nil) != (b.Rules == nil) {
		return false
	}
	conditionA, errA := json.Marshal(a.Conditions)
	conditionB, errB := json.Marshal(b.Conditions)
	if errA != nil || errB != nil || string(conditionA) != string(conditionB) {
		return false
	}
	valuesA, valuesB := readinessRuleValues(a.Rules), readinessRuleValues(b.Rules)
	return valuesA != nil && valuesB != nil && slices.Equal(valuesA, valuesB)
}

// recordWindowRulesRead writes the rulesets that a read at a server start gave into repo's copy. The
// read began at started, and GitHub's list of the rulesets had come back by listed; GitHub's
// revisions have whole seconds.
//
// A read that began before the copy's boundary writes nothing: a read that began later wrote the
// copy, and this read's list is older than that one's. Of the rows of the copy:
//
//   - a ruleset the read gave stays as it is where it is the same version, a deletion, or a newer
//     revision (an event the read did not see), so its recorded_at does not move. Where an event
//     recorded it since the read began at the revision the read gives, with other rules, the copy
//     keeps the ruleset's id alone with a conflict mark, which no later delivery at that revision
//     fills: whole-second revisions cannot say whether the read's answer came before or after that
//     edit, so the next pass reads the rulesets again and settles it. Else the read's version is
//     written, which clears a conflict mark;
//   - a deletion the read did not give stays, so that a late edit finds it (recordReadinessPolicy);
//   - a row of a ruleset the read did not give, recorded by an event since the read began, stays
//     where its revision is later than the list: the list may not show it. Where its revision is
//     within the read's seconds, before the list or after it, or where the event named the ruleset's
//     id alone, the copy keeps the ruleset's id alone marked unordered, so the next pass reads the
//     rulesets again and settles it, and a later event at such a revision does not fill it
//     (recordReadinessPolicy);
//   - each other row of a ruleset the read did not give goes: GitHub no longer applies it.
//
// The copy's boundary becomes [started, listed], so that an older event of a ruleset the read did
// not give does not bring it back either (recordReadinessPolicy). It moves without the copy's version
// (policyAt) where the rules did not change. Where the copy changed, or a read at a start had failed
// before, row windowRulesReadID takes the time of the write, so the copy's version moves on. A read
// owed since started (oweWindowRulesRead) stands: this read writes its rulesets, but row
// windowRulesReadID still owes a read, since this read's list can be older than the change that owed
// it. It reports whether the copy changed.
func recordWindowRulesRead(ctx context.Context, tx pgx.Tx, repo string, started, listed time.Time, rulesets []githubapp.BranchRulesetSnapshot) (bool, error) {
	if err := lockReadinessPolicy(ctx, tx, repo); err != nil {
		return false, err
	}
	stored, err := readWindowRulesCopy(ctx, tx, repo)
	if err != nil {
		return false, err
	}
	if stored.boundary.After(started) {
		return false, nil
	}
	want := make(map[int64]windowReadinessPolicy, len(rulesets))
	for _, s := range rulesets {
		want[s.ID] = windowReadinessPolicy{Action: windowRulesReadAction, BranchRulesetSnapshot: s}
	}
	changed := !stored.read
	for _, p := range stored.rulesets {
		next, found := want[p.ID]
		since := !stored.recorded[p.ID].Before(started)
		switch {
		case found:
			switch {
			case sameRuleset(p, next) || p.Action == "deleted" || p.UpdatedAt.After(next.UpdatedAt):
				delete(want, p.ID)
			case since && p.UpdatedAt.Equal(next.UpdatedAt) && p.Enforcement == "":
				delete(want, p.ID) // the copy holds its id alone already
			case since && p.UpdatedAt.Equal(next.UpdatedAt):
				want[p.ID] = windowReadinessPolicy{Action: p.Action, Conflict: true,
					BranchRulesetSnapshot: githubapp.BranchRulesetSnapshot{ID: p.ID, UpdatedAt: p.UpdatedAt}}
			}
		case p.Action == "deleted" || since && p.UpdatedAt.After(listed):
			// stays
		case since && p.Enforcement == "" && p.Unordered:
			// stays: the copy holds its id alone, marked unordered already
		case since && (p.Enforcement == "" || !p.UpdatedAt.Before(started.Truncate(time.Second))):
			want[p.ID] = windowReadinessPolicy{Action: p.Action, Conflict: p.Conflict, Unordered: true,
				BranchRulesetSnapshot: githubapp.BranchRulesetSnapshot{ID: p.ID, UpdatedAt: p.UpdatedAt}}
		default:
			if _, err := tx.Exec(ctx, `delete from merge_window_readiness_policy_fences where repo = $1 and ruleset_id = $2`, repo, p.ID); err != nil {
				return false, err
			}
			changed = true
		}
	}
	ids := make([]int64, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if _, err := tx.Exec(ctx, `insert into merge_window_readiness_policy_fences (repo, ruleset_id, recorded_at, witness)
			values ($1, $2, clock_timestamp(), $3)
			on conflict (repo, ruleset_id) do update set recorded_at = excluded.recorded_at, witness = excluded.witness`,
			repo, id, want[id]); err != nil {
			return false, err
		}
		changed = true
	}
	if !stored.owedAt.IsZero() && !started.After(stored.owedAt) {
		return true, nil
	}
	marker := windowReadinessPolicy{Action: windowRulesReadAction, BranchRulesetSnapshot: githubapp.BranchRulesetSnapshot{UpdatedAt: started}}
	if !changed {
		_, err = tx.Exec(ctx, `update merge_window_readiness_policy_fences
			set witness = $3::jsonb || jsonb_build_object('listed_until', $4::timestamptz)
			where repo = $1 and ruleset_id = $2`,
			repo, windowRulesReadID, marker, listed)
		return false, err
	}
	_, err = tx.Exec(ctx, `insert into merge_window_readiness_policy_fences (repo, ruleset_id, recorded_at, witness)
		values ($1, $2, clock_timestamp(), $3::jsonb || jsonb_build_object('listed_until', $4::timestamptz))
		on conflict (repo, ruleset_id) do update set recorded_at = excluded.recorded_at, witness = excluded.witness`,
		repo, windowRulesReadID, marker, listed)
	return true, err
}

// readWindowRules reads repo's rulesets from GitHub at a server start, begun at started, and writes
// them into its copy (recordWindowRulesRead), with the time GitHub's list had come back. Where the
// copy changed, it writes the repository's rule columns from it and has the readiness of its pull
// requests read again, as a repository_ruleset event does.
func (r *WindowReconcile) readWindowRules(ctx context.Context, repo windowRepo, started time.Time) error {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return err
	}
	var listed time.Time
	rulesets, err := r.github.BranchRulesets(ctx, token, repo.owner, repo.name, windowRulePages, pageRetry(r.clock), func() error {
		var err error
		listed, err = r.windowClock(ctx)
		return err
	})
	if err != nil {
		return err
	}
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	changed, err := recordWindowRulesRead(ctx, tx, repo.full, started, listed, rulesets)
	if err != nil {
		return err
	}
	if changed {
		if err := refreshWindowRepositoryRules(ctx, tx, repo.full); err != nil {
			return err
		}
		if err := invalidateWindowReadiness(ctx, tx, windowSource{repo: repo.full, p: map[string]string{"kind": windowRulesReadKind}}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// windowRulesReadKind is the kind of windowSource that invalidateWindowReadiness takes for a read
// at a server start that changed the copy: the rules already stand in the copy, and the readiness of
// each pull request goes as for a repository_ruleset event.
const windowRulesReadKind = "rules_read"

// readRulesOnce reads repo's rulesets from GitHub into its copy (readWindowRules) the first time a
// reconcile pass or readiness sweep of this process reaches repo. It reads again on a later call
// while no read has yet succeeded, or while the copy cannot say what a branch requires (a ruleset an
// event named alone that no read has given, or a read that failed): one read at a server start, and
// a read that recovers a ruleset a start could not. Until the read at this start succeeds, the copy
// says no read wrote it (unreadWindowRules), also where the caller's deadline ended the read. A
// concurrent caller waits for the read.
func (r *WindowReconcile) readRulesOnce(ctx context.Context, repo windowRepo) error {
	r.rulesMu.Lock()
	defer r.rulesMu.Unlock()
	if r.rulesRead[repo.full] {
		stored, err := readWindowRulesCopy(ctx, r.pool, repo.full)
		if err != nil {
			return err
		}
		if !stored.incomplete() {
			return nil
		}
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return fmt.Errorf("read the rulesets at a server start: %w", err)
	}
	if err := r.readWindowRules(ctx, repo, started); err != nil {
		err = fmt.Errorf("read the rulesets at a server start: %w", err)
		if !r.rulesRead[repo.full] {
			unreadCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), windowRulesUnreadTimeout)
			defer cancel()
			if unreadErr := r.unreadWindowRules(unreadCtx, repo, started); unreadErr != nil {
				err = errors.Join(err, fmt.Errorf("record that the rules are not read: %w", unreadErr))
			}
		}
		return err
	}
	if r.rulesRead == nil {
		r.rulesRead = make(map[string]bool, len(r.repos))
	}
	r.rulesRead[repo.full] = true
	return nil
}

// windowRulesUnreadTimeout bounds unreadWindowRules, which runs past the deadline of the read that
// failed.
const windowRulesUnreadTimeout = 30 * time.Second

// unreadWindowRules records that the read at a server start, begun at started, failed. The copy
// keeps its rulesets and its boundary, but row windowRulesReadID no longer says that a read wrote it,
// so the copy cannot say what the rules require until a read succeeds: GitHub's events do not cover
// every change (a delivery can be lost, and GitHub lists the event for no enterprise webhook, so an
// enterprise's ruleset may send none), so the copy an earlier start read can hold rules GitHub no
// longer applies.
// The rule columns leave the rules unread (merge_queue null), so the merge bot starts no group and
// lands nothing, and the readiness of the repository's pull requests goes, as for a
// repository_ruleset event. A read on another process that began after started and succeeded
// stands: its copy is newer than this failure. A copy that no read wrote, or whose read at a start
// already failed, changes only where its rule columns still say the rules are read.
func (r *WindowReconcile) unreadWindowRules(ctx context.Context, repo windowRepo, started time.Time) error {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockReadinessPolicy(ctx, tx, repo.full); err != nil {
		return err
	}
	marked, err := tx.Exec(ctx, `update merge_window_readiness_policy_fences
		set recorded_at = clock_timestamp(), witness = jsonb_set(witness, '{action}', to_jsonb($3::text))
		where repo = $1 and ruleset_id = $2 and witness->>'action' = $4
		and coalesce((witness->>'updated_at')::timestamptz, '-infinity') < $5`,
		repo.full, windowRulesReadID, windowRulesUnreadAction, windowRulesReadAction, started)
	if err != nil {
		return err
	}
	var newer bool
	if err := tx.QueryRow(ctx, `select exists(select from merge_window_readiness_policy_fences
		where repo = $1 and ruleset_id = $2 and witness->>'action' = $3)`,
		repo.full, windowRulesReadID, windowRulesReadAction).Scan(&newer); err != nil {
		return err
	}
	if newer {
		return nil
	}
	cleared, err := tx.Exec(ctx, `update merge_window_repositories set merge_queue = null where repo = $1 and merge_queue is not null`, repo.full)
	if err != nil {
		return err
	}
	if marked.RowsAffected() > 0 || cleared.RowsAffected() > 0 {
		if err := invalidateWindowReadiness(ctx, tx, windowSource{repo: repo.full, p: map[string]string{"kind": windowRulesReadKind}}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// oweWindowRulesRead records that the copy of repo's rulesets owes a read: an event of them was not
// applied (it was parked, or its envelope did not decode), or it was an organization's, which does
// not say which repositories its ruleset applies to. Row windowRulesReadID no longer says that a read
// wrote the copy, and its owed_at is the time of this write, so the copy cannot say what the rules
// require until a read that began after it (readRulesOnce, recordWindowRulesRead): a read already
// under way can hold a list older than the change. A copy with no row windowRulesReadID gets one. The
// rule columns leave the rules unread, and the readiness of the repository's pull requests goes, as
// for a repository_ruleset event.
func oweWindowRulesRead(ctx context.Context, tx pgx.Tx, repo string) error {
	if err := lockReadinessPolicy(ctx, tx, repo); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into merge_window_readiness_policy_fences as f (repo, ruleset_id, recorded_at, witness)
		values ($1, $2, clock_timestamp(), jsonb_build_object('action', $3::text, 'owed_at', clock_timestamp()))
		on conflict (repo, ruleset_id) do update set recorded_at = excluded.recorded_at,
			witness = f.witness || jsonb_build_object('action', $3::text, 'owed_at', excluded.witness->'owed_at')`,
		repo, windowRulesReadID, windowRulesUnreadAction); err != nil {
		return err
	}
	if err := refreshWindowRepositoryRules(ctx, tx, repo); err != nil {
		return err
	}
	return invalidateWindowReadiness(ctx, tx, windowSource{repo: repo, p: map[string]string{"kind": windowRulesReadKind}})
}

// refreshWindowRepositoryRules writes repo's rule columns of merge_window_repositories from its
// copy, for the default branch its row records, where a row exists. A copy that cannot say what the
// rules require leaves the rules unread (merge_queue null), so the merge bot starts no group and
// lands nothing.
func refreshWindowRepositoryRules(ctx context.Context, tx pgx.Tx, repo string) error {
	var branch string
	err := tx.QueryRow(ctx, `select default_branch from merge_window_repositories where repo = $1`, repo).Scan(&branch)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	stored, err := readWindowRulesCopy(ctx, tx, repo)
	if err != nil {
		return err
	}
	rules, err := stored.rules(branch, true)
	if err != nil {
		_, err = tx.Exec(ctx, `update merge_window_repositories set merge_queue = null where repo = $1 and merge_queue is not null`, repo)
		return err
	}
	_, err = tx.Exec(ctx, `update merge_window_repositories set `+windowRepositoryRuleColumns+`
		where repo = $1 and (`+windowRepositoryRuleChanged+`)`, rules.columnArgs(repo)...)
	return err
}

// windowRepositoryRuleColumns sets the rule columns of merge_window_repositories from the arguments
// windowRulesRead.columnArgs gives, from $2 on; windowRepositoryRuleChanged is whether any differs.
const (
	windowRepositoryRuleColumns = `required_checks = $2, required_check_apps = $3::jsonb, merge_queue = $4,
	required_approving_review_count = $5, require_code_owner_review = $6, require_last_push_approval = $7,
	required_review_thread_resolution = $8, required_reviewers = $9, allowed_merge_methods = $10, reviews_read = true`
	windowRepositoryRuleChanged = `required_checks is distinct from $2 or required_check_apps is distinct from $3::jsonb
	or merge_queue is distinct from $4 or required_approving_review_count is distinct from $5
	or require_code_owner_review is distinct from $6 or require_last_push_approval is distinct from $7
	or required_review_thread_resolution is distinct from $8 or required_reviewers is distinct from $9
	or allowed_merge_methods is distinct from $10 or reviews_read is distinct from true`
)

func (rules windowRulesRead) columnArgs(repo string) []any {
	apps := rules.checkApps
	if apps == nil {
		apps = map[string][]int64{}
	}
	required := rules.required
	if required == nil {
		required = []string{}
	}
	r := rules.reviews
	return []any{repo, required, apps, rules.mergeQueue, r.Approvals, r.CodeOwners, r.LastPushApproval, r.ThreadResolution,
		r.RequiredReviewers, rules.mergeMethods}
}

// rulesetWitness is the ruleset a repository_ruleset event of source records: the ruleset its body
// carried, or what its payload names where the delivery left the body out.
func rulesetWitness(source windowSource) windowReadinessPolicy {
	if source.readinessPolicy != nil {
		return *source.readinessPolicy
	}
	id, _ := strconv.ParseInt(source.p["ruleset_id"], 10, 64)
	witness := windowReadinessPolicy{Action: source.p["action"], BranchRulesetSnapshot: githubapp.BranchRulesetSnapshot{ID: id}}
	if at := envelopeTime(source.p["ruleset_updated_at"]); at != nil {
		witness.UpdatedAt = *at
	}
	return witness
}

// fillRulesetWitness gives a repository_ruleset event whose delivery left out the ruleset, or its
// rules, the ruleset that one read of it gives, where that read is of its revision or a later one.
// Where the read fails, the event records what it named, and the copy cannot say what the rules
// require until a later event or start reads that ruleset.
func (in *Intake) fillRulesetWitness(ctx context.Context, source windowSource) windowSource {
	witness := rulesetWitness(source)
	if witness.ID <= 0 || witness.Action == "deleted" || witness.Enforcement != "" && witness.Rules != nil || in.github == nil {
		return source
	}
	repo, err := settingRepo(source.repo)
	if err != nil {
		return source
	}
	token, err := in.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err == nil {
		var read githubapp.BranchRulesetSnapshot
		read, err = in.github.BranchRuleset(ctx, token, repo.owner, repo.name, witness.ID)
		notBranch := read.ID == witness.ID && read.Target != "" && read.Target != "branch"
		switch {
		case err != nil && !notBranch:
		case read.UpdatedAt.Before(witness.UpdatedAt):
			err = fmt.Errorf("the read gave revision %s of ruleset %d, before the event's %s", read.UpdatedAt, witness.ID, witness.UpdatedAt)
		default:
			source.readinessPolicy = &windowReadinessPolicy{Action: witness.Action, BranchRulesetSnapshot: read}
			return source
		}
	}
	in.windowLog().Warn("dispatch delivery: read the ruleset a repository_ruleset event left out", "repo", source.repo,
		"ruleset", witness.ID, "error", err)
	return source
}
