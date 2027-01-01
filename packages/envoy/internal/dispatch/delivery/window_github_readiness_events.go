package delivery

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type windowReadinessStatus struct {
	SHA         string    `json:"sha"`
	Context     string    `json:"context"`
	State       string    `json:"state"`
	App         int64     `json:"app,omitempty"`
	Run         int64     `json:"run,omitempty"`
	Conclusion  string    `json:"conclusion,omitempty"`
	Rerequested bool      `json:"rerequested,omitempty"`
	At          time.Time `json:"created_at"`
}

type windowReadinessCheckKey struct {
	sha, name string
	app       int64
}

func (s windowReadinessStatus) key() windowReadinessCheckKey {
	return windowReadinessCheckKey{s.SHA, s.Context, s.App}
}

func (s windowReadinessStatus) supersedes(old windowReadinessStatus) bool {
	if s.Run != old.Run {
		return s.Run > old.Run
	}
	if s.Run == 0 {
		return s.At.After(old.At) || s.At.Equal(old.At) && !strings.EqualFold(s.State, old.State)
	}
	if old.Rerequested || s.Rerequested {
		return s.At.After(old.At) || s.Rerequested && !old.Rerequested && s.At.Equal(old.At)
	}
	if s.At.Before(old.At) {
		return false
	}
	phase, oldPhase := readinessRunPhase(s.State), readinessRunPhase(old.State)
	return phase > oldPhase || phase == oldPhase && (s.At.After(old.At) || old.Conclusion == "" && s.Conclusion != "")
}

func readinessRunPhase(state string) int {
	switch {
	case strings.EqualFold(state, "completed"):
		return 3
	case strings.EqualFold(state, "in_progress"):
		return 2
	case strings.EqualFold(state, "queued"):
		return 1
	}
	return 0
}

func lockReadinessChecks(ctx context.Context, tx pgx.Tx, repo, sha string) error {
	_, err := advisorystore.LockMergeWindowReadinessCheck(repo, sha).Exec(ctx, tx)
	return err
}

func writeRecentReadinessChecks(ctx context.Context, tx pgx.Tx, repo string, checks []windowReadinessStatus) error {
	if len(checks) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		insert into merge_window_readiness_check_runs (repo, sha, name, app, recorded_at, witness)
		select $1, item->>'sha', item->>'context', coalesce((item->>'app')::bigint, 0), clock_timestamp(), item
		from jsonb_array_elements($2::jsonb) as checks(item)
		on conflict (repo, sha, name, app) do update
		set recorded_at = excluded.recorded_at, witness = excluded.witness`, repo, checks)
	return err
}

func recordRecentReadinessCheck(ctx context.Context, tx pgx.Tx, repo string, s windowReadinessStatus) error {
	if err := lockReadinessChecks(ctx, tx, repo, s.SHA); err != nil {
		return err
	}
	var old windowReadinessStatus
	err := tx.QueryRow(ctx, `select witness from merge_window_readiness_check_runs
		where repo = $1 and sha = $2 and name = $3 and app = $4`, repo, s.SHA, s.Context, s.App).Scan(&old)
	switch {
	case err == pgx.ErrNoRows || err == nil && s.supersedes(old):
		return writeRecentReadinessChecks(ctx, tx, repo, []windowReadinessStatus{s})
	default:
		return err
	}
}

func recentReadinessChecks(ctx context.Context, tx pgx.Tx, repo string, o *mergewindow.GitHubReadiness) ([]windowReadinessStatus, error) {
	if o == nil || o.Rules == nil {
		return nil, nil
	}
	if err := lockReadinessChecks(ctx, tx, repo, o.Head); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select witness from merge_window_readiness_check_runs
		where repo = $1 and sha = $2 order by sha, name, app`, repo, o.Head)
	if err != nil {
		return nil, err
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[windowReadinessStatus])
	if err != nil {
		return nil, err
	}
	index := make(map[windowReadinessCheckKey]int, len(held))
	for i, s := range held {
		index[s.key()] = i
	}
	var changed map[windowReadinessCheckKey]windowReadinessStatus
	if set := o.HeadChecks; set != nil {
		for _, g := range set.Contexts {
			if g.Run == 0 {
				continue
			}
			s := windowReadinessStatus{SHA: set.Commit, Context: g.Name, App: g.App, Run: g.Run,
				State: g.State, Conclusion: g.Conclusion, At: g.At}
			key := s.key()
			if i, ok := index[key]; ok {
				if !s.supersedes(held[i]) {
					continue
				}
				held[i] = s
			} else {
				index[key] = len(held)
				held = append(held, s)
			}
			if changed == nil {
				changed = make(map[windowReadinessCheckKey]windowReadinessStatus)
			}
			changed[key] = s
		}
	}
	if len(changed) != 0 {
		writes := make([]windowReadinessStatus, 0, len(changed))
		for _, s := range changed {
			writes = append(writes, s)
		}
		if err := writeRecentReadinessChecks(ctx, tx, repo, writes); err != nil {
			return nil, err
		}
	}
	return held, nil
}

