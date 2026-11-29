package mergewindow

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// PassInterval is the longest the evaluator goes without a pass: the 15-minute rule
	// (GitHubReadBound) turns a repository unread with no event to wake it.
	PassInterval = 5 * time.Minute
	// PostsPerMinute is the most creates and patches of check runs a repository gets in any
	// minute; the rest wait for the next pass with room.
	PostsPerMinute = 60
	// questionsPerRequest is the most questions one request to the worker carries, its own bound.
	questionsPerRequest = 64
	// requestsAtOnce is the most requests to the worker one repository's pass has open at once.
	requestsAtOnce = 4
	// askTimeout bounds every question of one repository's pass, the worker's cold start included.
	askTimeout = 5 * time.Minute
	// verdictRowLife is how long a posted verdict of a head the window no longer judges is kept.
	verdictRowLife = 7 * 24 * time.Hour
)

// Evaluator is the merge window's evaluator: each pass loads each repository's snapshot (Load,
// delivery.LoadWindowSnapshot in the server), asks the conflict worker the questions the
// verdicts need, and posts the merge-window check run to each head whose verdict changed.
type Evaluator struct {
	Pool   *store.Pool
	Load   func(ctx context.Context, repo string, now time.Time) (Snapshot, error)
	GitHub *githubapp.Client
	Worker *conflicts.Client
	Repos  []string
	Log    *slog.Logger
	// Clock is the evaluator's time: clock.Real when nil. A test sets a clocktest.Fake.
	Clock clock.Clock

	mu sync.Mutex
	// posted is each repository's create and patch times within the last minute, the bound of
	// PostsPerMinute; seeded from merge_window_verdicts at the repository's first pass, so a
	// process that takes the lease over counts the minute's posts of the one before it.
	posted map[string][]time.Time
	// settled is each repository's snapshot fingerprint at its last pass that asked every
	// question and posted every verdict: a pass of the same snapshot does nothing.
	settled map[string]string
}

func (e *Evaluator) clock() clock.Clock {
	if e.Clock == nil {
		return clock.Real()
	}
	return e.Clock
}

func (e *Evaluator) log() *slog.Logger {
	if e.Log == nil {
		return slog.Default()
	}
	return e.Log
}

// Run runs e under the lease merge-window: at start, on each wake, and PassInterval after a pass
// at most, with two seconds at least between passes, however many wakes come.
func Run(ctx context.Context, e *Evaluator, leases duty.Leases, wakes ...<-chan struct{}) {
	wake := make(chan struct{}, 1)
	for _, w := range wakes {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case _, ok := <-w:
					if !ok {
						return
					}
					select {
					case wake <- struct{}{}:
					default:
					}
				}
			}
		}()
	}
	duty.RunWoken(ctx, duty.WokenLoop{Lease: "merge-window", Leases: leases, Logger: e.Log, Wake: wake, MinGap: 2 * time.Second, Clock: e.Clock, Pass: e.Pass})
}

// Pass judges and posts every repository once, and answers when the next pass is due: PassInterval
// from now, or sooner, when the bound of PostsPerMinute left a verdict to post.
func (e *Evaluator) Pass(ctx context.Context) time.Time {
	now := e.clock().Now()
	next := now.Add(PassInterval)
	for _, repo := range e.Repos {
		if due := e.repository(ctx, repo, now); !due.IsZero() && due.Before(next) {
			next = due
		}
	}
	return next
}

// passCost is what one repository's pass did, for its log line.
type passCost struct {
	heads, questions, answered, failed, carries, carryFailed int
	created, patched, deferred, refused                      int
}

