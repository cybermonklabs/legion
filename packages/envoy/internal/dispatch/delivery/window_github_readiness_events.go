package delivery

import (
	"context"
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
// events does. No time and no read lifts one: it fails closed. GitHub keeps a change request across
// pushes, so ChangeRequests outlive the head (atHead). Its key is not change_requests, which the
// fences of earlier releases hold in another form, never cleared there. Retry marks facts that a
// read left uncovered after an invalidation, or where a Legion task subject waits for GitHub's
// conflict result, which the readiness repair reads again with no event to come: Retries counts such
// reads in a row, and RetryAt, on the repair's clock, is the earliest time the repair reads them
// again (windowReadinessRetry, windowConflictRetry).
type windowReadinessFence struct {
	Head           string                         `json:"head,omitempty"`
	Statuses       []windowReadinessStatus        `json:"statuses,omitempty"`
	ChangeRequests []windowReadinessChangeRequest `json:"review_holds,omitempty"`
	Retry          bool                           `json:"retry,omitempty"`
	Retries        int                            `json:"retries,omitempty"`
	RetryAt        time.Time                      `json:"retry_at,omitzero"`
}

// windowReadinessChangeRequest is a change request that stands: its reviewer, by lowercased login,
// and the GitHub review that made it, by its ID and the time GitHub took it.
type windowReadinessChangeRequest struct {
	Reviewer string    `json:"reviewer"`
	Review   int64     `json:"review,omitempty"`
	At       time.Time `json:"at,omitzero"`
}

// notAfter is whether w is not later than the review that GitHub took at at with the ID id, so
// that review's approval or dismissal lifts w: a review taken before the change request, such as
// an earlier approval that a late delivery or a dismissal names, lifts nothing. A review with no
// time lifts only a change request with none.
func (w windowReadinessChangeRequest) notAfter(at *time.Time, id int64) bool {
	if w.At.IsZero() {
		return true
	}
	return at != nil && (at.After(w.At) || at.Equal(w.At) && id >= w.Review)
}

// recordChangeRequest keeps the review event p in f.ChangeRequests: a change request stands for its
// reviewer, and only that reviewer's approval, or the dismissal of their review, at or after it lifts
// it. A change request after another of the same reviewer replaces it. It answers whether the event
// changed f.ChangeRequests. An event that names no reviewer holds nothing.
func (f *windowReadinessFence) recordChangeRequest(p map[string]string) bool {
	reviewer := strings.ToLower(p["author"])
	if reviewer == "" {
		return false
	}
	id, _ := strconv.ParseInt(p["review_id"], 10, 64)
	at := envelopeTime(p["submitted_at"])
	i := slices.IndexFunc(f.ChangeRequests, func(w windowReadinessChangeRequest) bool { return w.Reviewer == reviewer })
	switch {
	case p["action"] == "dismissed" || strings.EqualFold(p["state"], "approved"):
		if i < 0 || !f.ChangeRequests[i].notAfter(at, id) {
			return false
		}
		f.ChangeRequests = slices.Delete(f.ChangeRequests, i, i+1)
		return true
	case strings.EqualFold(p["state"], "changes_requested"):
		w := windowReadinessChangeRequest{Reviewer: reviewer, Review: id}
		if at != nil {
			w.At = at.UTC()
		}
		if i < 0 {
			f.ChangeRequests = append(f.ChangeRequests, w)
			return true
		}
		if old := f.ChangeRequests[i]; old.Review == w.Review && old.At.Equal(w.At) || !old.notAfter(at, id) {
			return false
		}
		f.ChangeRequests[i] = w
		return true
	}
	return false
}

// atHead moves f to head: what status events said of another head asks nothing of it. The change
// requests stand, as GitHub keeps them across pushes.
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
	// change request there. Otherwise it makes the review fact unread only at the head it names.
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
			requests := h.f.recordChangeRequest(p)
			if sha != "" && h.head != sha && !requests {
				continue
			}
			h.f.atHead(h.head)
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
			if h.o != nil {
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