func (f *windowReadinessFence) rememberStatus(s windowReadinessStatus) bool {
	at := slices.IndexFunc(f.Statuses, func(h windowReadinessStatus) bool { return h.key() == s.key() })
	switch {
	case at < 0:
		f.Statuses = append(f.Statuses, s)
	case s.supersedes(f.Statuses[at]):
		f.Statuses[at] = s
	default:
		return false
	}
	return true
}

// windowReadinessFence holds what status and review events said about a pull request until a GitHub
// read proves it. A review event makes the review fact unread (github_readiness_invalidated_at), and
// a read that started after it proves it (storeReadinessSubject), with one exception, as the reader
// reads no review (spec v190): a change request stands in ChangeRequests until an event of its
// reviewer lifts it (recordChangeRequest), and while any stands, a read that answers a review
// decision other than CHANGES_REQUESTED leaves the review fact unread, as a decision that lags the
// events does. No time and no read lifts one: it fails closed. Lifts keeps each reviewer's latest
// approval or dismissal, so a change request that GitHub took no later than it, delivered after it,
// holds nothing. GitHub keeps a change request across pushes, so ChangeRequests and Lifts outlive
// the head (atHead). The fences of the release before this one keep change requests and dismissals
// in another form (change_requests, dismissals): decoding such a fence seeds the change requests
// that stand there (UnmarshalJSON), and the fence is written without those keys, so the seed runs
// once. That release lost track of some dismissals and approvals, so a seeded change request is not
// confirmed (Seeded) until one read of its pull request's reviews settles it (settleSeeded), the one
// review read (settleSeededChangeRequests). Retry marks facts that a read left uncovered after an
// invalidation, or where a Legion task subject waits for GitHub's conflict result, which the
// readiness repair reads again with no event to come: Retries counts such reads in a row, and
// RetryAt, on the repair's clock, is the earliest time the repair reads them again
// (windowReadinessRetry, windowConflictRetry).
type windowReadinessFence struct {
	Head           string                      `json:"head,omitempty"`
	Statuses       []windowReadinessStatus     `json:"statuses,omitempty"`
	ChangeRequests []windowReadinessReviewMark `json:"review_holds,omitempty"`
	Lifts          []windowReadinessReviewMark `json:"review_lifts,omitempty"`
	Retry          bool                        `json:"retry,omitempty"`
	Retries        int                         `json:"retries,omitempty"`
	RetryAt        time.Time                   `json:"retry_at,omitzero"`
}

// windowReadinessReviewMark is a review the fence keeps: a change request that stands, or a
// reviewer's latest approval or dismissal. Its reviewer is their lowercased login and GitHub node
// ID, and the review its ID, node ID where known, and the time GitHub took it. Seeded marks a
// change request seeded from the fence of the release before that no read of its pull request's
// reviews has settled yet.
type windowReadinessReviewMark struct {
	Reviewer   string    `json:"reviewer"`
	ReviewerID string    `json:"reviewer_id,omitempty"`
	Review     int64     `json:"review,omitempty"`
	ReviewNode string    `json:"review_node,omitempty"`
	At         time.Time `json:"at,omitzero"`
	Seeded     bool      `json:"seeded,omitempty"`
}

// by is whether m and o are of the same reviewer: by GitHub node ID where both have one, which a
// rename keeps, and by login otherwise.
func (m windowReadinessReviewMark) by(o windowReadinessReviewMark) bool {
	if m.ReviewerID != "" && o.ReviewerID != "" {
		return m.ReviewerID == o.ReviewerID
	}
	return m.Reviewer != "" && m.Reviewer == o.Reviewer
}