// repository is one repository's pass at now. It answers when a verdict the post bound left
// waits for room, or the zero time.
func (e *Evaluator) repository(ctx context.Context, repo string, now time.Time) time.Time {
	log := e.log().With("repository", repo)
	s, err := e.Load(ctx, repo, now)
	if err != nil {
		log.Error("dispatch: merge window: read the window", "error", err)
		return time.Time{}
	}
	fingerprint := fingerprintOf(s)
	e.mu.Lock()
	prior, judged := e.settled[repo]
	settled := judged && prior == fingerprint && fingerprint != ""
	e.mu.Unlock()
	if settled {
		return time.Time{}
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		log.Error("dispatch: merge window: the repository is not owner/name")
		return time.Time{}
	}
	token, permissions, err := e.GitHub.RepositoryTokenWithPermissions(ctx, owner, name)
	if err != nil {
		log.Error("dispatch: merge window: mint the repository's token", "error", err)
		return time.Time{}
	}
	if permissions.Checks != "write" {
		log.Error("dispatch: merge window: the App's token cannot write check runs, so no verdict is posted; the App needs the Checks permission at write",
			"permission", "checks", "granted", permissions.Checks)
		return time.Time{}
	}
	var cost passCost
	complete := e.carry(ctx, repo, token, &s, &cost)
	answers, asked := e.ask(ctx, repo, token, s, &cost)
	complete = complete && asked
	verdicts := Evaluate(s, answers)
	cost.heads = len(verdicts)
	due, posted := e.post(ctx, log, repo, owner, name, token, verdicts, now, &cost)
	complete = complete && posted
	if complete {
		e.mu.Lock()
		if e.settled == nil {
			e.settled = map[string]string{}
		}
		e.settled[repo] = fingerprint
		e.mu.Unlock()
	}
	log.Info("dispatch: merge window pass", "heads", cost.heads, "questions", cost.questions, "answered", cost.answered,
		"unanswered", cost.failed, "carries", cost.carries, "carries_unanswered", cost.carryFailed, "created", cost.created,
		"patched", cost.patched, "deferred", cost.deferred, "refused", cost.refused, "github_unread", s.Unread)
	return due
}

// fingerprintOf is the hex SHA-256 of s: two passes of one snapshot judge alike.
func fingerprintOf(s Snapshot) string {
	encoded, err := json.Marshal(s)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// carry asks the worker, in one call, whether each approval not at its pull request's head
// carries to that head by forward merges of the base alone (R2), and fills each pull request's
// CarriedFrom. A pull request whose carry the worker did not answer, with no approval at its head
// and none carried, has its reviews unread: its readiness is not known. It answers whether every
// carry was answered.
func (e *Evaluator) carry(ctx context.Context, repo, token string, s *Snapshot, cost *passCost) bool {
	var pairs []conflicts.ForwardMergePair
	for _, p := range s.PullRequests {
		for _, a := range p.Approvals {
			pair := conflicts.ForwardMergePair{From: a.Commit, To: p.Head}
			if a.Commit != p.Head && !slices.Contains(pairs, pair) {
				pairs = append(pairs, pair)
			}
		}
	}
	cost.carries = len(pairs)
	if len(pairs) == 0 {
		return true
	}
	carried := map[conflicts.ForwardMergePair]bool{}
	answered := map[conflicts.ForwardMergePair]bool{}
	if e.Worker != nil {
		response, err := e.Worker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: repo, FetchToken: token, Base: s.BaseSHA, Pairs: pairs})
		if err != nil {
			e.log().Warn("dispatch: merge window: ask the conflict worker about forward merges", "repository", repo, "error", err)
		}
		for _, a := range response.Answers {
			if a.Error == "" {
				answered[a.Pair] = true
				carried[a.Pair] = a.ForwardMergeOnly
			}
		}
	}
	for i := range s.PullRequests {
		p := &s.PullRequests[i]
		standing, unanswered := false, false
		for _, a := range p.Approvals {
			pair := conflicts.ForwardMergePair{From: a.Commit, To: p.Head}
			switch {
			case a.Commit == p.Head:
				standing = true
			case answered[pair]:
				if p.CarriedFrom == nil {
					p.CarriedFrom = map[string]bool{}
				}
				p.CarriedFrom[a.Commit] = carried[pair]
				standing = standing || carried[pair]
			default:
				cost.carryFailed++
				unanswered = true
			}
		}
		// An approval that stands at the head, or carries to it, decides readiness whatever the
		// unanswered carries would have said.
		if unanswered && !standing && !slices.Contains(p.Unread, UnreadReviews) {
			p.Unread = append(slices.Clone(p.Unread), UnreadReviews)
		}
	}
	return cost.carryFailed == 0
}

// ask asks the worker every question the verdicts of s need, 64 to a request and four requests
// at once, within askTimeout, and answers the answers it got and whether it got every one. A
// repository whose GitHub facts are unread asks nothing: every verdict that needs an answer is
// Not judged whatever it is.
func (e *Evaluator) ask(ctx context.Context, repo, token string, s Snapshot, cost *passCost) (Answers, bool) {
	needed := Needed(s)
	cost.questions = len(needed)
	answers := Answers{}
	if s.Unread != "" || len(needed) == 0 {
		return answers, true
	}
	if e.Worker == nil {
		cost.failed = len(needed)
		return answers, false
	}
	ctx, cancel := e.clock().WithTimeout(ctx, askTimeout)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, requestsAtOnce)
	for batch := range slices.Chunk(needed, questionsPerRequest) {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			response, err := e.Worker.Conflicts(ctx, conflicts.Request{Repo: repo, FetchToken: token, Base: s.BaseSHA, Questions: batch})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				e.log().Warn("dispatch: merge window: ask the conflict worker", "repository", repo, "questions", len(batch), "error", err)
				return
			}
			for _, a := range response.Answers {
				answers[ConflictKey{Base: s.BaseSHA, Below: a.Question.Below, Head: a.Question.Head, Protected: a.Question.Protected}] = a
			}
		}()
	}
	wg.Wait()
	// An error answer is asked again at the next pass: the worker answers a stack that is not up
	// to date from its cache, and asks git again for any other.
	cost.failed = len(needed)
	for _, a := range answers {
		if a.Verdict != conflicts.VerdictError {
			cost.answered++
			cost.failed--
		}
	}
	return answers, cost.failed == 0
}

// verdictRow is a head's row of merge_window_verdicts.
type verdictRow struct {
	id                         int64
	conclusion, title, summary string
}

// post creates a check run for each head whose conclusion or title differs from its posted
// verdict, and patches the summary of each whose summary alone differs, failures first, within
// PostsPerMinute; a row is written only after GitHub answered. It answers when a deferred post
// has room, and whether every verdict that differed was posted.
func (e *Evaluator) post(ctx context.Context, log *slog.Logger, repo, owner, name, token string, verdicts []HeadVerdict, now time.Time, cost *passCost) (time.Time, bool) {
	rows, err := e.readVerdicts(ctx, repo)
	if err != nil {
		log.Error("dispatch: merge window: read the posted verdicts", "error", err)
		return time.Time{}, false
	}
	type change struct {
		verdict HeadVerdict
		summary string
		create  bool
		row     verdictRow
	}
	var changes []change
	for _, v := range verdicts {
		sum := summarySHA(v.Summary)
		row, ok := rows[v.Head]
		switch {
		case !ok || row.conclusion != v.Conclusion || row.title != v.Title:
			changes = append(changes, change{verdict: v, summary: sum, create: true})
		case row.summary != sum:
			changes = append(changes, change{verdict: v, summary: sum, row: row})
		}
	}
	// A failure holds a merge, so a hold is posted before a pass, and a new run before a patch.
	order := func(c change) int {
		weight := 0
		if c.verdict.Conclusion != "failure" {
			weight += 2
		}
		if !c.create {
			weight++
		}
		return weight
	}
	slices.SortStableFunc(changes, func(a, b change) int {
		return cmp.Or(cmp.Compare(order(a), order(b)), strings.Compare(a.verdict.Head, b.verdict.Head))
	})
	room, err := e.room(ctx, repo, now)
	if err != nil {
		log.Error("dispatch: merge window: read the minute's posts", "error", err)
		return time.Time{}, false
	}
	all := true
	for k, c := range changes {
		if room == 0 {
			cost.deferred = len(changes) - k
			return e.freedAt(repo), false
		}
		id := c.row.id
		if c.create {
			id, err = e.GitHub.CreateCheckRun(ctx, token, owner, name, githubapp.CheckRunPost{
				Name: CheckRunName, HeadSHA: c.verdict.Head, Conclusion: c.verdict.Conclusion,
				Title: c.verdict.Title, Summary: c.verdict.Summary, ExternalID: c.verdict.Head,
			})
		} else {
			err = e.GitHub.UpdateCheckRunOutput(ctx, token, owner, name, id, c.verdict.Title, c.verdict.Summary)
		}
		at := e.clock().Now()
		e.spend(repo, at)
		room--
		if err != nil {
			cost.refused++
			all = false
			log.Error("dispatch: merge window: post the check run", "head", c.verdict.Head, "create", c.create, "error", err)
			var limited *githubapp.RateLimitError
			if errors.As(err, &limited) {
				return time.Time{}, false
			}
			if !c.create {
				// A run GitHub no longer patches gets a new one at the next pass.
				if _, err := e.Pool.Exec(ctx, `delete from merge_window_verdicts where repo = $1 and head_sha = $2`, repo, c.verdict.Head); err != nil {
					log.Error("dispatch: merge window: forget a run GitHub refused to patch", "head", c.verdict.Head, "error", err)
				}
			}
			continue
		}
		if _, err := e.Pool.Exec(ctx, `
			insert into merge_window_verdicts (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at)
			values ($1, $2, $3, $4, $5, $6, $7)
			on conflict (repo, head_sha) do update set check_run_id = excluded.check_run_id, conclusion = excluded.conclusion,
				title = excluded.title, summary_sha256 = excluded.summary_sha256, posted_at = excluded.posted_at`,
			repo, c.verdict.Head, id, c.verdict.Conclusion, c.verdict.Title, c.summary, at); err != nil {
			all = false
			log.Error("dispatch: merge window: record the posted check run", "head", c.verdict.Head, "error", err)
			continue
		}
		if c.create {
			cost.created++
		} else {
			cost.patched++
		}
	}
	heads := make([]string, len(verdicts))
	for k, v := range verdicts {
		heads[k] = v.Head
	}
	if _, err := e.Pool.Exec(ctx, `delete from merge_window_verdicts where repo = $1 and not (head_sha = any($2::text[])) and posted_at < $3`,
		repo, heads, now.Add(-verdictRowLife)); err != nil {
		log.Error("dispatch: merge window: prune the posted verdicts", "error", err)
	}
	return time.Time{}, all
}