func (m windowReadinessReviewMark) same(o windowReadinessReviewMark) bool {
	return m.Reviewer == o.Reviewer && m.ReviewerID == o.ReviewerID && m.Review == o.Review && m.At.Equal(o.At)
}

// notAfter is whether GitHub took m no later than l, by time and then by review ID, so l, an
// approval or dismissal, lifts m: a review taken before a change request, such as an earlier
// approval that a late delivery or a dismissal names, lifts nothing. A review with no time lifts
// only a change request with none.
func (m windowReadinessReviewMark) notAfter(l windowReadinessReviewMark) bool {
	if m.At.IsZero() {
		return true
	}
	return !l.At.IsZero() && (l.At.After(m.At) || l.At.Equal(m.At) && l.Review >= m.Review)
}

// recordChangeRequest keeps the review event p in f: a change request stands for its reviewer, and
// only that reviewer's approval, or the dismissal of their review, at or after it lifts it. It
// answers whether the event changed f.ChangeRequests (holds), and whether it changed f at all
// (kept). An event that names no reviewer keeps nothing.
func (f *windowReadinessFence) recordChangeRequest(p map[string]string) (holds, kept bool) {
	e := windowReadinessReviewMark{Reviewer: strings.ToLower(p["author"]), ReviewerID: p["review_author_node_id"]}
	if e.Reviewer == "" && e.ReviewerID == "" {
		return false, false
	}
	e.Review, _ = strconv.ParseInt(p["review_id"], 10, 64)
	if at := envelopeTime(p["submitted_at"]); at != nil {
		e.At = at.UTC()
	}
	switch {
	case p["action"] == "dismissed" || strings.EqualFold(p["state"], "approved"):
		return f.lift(e)
	case strings.EqualFold(p["state"], "changes_requested"):
		holds = f.hold(e)
		return holds, holds
	}
	return false, false
}

// lift keeps the approval or dismissal e: it lifts each change request of its reviewer that GitHub
// took no later than it, and stays as the reviewer's latest, so such a change request delivered
// after it holds nothing.
func (f *windowReadinessFence) lift(e windowReadinessReviewMark) (holds, kept bool) {
	n := len(f.ChangeRequests)
	f.ChangeRequests = slices.DeleteFunc(f.ChangeRequests, func(m windowReadinessReviewMark) bool { return e.by(m) && m.notAfter(e) })
	holds = len(f.ChangeRequests) != n
	found := false
	for i, l := range f.Lifts {
		if !e.by(l) {
			continue
		}
		found = true
		if l.notAfter(e) && !l.same(e) {
			f.Lifts[i], kept = e, true
		}
	}
	if !found {
		f.Lifts, kept = append(f.Lifts, e), true
	}
	return holds, holds || kept
}

// hold keeps the change request e, unless its reviewer's approval or dismissal at or after it came
// first. It replaces an earlier change request of the same reviewer. It answers whether it changed
// f.ChangeRequests.
func (f *windowReadinessFence) hold(e windowReadinessReviewMark) bool {
	if slices.ContainsFunc(f.Lifts, func(l windowReadinessReviewMark) bool { return e.by(l) && e.notAfter(l) }) {
		return false
	}
	i := slices.IndexFunc(f.ChangeRequests, e.by)
	if i < 0 {
		f.ChangeRequests = append(f.ChangeRequests, e)
		return true
	}
	if old := f.ChangeRequests[i]; old.same(e) || !old.notAfter(e) {
		return false
	}
	f.ChangeRequests[i] = e
	return true
}

// windowReadinessEarlierReviewRef and windowReadinessEarlierChangeRequest are the forms in which
// the fences of the release before this one keep dismissals (dismissals) and change requests
// (change_requests). Of a change request's replacement, its reviewer's later approval, only
// whether it has one counts.
type windowReadinessEarlierReviewRef struct {
	Node   string `json:"node"`
	Commit string `json:"commit"`
}

type windowReadinessEarlierChangeRequest struct {
	windowReadinessEarlierReviewRef
	ID          int64     `json:"id"`
	Reviewer    string    `json:"reviewer"`
	ReviewerID  string    `json:"reviewer_id,omitempty"`
	At          time.Time `json:"at"`
	Replacement *struct{} `json:"replacement,omitempty"`
}