// summarySHA is the hex SHA-256 of a summary, as merge_window_verdicts keeps it.
func summarySHA(summary string) string {
	sum := sha256.Sum256([]byte(summary))
	return hex.EncodeToString(sum[:])
}

// readVerdicts is every posted verdict of repo, by head.
func (e *Evaluator) readVerdicts(ctx context.Context, repo string) (map[string]verdictRow, error) {
	rows, err := e.Pool.Query(ctx, `select head_sha, check_run_id, conclusion, title, summary_sha256 from merge_window_verdicts where repo = $1`, repo)
	if err != nil {
		return nil, err
	}
	byHead := map[string]verdictRow{}
	var head string
	var row verdictRow
	_, err = pgx.ForEachRow(rows, []any{&head, &row.id, &row.conclusion, &row.title, &row.summary}, func() error {
		byHead[head] = row
		return nil
	})
	return byHead, err
}

// room is how many posts repo may make now: PostsPerMinute less its posts of the minute before
// now.
func (e *Evaluator) room(ctx context.Context, repo string, now time.Time) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.posted == nil {
		e.posted = map[string][]time.Time{}
	}
	times, seeded := e.posted[repo]
	if !seeded {
		rows, err := e.Pool.Query(ctx, `select posted_at from merge_window_verdicts where repo = $1 and posted_at > $2 order by posted_at`, repo, now.Add(-time.Minute))
		if err != nil {
			return 0, err
		}
		if times, err = pgx.CollectRows(rows, pgx.RowTo[time.Time]); err != nil {
			return 0, err
		}
	}
	times = slices.DeleteFunc(times, func(at time.Time) bool { return !at.After(now.Add(-time.Minute)) })
	e.posted[repo] = times
	return max(PostsPerMinute-len(times), 0), nil
}

// freedAt is when the oldest post of repo's minute leaves it, and with it room for one more.
func (e *Evaluator) freedAt(repo string) time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.posted[repo][0].Add(time.Minute)
}

// spend counts one post of repo at at.
func (e *Evaluator) spend(repo string, at time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.posted[repo] = append(e.posted[repo], at)
}