// mark is r as a change request this release holds, not confirmed (Seeded).
func (r windowReadinessEarlierChangeRequest) mark() windowReadinessReviewMark {
	return windowReadinessReviewMark{Reviewer: strings.ToLower(r.Reviewer), ReviewerID: r.ReviewerID, Review: r.ID, ReviewNode: r.Node,
		At: r.At.UTC(), Seeded: true}
}

// UnmarshalJSON decodes a fence, and where it is one of the release before this one, keeps the
// change requests that stand there, not confirmed (Seeded): each reviewer's latest, unless its
// reviewer's later approval replaced it or the fence holds its dismissal. This release writes
// neither of those keys, so a change request that an event or a read of reviews lifts here is not
// seeded again.
func (f *windowReadinessFence) UnmarshalJSON(data []byte) error {
	type fence windowReadinessFence
	var v struct {
		fence
		Requests   []windowReadinessEarlierChangeRequest `json:"change_requests"`
		Dismissals []windowReadinessEarlierReviewRef     `json:"dismissals"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*f = windowReadinessFence(v.fence)
	var latest []windowReadinessEarlierChangeRequest
	for _, r := range v.Requests {
		m := r.mark()
		if m.Reviewer == "" && m.ReviewerID == "" {
			continue
		}
		switch i := slices.IndexFunc(latest, func(o windowReadinessEarlierChangeRequest) bool { return o.mark().by(m) }); {
		case i < 0:
			latest = append(latest, r)
		case latest[i].mark().notAfter(m):
			latest[i] = r
		}
	}
	for _, r := range latest {
		if r.Replacement == nil && !slices.Contains(v.Dismissals, r.windowReadinessEarlierReviewRef) {
			f.hold(r.mark())
		}
	}
	return nil
}

// seeded is whether f holds a change request seeded from the fence of the release before that no
// read of its pull request's reviews has settled.
func (f *windowReadinessFence) seeded() bool {
	return slices.ContainsFunc(f.ChangeRequests, func(h windowReadinessReviewMark) bool { return h.Seeded })
}

// settleSeeded keeps what GitHub's reviews of the pull request answer of each seeded change
// request: one that a review lifts (lifts) goes, and each other stands, confirmed, so no later read
// asks again. Where GitHub listed only its latest reviews (all is false) and not a seeded change
// request's own review, the reviews answer nothing of it: settleSeeded changes nothing and answers
// false, so the next read asks again. It answers false where f holds no seeded change request.
func (f *windowReadinessFence) settleSeeded(reviews []windowReadinessGitHubReview, all bool) bool {
	if !f.seeded() || !all && slices.ContainsFunc(f.ChangeRequests, func(h windowReadinessReviewMark) bool {
		return h.Seeded && !slices.ContainsFunc(reviews, func(g windowReadinessGitHubReview) bool { return g.is(h) })
	}) {
		return false
	}
	f.ChangeRequests = slices.DeleteFunc(f.ChangeRequests, func(h windowReadinessReviewMark) bool {
		return h.Seeded && slices.ContainsFunc(reviews, func(g windowReadinessGitHubReview) bool { return g.lifts(h) })
	})
	for i := range f.ChangeRequests {
		f.ChangeRequests[i].Seeded = false
	}
	return true
}

// windowReadinessGitHubReview is a review of a pull request as GitHub lists it (readSeededReviews).
type windowReadinessGitHubReview struct {
	Node      string     `json:"id"`
	ID        int64      `json:"databaseId"`
	State     string     `json:"state"`
	Submitted *time.Time `json:"submittedAt"`
	Author    *struct {
		Login string `json:"login"`
		ID    string `json:"id"`
	} `json:"author"`
}

// is whether g is the review of the change request h, by node ID or by ID.
func (g windowReadinessGitHubReview) is(h windowReadinessReviewMark) bool {
	return g.Node != "" && g.Node == h.ReviewNode || g.ID > 0 && g.ID == h.Review
}

// lifts is whether g lifts the change request h: g is h's review, dismissed, or an approval of h's
// reviewer, by node ID and otherwise by login, that GitHub took after h (notAfter).
func (g windowReadinessGitHubReview) lifts(h windowReadinessReviewMark) bool {
	switch g.State {
	case "DISMISSED":
		return g.is(h)
	case "APPROVED":
		if g.Author == nil || g.Submitted == nil {
			return false
		}
		approval := windowReadinessReviewMark{Reviewer: strings.ToLower(g.Author.Login), ReviewerID: g.Author.ID, Review: g.ID, At: g.Submitted.UTC()}
		return approval.by(h) && h.notAfter(approval)
	}
	return false
}

// atHead moves f to head: what status events said of another head asks nothing of it. The change
// requests and the reviewers' lifts stay, as GitHub keeps change requests across pushes.
func (f *windowReadinessFence) atHead(head string) {
	if f.Head != head {
		f.Head, f.Statuses, f.Retries, f.RetryAt = head, nil, 0, time.Time{}
	}
}

func (f *windowReadinessFence) applyChecks(o *mergewindow.GitHubReadiness, recent []windowReadinessStatus, own mergewindow.AdmissionProducer) {
	var apps map[string][]int64
	if o.Rules != nil {
		apps = o.Rules.Checks.CheckApps
	}
	for _, s := range recent {
		if s.SHA == o.Head && s.requiredBy(o.Rules, nil, nil) && !s.countsForNothing(own, apps) {
			f.rememberStatus(s)
		}
	}
	// Required checks count at the head alone: a status the fence kept at another commit, as GitHub's
	// test merge before they did, asks nothing of this read, nor does a result the admission counts
	// for nothing, as a run of the window's own check.
	remaining := f.Statuses[:0]
	head := o.HeadChecks
	for _, want := range f.Statuses {
		if want.SHA != o.Head || want.countsForNothing(own, apps) {
			continue
		}
		if o.Rules != nil && !want.requiredBy(o.Rules, nil, nil) {
			continue
		}
		remaining = append(remaining, want)
		if o.Rules != nil && !want.answeredBy(head) {
			o.HeadChecks = nil
		}
	}
	f.Statuses = remaining
}

func (s windowReadinessStatus) requiredBy(rules *mergewindow.GitHubReadinessRules, required []string, apps map[string][]int64) bool {
	if rules != nil {
		required, apps = rules.Required, rules.Checks.CheckApps
	}
	pins := apps[s.Context]
	return slices.Contains(required, s.Context) && (s.Run == 0 || len(pins) == 0 || slices.Contains(pins, s.App))
}

// countsForNothing is whether the admission counts s for nothing (AdmissionProducer.CountsForNothing)
// under apps, the Apps the rules take each required check from: such a result, as a new run of the
// window's own check, asks nothing of the checks read at the head.
func (s windowReadinessStatus) countsForNothing(own mergewindow.AdmissionProducer, apps map[string][]int64) bool {
	return own.CountsForNothing(s.Context, s.App, apps[s.Context])
}

// readinessProducer is the producer whose own checks the readiness facts leave out, as the
// admission does whichever producer judges: merge-bot from MergeBotApp, and the window's check, by
// either name, from dispatchApp, Dispatch's own App, from which the window posts it.
func readinessProducer(dispatchApp int64) mergewindow.AdmissionProducer {
	return mergewindow.AdmissionProducer{DispatchApp: dispatchApp}
}

func (s windowReadinessStatus) answeredBy(set *mergewindow.GitHubReadinessChecks) bool {
	if set == nil || set.Commit != s.SHA {
		return false
	}
	return slices.ContainsFunc(set.Contexts, func(g mergewindow.GitHubCheckEvidence) bool {
		if g.Name != s.Context {
			return false
		}
		if s.Run == 0 {
			return !s.At.IsZero() && g.Run == 0 &&
				(g.At.After(s.At) || g.At.Equal(s.At) && strings.EqualFold(g.State, s.State))
		}
		if g.App != s.App || g.Run < s.Run {
			return false
		}
		if g.Run > s.Run {
			return true
		}
		if s.Rerequested {
			return !s.At.IsZero() && g.At.After(s.At)
		}
		if !s.At.IsZero() && g.At.Before(s.At) {
			return false
		}
		return strings.EqualFold(g.State, s.State) && (s.Conclusion == "" || strings.EqualFold(g.Conclusion, s.Conclusion)) ||
			readinessRunPhase(g.State) > readinessRunPhase(s.State)
	})
}

func invalidateWindowReadiness(ctx context.Context, tx pgx.Tx, source windowSource) error {
	p := source.p
	kind := p["kind"]
	number, _ := strconv.Atoi(p["number"])
	var branch, sha, contextName string
	if status := source.readinessStatus; status != nil {
		kind, sha, contextName = "status", status.SHA, status.Context
	}
	if source.owes != "" {
		kind, number = "unread", source.number
	}
	switch kind {
	case "review":
		if p["action"] != "dismissed" && !strings.EqualFold(p["state"], "approved") && !strings.EqualFold(p["state"], "changes_requested") {
			return nil
		}
		sha = p["head_sha"]
		if number > 0 && sha != "" {
			if _, err := tx.Exec(ctx, windowFactsInsert, source.repo, number, sha); err != nil {
				return err
			}
		}
		if p["action"] == "dismissed" {
			// GitHub keeps an approval at an earlier commit across pushes, so its dismissal
			// matters whichever head the event names.
			sha = ""
		}
	case "pr":
		switch p["action"] {
		case "opened", "reopened", "synchronize", "edited", "converted_to_draft", "ready_for_review", "closed", "review_requested", "review_request_removed":
		default:
			return nil
		}
	case "push":
		var ok bool
		branch, ok = strings.CutPrefix(p["ref"], "refs/heads/")
		if !ok || branch == "" {
			return nil
		}
		var recorded bool
		if err := tx.QueryRow(ctx, `select exists(select from merge_window_repositories
			where repo = $1 and default_branch = $2 and base_sha = $3)`, source.repo, branch, p["after"]).Scan(&recorded); err != nil {
			return err
		}
		if recorded {
			if err := advanceWindowTaskBase(ctx, tx, source.repo, branch, p["before"], p["after"], envelopeTime(p["pushed_at"])); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `select pg_notify($2, '') where exists (`+windowReadinessLandingMembers+`)`,
				source.repo, MergeWindowRefreshChannel)
			return err
		}
	case "checks":
		sha = p["sha"]
		if sha == "" || number <= 0 {
			return nil
		}
	case "status":
		if s := source.readinessStatus; s.Run > 0 {
			if err := recordRecentReadinessCheck(ctx, tx, source.repo, *s); err != nil {
				return err
			}
		}
	case "unread":
	default:
		return nil
	}
	if number == 0 && kind != "push" && kind != "status" {
		return nil
	}
	// GitHub keeps a change request across pushes (windowReadinessFence.ChangeRequests), so a review
	// event reaches the pull request's facts whichever head it names, to keep or lift its reviewer's
	// change request there, and to keep the reviewer's approval or dismissal, which lifts a change
	// request delivered after it. Otherwise it makes the review fact unread only at the head it names.
	rowsHead := sha
	if kind == "review" {
		rowsHead = ""
	}
	// Before a pull request's first observation (bootstrap) the rules recorded on the repository's
	// row say which statuses can make a read due, while they are read: a ruleset wake makes them
	// unread (reviews_read) until the window records the rules GitHub applies now, and until then
	// the intake keeps every status, as it does where no rules are known.
	rows, err := tx.Query(ctx, `select f.number, f.head_sha, v.observation, f.github_readiness_fence,
			proof.verified,
			case when proof.bootstrap and w.reviews_read then w.required_checks end,
			case when proof.bootstrap and w.reviews_read then w.required_check_apps end
		from pull_request_window_facts f
		cross join lateral (select f.github_readiness->>'head' as head) as seen
		cross join lateral (select case when $5 = '' or $4 = seen.head
			then f.github_readiness end as observation) v
		left join merge_window_repositories w on $5 <> '' and w.repo = f.repo
		cross join lateral (
			select coalesce(v.observation->'rules'->>'ref' =
				workflow_task_readiness_policy_ref(v.observation->>'base_ref', seen.head, f.stack_head, f.stack_base, f.stack_base_ref), false) as verified,
				(f.github_readiness is null and w.merge_queue is not null and exists (
					select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number
					and h.head_sha = f.head_sha and h.base_ref = w.default_branch and h.state = 'open'
				)) as bootstrap
		) proof
		where f.repo = $1 and ($2 = 0 or f.number = $2)
		and ($3 = '' or f.github_readiness->>'base_ref' = $3)
		and ($4 = '' or $4 in (f.head_sha, seen.head))
		and ($5 = '' or (v.observation->>'non_candidate' is distinct from 'true' and
			case when proof.verified then v.observation->'rules'->'required' ? $5
				when proof.bootstrap then not w.reviews_read or $5 = any(w.required_checks)
				else true end))
		order by f.number for update of f`, source.repo, number, branch, rowsHead, contextName)
	if err != nil {
		return err
	}
	type held struct {
		number   int
		head     string
		o        *mergewindow.GitHubReadiness
		f        *windowReadinessFence
		verified bool
		required []string
		apps     map[string][]int64
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (held, error) {
		var h held
		err := row.Scan(&h.number, &h.head, &h.o, &h.f, &h.verified, &h.required, &h.apps)
		return h, err
	})
	if err != nil {
		return err
	}
	if kind == "push" {
		after := p["after"]
		if commitid.Zero(after) {
			after = ""
		}
		if err := advanceWindowTaskBase(ctx, tx, source.repo, branch, p["before"], after, envelopeTime(p["pushed_at"])); err != nil {
			return err
		}
	}
	changed := false
	for _, h := range found {
		invalidate := true
		if kind == "review" {
			if h.f == nil {
				h.f = &windowReadinessFence{Head: h.head}
			}
			holds, kept := h.f.recordChangeRequest(p)
			switch {
			case sha == "" || h.head == sha || holds:
				h.f.atHead(h.head)
			case !kept:
				continue
			default:
				invalidate = false
			}
		} else {
			if h.o != nil {
				h.head = h.o.Head
			}
			if h.f == nil {
				h.f = &windowReadinessFence{Head: h.head}
			}
			if kind == "status" && h.o == nil {
				h.f.atHead(h.head)
			}
		}
		switch kind {
		case "review":
			if h.o != nil && invalidate {
				h.o.Review = ""
				h.o.NonCandidate = false
			}
		case "checks":
			if h.o == nil {
				continue
			}
			var settlement, view []byte
			if err := tx.QueryRow(ctx, `select (select settlement from pull_request_window_checks
				where repo = $1 and number = $2 and head_sha = $3), (select settlement from pull_request_event_window_checks
				where repo = $1 and number = $2 and head_sha = $3 and (select serving from ci_lane_serving))`,
				source.repo, h.number, h.head).Scan(&settlement, &view); err != nil {
				return err
			}
			if readinessChecksNotBehind(h.o.HeadChecks, h.o.Rules, settlement, view, readinessProducer(source.dispatchApp)) {
				continue
			}
			h.o.HeadChecks = nil
		case "status":
			s := *source.readinessStatus
			// The observation is held only where the status names its head (seen.head), so a
			// verified status is one at the head, where required checks count.
			var rules *mergewindow.GitHubReadinessRules
			var checks *mergewindow.GitHubReadinessChecks
			if h.verified {
				rules, checks = h.o.Rules, h.o.HeadChecks
			}
			known := h.verified || h.required != nil
			if known && !s.requiredBy(rules, h.required, h.apps) {
				continue
			}
			apps := h.apps
			if rules != nil {
				apps = rules.Checks.CheckApps
			}
			// A result the admission counts for nothing, as a run of the window's own check, asks
			// nothing of the checks read at the head: the intake keeps neither it nor a read due.
			if s.countsForNothing(readinessProducer(source.dispatchApp), apps) {
				continue
			}
			// Keep the delivery while rules are unread, but only a known
			// required check can make a targeted readiness read due.
			invalidate = known && !s.answeredBy(checks)
			if !h.f.rememberStatus(s) {
				continue
			}
			if h.o != nil && invalidate && s.SHA == h.head {
				h.o.HeadChecks = nil
			}
		case "push":
			if h.o != nil {
				h.o.Conflict = "UNKNOWN"
				h.o.NonCandidate = false
			}
		default:
			if h.o != nil {
				h.o.Conflict, h.o.Review, h.o.HeadChecks = "UNKNOWN", "", nil
				h.o.NonCandidate = false
			}
		}
		if _, err := tx.Exec(ctx, `update pull_request_window_facts set github_readiness = $3, github_readiness_fence = $4,
			github_readiness_invalidated_at = case when $5 then clock_timestamp() else github_readiness_invalidated_at end
			where repo = $1 and number = $2`, source.repo, h.number, h.o, h.f, invalidate); err != nil {
			return err
		}
		changed = changed || invalidate
	}
	if !changed {
		return nil
	}
	_, err = tx.Exec(ctx, `select pg_notify($1, ''), pg_notify($2, '')`, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
	return err
}
