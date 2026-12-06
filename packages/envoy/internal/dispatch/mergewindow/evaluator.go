package mergewindow

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/buildversion"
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
	// The merge window's check-write attempts share these rolling installation bounds.
	PostsPerMinute = 60
	PostsPerHour   = 400
	// questionsPerRequest is the most questions one request to the worker carries, its own bound.
	questionsPerRequest = 64
	// requestsAtOnce is the most requests to the worker one repository's pass has open at once.
	requestsAtOnce = 4
	// askTimeout bounds every question of one repository's pass, the worker's cold start included.
	askTimeout = 5 * time.Minute
	// verdictRowLife is how long a posted verdict of a head the window no longer judges is kept.
	verdictRowLife = 7 * 24 * time.Hour
	// verdictRules names the rules a pass judges and posts by: Evaluate, Ready, CompareRank,
	// BuildSnapshot and the check run's copy. Raise it on any change to them. A stamped build is a
	// new identity at each release on its own (Evaluator.Build); an unstamped one, a test's or a
	// build from a changed checkout, has only this and conflicts.MethodVersion to tell it apart.
	verdictRules = 4
)

// connectionBuild is this binary's build, read once: the commit the image build stamps.
var connectionBuild = sync.OnceValue(buildversion.ConnectionBuild)

// Evaluator is the merge window's evaluator: each pass loads each repository's snapshot (Load,
// delivery.Attributor.LoadWindowSnapshot in the server), asks the conflict worker the questions the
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
	// Build names the build whose rules judge, which each pass's completed input is of
	// (fingerprintOf): buildversion.ConnectionBuild, the stamped commit, when empty, so a release
	// judges every repository again once. A test sets it to stand for another release.
	Build string

	mu               sync.Mutex
	fetchTokens      map[string]repositoryToken
	checkTokens      map[string]repositoryToken
	permissionLogged map[string]bool
	work             map[string]*workerMemo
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
	gate := &publicationLease{Leases: leases}
	duty.RunWoken(ctx, duty.WokenLoop{Lease: "merge-window", Leases: gate, Logger: e.Log, Wake: wake, MinGap: 2 * time.Second, Retry: 2 * time.Second, Clock: e.Clock,
		Pass: func(ctx context.Context) time.Time { return e.pass(ctx, gate.conn) }})
}

// Pass judges and posts every repository once, and answers when the next pass is due: PassInterval
// from now, or sooner, when the bound of PostsPerMinute left a verdict to post.
func (e *Evaluator) Pass(ctx context.Context) time.Time {
	next := e.clock().Now().Add(2 * time.Second)
	// The journal uses the exact session holding this gate. Losing the advisory-lock
	// session cannot turn a later pooled connection into authority to finish this pass.
	gate := &publicationLease{Leases: e.Pool}
	duty.Exclusive(ctx, e.log(), gate, "merge-window", time.Time{}, 0, func(ctx context.Context) { next = e.pass(ctx, gate.conn) })
	return next
}

func (e *Evaluator) pass(ctx context.Context, lease *pgxpool.Conn) time.Time {
	now := e.clock().Now()
	next := now.Add(PassInterval)
	reads := publicationReadBudget{remaining: publicationReadsPerPass}
	olderWorker := false
	for _, repo := range e.Repos {
		if due := e.repository(ctx, lease, repo, e.clock().Now(), &reads, &olderWorker); !due.IsZero() && due.Before(next) {
			next = due
		}
	}
	return next
}

// passCost is what one repository's pass did, for its log line.
type passCost struct {
	heads, questions, answered, failed, carries, carryFailed int
	created, patched, deferred, refused                      int

	// kept counts the heads a queue stay kept their published run at, withheld those it left
	// with no run because none was published there.
	kept, withheld int

	requests githubapp.RequestCounter
}

// repository is one repository's pass at now. It answers when a verdict the post bound left
// waits for room, or the zero time.
func (e *Evaluator) repository(ctx context.Context, lease *pgxpool.Conn, repo string, now time.Time, reads *publicationReadBudget, olderWorker *bool) (due time.Time) {
	log := e.log().With("repository", repo)
	s, err := e.Load(ctx, repo, now)
	if err != nil {
		log.Error("dispatch: merge window: read the window", "error", err)
		return time.Time{}
	}
	build := e.Build
	if build == "" {
		build = connectionBuild()
	}
	fingerprint := fingerprintOf(build, s)
	heads := slices.Clone(s.MergeGroups)
	for _, p := range s.PullRequests {
		heads = append(heads, p.Head)
	}
	state, err := e.readPass(ctx, lease, repo, heads, now)
	if err != nil {
		log.Error("dispatch: merge window: read the completed input", "error", err)
		return now.Add(time.Minute)
	}
	if fingerprint != "" && state.completed == fingerprint && !state.observe {
		return time.Time{}
	}
	if state.pending == fingerprint && now.Before(state.retryAt) {
		return state.retryAt
	}
	// Committed before the first possible write to GitHub, not after it. A failed pass
	// can never leave the old completed input authorizing a later skip.
	if _, err := lease.Exec(ctx, `insert into merge_window_passes (repo, pending) values ($1,$2)
		on conflict (repo) do update set completed = '', pending = excluded.pending, retry_at = null,
		failures = case when merge_window_passes.pending = excluded.pending then merge_window_passes.failures else 0 end`, repo, fingerprint); err != nil {
		log.Error("dispatch: merge window: invalidate the completed input", "error", err)
		return now.Add(time.Minute)
	}
	complete := false
	if state.pending != fingerprint {
		state.failures = 0
	}
	defer func() { due = e.finishPass(lease, repo, fingerprint, complete, due, state.failures) }()
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		log.Error("dispatch: merge window: the repository is not owner/name")
		return time.Time{}
	}
	// Before the pass's first request. Every GitHub call of the repository runs on this context
	// or one derived from it: the token mints, conflict-merge accounts, check-run writes and,
	// through post's own read context, the App identity and check-run reads.
	var cost passCost
	ctx = cost.requests.Observe(ctx, repo)
	// The pass line is written on every return from here on, so a pass whose check-token mint
	// fails still logs the requests the mint made. Its other counts are zero.
	defer func() {
		log.Info("dispatch: merge window pass", "heads", cost.heads, "questions", cost.questions, "answered", cost.answered,
			"unanswered", cost.failed, "carries", cost.carries, "carries_unanswered", cost.carryFailed, "created", cost.created,
			"patched", cost.patched, "deferred", cost.deferred, "refused", cost.refused, "queue_stays_kept", cost.kept,
			"queue_stays_withheld", cost.withheld, "github_unread", s.Unread, "requests", cost.requests.Counts())
	}()
	token, err := e.repoToken(ctx, owner, name, repo, &e.checkTokens, e.GitHub.RepositoryChecksToken)
	if err != nil {
		if errors.Is(err, githubapp.ErrNoChecksWrite) {
			e.mu.Lock()
			if e.permissionLogged == nil {
				e.permissionLogged = map[string]bool{}
			}
			seen := e.permissionLogged[repo]
			e.permissionLogged[repo] = true
			e.mu.Unlock()
			if !seen {
				log.Error("dispatch: merge window: the App cannot write check runs; Checks write is required", "permission", "checks")
			}
			return now.Add(time.Minute)
		}
		log.Error("dispatch: merge window: mint the repository's check token", "error", err)
		return time.Time{}
	}
	e.mu.Lock()
	delete(e.permissionLogged, repo)
	e.mu.Unlock()
	workerCtx, cancel := e.clock().WithTimeout(ctx, askTimeout)
	defer cancel()
	// With no base read (s.BaseSHA, before the reconcile's first complete read) the worker, which
	// refuses a request with no base, is asked nothing, so no token is minted for it.
	fetch := ""
	if e.Worker != nil && len(s.PullRequests) > 0 && s.BaseSHA != "" {
		fetch, err = e.repoToken(workerCtx, owner, name, repo, &e.fetchTokens, e.GitHub.RepositoryContentsToken)
		if err != nil {
			log.Warn("dispatch: merge window: mint the worker's contents-read token", "error", err)
		}
	}
	carried := e.carry(workerCtx, repo, fetch, &s, &cost, olderWorker)
	w := newWindow(s)
	answers, asked := e.ask(workerCtx, repo, fetch, w, &cost)
	cancel()
	verdicts := w.evaluate(answers)
	cost.heads = len(verdicts)
	var posted bool
	due, posted = e.post(ctx, lease, log, repo, owner, name, token, verdicts, queueStays(s), now, &cost, reads)
	complete = carried && asked && posted
	return due
}

// fingerprintOf is the hex SHA-256 of s and of what judges it: build, the rules it judges by
// (verdictRules) and the conflict method it asks for (conflicts.MethodVersion). Two passes of one
// snapshot judge alike only at one build, so another release judges a completed input again.
func fingerprintOf(build string, s Snapshot) string {
	encoded, err := json.Marshal(struct {
		Build         string
		Rules, Method int
		Snapshot      Snapshot
	}{build, verdictRules, conflicts.MethodVersion, s})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// queueStays is, by head, the numbers of the pull requests at it whose queue place is a stay that
// was not read again (PullRequest.QueueStay), in number order.
func queueStays(s Snapshot) map[string][]int {
	stays := map[string][]int{}
	for _, p := range s.PullRequests {
		if p.QueueStay {
			stays[p.Head] = append(stays[p.Head], p.Number)
		}
	}
	for _, numbers := range stays {
		slices.Sort(numbers)
	}
	return stays
}

// needsCarry excludes a known refusal and a read queue place: neither needs approval proof.
func needsCarry(p PullRequest) bool {
	return !queuedAndRead(p) && !p.Draft && !p.Conflicting && len(p.Approvals) > 0
}

// approvalPairs reads the head's conflict merges, the first approved boundary, and each
// approval's suffix to Head. Complete ranges prove which merges a historical reviewer saw;
// the suffix's cleanliness separately decides whether a standing approval can carry.
func approvalPairs(p PullRequest, base string) []conflicts.ForwardMergePair {
	if !needsCarry(p) || p.ApprovalReads == nil || p.FirstApproved == "" {
		return nil
	}
	var pairs []conflicts.ForwardMergePair
	add := func(from string) {
		pair := conflicts.ForwardMergePair{From: from, To: p.Head}
		if from != p.Head && !slices.Contains(pairs, pair) {
			pairs = append(pairs, pair)
		}
	}
	if p.FirstApproved != p.Head {
		pairs = append(pairs, conflicts.ForwardMergePair{From: base, To: p.Head})
		add(p.FirstApproved)
		for _, a := range p.ApprovalReads {
			add(a.Commit)
		}
	}
	for _, a := range p.Approvals {
		add(a.Commit)
	}
	return pairs
}

// carry obtains immutable Git proofs from the worker memo, but reads current account links for
// every new input. It clones the loader's approval slices before applying derived Proof fields.
// An older worker that omits conflict merges supplies no proof. With no base the
// worker is asked nothing and the pass is complete, as before the first repository read.
func (e *Evaluator) carry(ctx context.Context, repo, token string, s *Snapshot, cost *passCost, olderWorker *bool) bool {
	s.PullRequests = slices.Clone(s.PullRequests)
	var pairs []conflicts.ForwardMergePair
	for i := range s.PullRequests {
		p := &s.PullRequests[i]
		if !needsCarry(*p) {
			continue
		}
		p.Approvals = slices.Clone(p.Approvals)
		for k := range p.Approvals {
			p.Approvals[k].Proof = Readiness{}
		}
		for _, pair := range approvalPairs(*p, s.BaseSHA) {
			if !slices.Contains(pairs, pair) {
				pairs = append(pairs, pair)
			}
		}
	}
	if len(pairs) == 0 {
		// A known base conflict needs no proof and must not evict immutable range answers.
		for i := range s.PullRequests {
			if needsCarry(s.PullRequests[i]) {
				merges, exact := approvalMerges(s.PullRequests[i], s.BaseSHA, nil)
				proveApprovals(&s.PullRequests[i], merges, exact, nil, nil)
			}
		}
		return true
	}
	memo := e.memo(repo, s.BaseSHA)
	carried := make(map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer, len(pairs))
	var pending []conflicts.ForwardMergePair
	for _, pair := range pairs {
		if value, ok := memo.carries[pair]; ok {
			carried[pair] = value
		} else {
			pending = append(pending, pair)
		}
	}
	cost.carries = len(pending)
	if e.Worker != nil && token != "" && s.BaseSHA != "" && len(pending) > 0 {
		response, err := e.Worker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: repo, FetchToken: token, Base: s.BaseSHA, Pairs: pending})
		if err != nil {
			e.log().Warn("dispatch: merge window: ask the conflict worker about forward merges", "repository", repo, "error", err)
		}
		for k, a := range response.Answers {
			if k >= len(pending) || a.Pair != pending[k] || a.Error != "" {
				continue
			}
			if a.ConflictMerges == nil {
				if !*olderWorker {
					*olderWorker = true
					e.log().Warn("dispatch: merge window: an older conflict worker omits approval proof; approval carry is unread",
						"repository", repo, "worker", e.Worker.URL())
				}
				continue
			}
			carried[a.Pair] = a
		}
	}
	memo.carries = carried
	mergesByPull := make([][]string, len(s.PullRequests))
	readByPull := make([]bool, len(s.PullRequests))
	var commits []string
	for i, p := range s.PullRequests {
		if !needsCarry(p) {
			continue
		}
		mergesByPull[i], readByPull[i] = approvalMerges(p, s.BaseSHA, carried)
		for _, sha := range mergesByPull[i] {
			if !slices.Contains(commits, sha) {
				commits = append(commits, sha)
			}
		}
	}
	accounts, complete := e.conflictMergeAccounts(ctx, repo, token, commits)
	cost.carryFailed = len(pairs) - len(carried)
	for i := range s.PullRequests {
		p := &s.PullRequests[i]
		if needsCarry(*p) {
			proveApprovals(p, mergesByPull[i], readByPull[i], carried, accounts)
		}
	}
	return complete && (cost.carryFailed == 0 || s.BaseSHA == "")
}

// approvalMerges requires independent reads only after the historical first-approved boundary.
// An unread boundary leaves the full head range as a safe superset: clearing it proves
// readiness, but a refusal of a possibly pre-boundary merge proves no settled refusal.
func approvalMerges(p PullRequest, base string, answers map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer) ([]string, bool) {
	if p.ApprovalReads == nil || p.FirstApproved == "" {
		return nil, false
	}
	if p.FirstApproved == p.Head {
		return nil, true
	}
	full, ok := answers[conflicts.ForwardMergePair{From: base, To: p.Head}]
	if !ok {
		return nil, false
	}
	boundary, ok := answers[conflicts.ForwardMergePair{From: p.FirstApproved, To: p.Head}]
	if !ok {
		return full.ConflictMerges, false
	}
	return boundary.ConflictMerges, true
}

// proveApprovals keeps readiness eligibility separate from independent resolution reads.
// A stale historical approval can read any merge its commit contains, even when that reviewer
// made another merge. No ordering or whole-approval-validity gate can discard that read.
func proveApprovals(p *PullRequest, merges []string, exact bool, answers map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer, accounts map[string]ConflictMerge) {
	unread := Readiness{Unread: fmt.Sprintf("the approval carry of #%d", p.Number)}
	coverage := unread
	if exact || merges != nil {
		coverage = approvalCoverage(*p, merges, answers, accounts, unread)
		if !exact && !coverage.Ready {
			coverage = unread
		}
	}
	for i, a := range p.Approvals {
		proof := coverage
		if a.Commit != p.Head {
			suffix, ok := answers[conflicts.ForwardMergePair{From: a.Commit, To: p.Head}]
			switch {
			case !ok:
				if proof.Reason == "" {
					proof = unread
				}
			case !suffix.ForwardMergeOnly:
				proof = Readiness{}
			}
		}
		p.Approvals[i].Proof = proof
	}
}

// approvalCoverage requires one independent, linked reviewer of each required merge. An unread
// candidate matters only when it could supply a missing read; a known maker never supplies one.
func approvalCoverage(p PullRequest, merges []string, answers map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer, accounts map[string]ConflictMerge, unread Readiness) Readiness {
	coverage := Readiness{Ready: true}
	for _, sha := range merges {
		merge, ok := accounts[sha]
		if !ok {
			coverage = unread
			continue
		}
		var reason string
		read, missing := false, false
		for _, a := range p.ApprovalReads {
			if refused := approvalRefusal([]ConflictMerge{merge}, a); refused != "" {
				if reason == "" {
					reason = refused
				}
				continue
			}
			if a.Commit == p.Head || a.Commit == sha {
				read = true
				break
			}
			suffix, ok := answers[conflicts.ForwardMergePair{From: a.Commit, To: p.Head}]
			if !ok {
				missing = true
				continue
			}
			if !slices.Contains(suffix.ConflictMerges, sha) {
				read = true
				break
			}
		}
		if read {
			continue
		}
		if missing {
			coverage = unread
			continue
		}
		if reason == "" {
			reason = fmt.Sprintf("merge %s resolved a conflict and has no independent approval", sha[:min(7, len(sha))])
		}
		return Readiness{Reason: reason}
	}
	return coverage
}

// conflictMergeAccounts reads current links at most 50 commits per query. Git objects are
// immutable, but GitHub's account associations are not. Unchanged completed inputs are skipped
// before this function runs; a refused query uses the pass's existing retry backoff.
func (e *Evaluator) conflictMergeAccounts(ctx context.Context, repo, token string, commits []string) (map[string]ConflictMerge, bool) {
	accounts := make(map[string]ConflictMerge, len(commits))
	if len(commits) > 0 && token == "" {
		return accounts, false
	}
	owner, name, _ := strings.Cut(repo, "/")
	for batch := range slices.Chunk(commits, 50) {
		var declarations, objects strings.Builder
		variables := map[string]any{"owner": owner, "name": name}
		for i, sha := range batch {
			fmt.Fprintf(&declarations, ",$oid%d:GitObjectID!", i)
			fmt.Fprintf(&objects, "c%d:object(oid:$oid%d){... on Commit{author{user{login}} committer{user{login}}}}", i, i)
			variables[fmt.Sprintf("oid%d", i)] = sha
		}
		query := "query($owner:String!,$name:String!" + declarations.String() + "){repository(owner:$owner,name:$name){" + objects.String() + "}}"
		body, status, _, err := e.GitHub.GraphQL(ctx, token, query, variables)
		type actor struct {
			User *struct{ Login string }
		}
		var response struct {
			Data struct {
				Repository map[string]*struct{ Author, Committer *actor }
			}
			Errors []json.RawMessage
		}
		if err == nil && status != http.StatusOK {
			err = fmt.Errorf("GitHub answered HTTP %d", status)
		}
		if err == nil {
			err = json.Unmarshal(body, &response)
		}
		if err == nil && (len(response.Errors) > 0 || response.Data.Repository == nil) {
			err = errors.New("GitHub did not answer the commit accounts query")
		}
		if err != nil {
			e.log().Warn("dispatch: merge window: read conflict-merge accounts", "repository", repo, "error", err)
			continue
		}
		for i, sha := range batch {
			commit := response.Data.Repository[fmt.Sprintf("c%d", i)]
			if commit == nil {
				e.log().Warn("dispatch: merge window: GitHub omitted conflict-merge accounts", "repository", repo, "merge", sha)
				continue
			}
			merge := ConflictMerge{Commit: sha, Unlinked: commit.Author == nil || commit.Author.User == nil || commit.Committer == nil || commit.Committer.User == nil}
			if commit.Author != nil && commit.Author.User != nil {
				merge.Author = normalizedLogin(commit.Author.User.Login)
			}
			if commit.Committer != nil && commit.Committer.User != nil {
				merge.Committer = normalizedLogin(commit.Committer.User.Login)
			}
			accounts[sha] = merge
		}
	}
	return accounts, len(accounts) == len(commits)
}

// ask asks the worker every question the verdicts of s need, 64 to a request and four requests
// at once, within askTimeout, and answers the answers it got and whether it got every one. A
// repository whose GitHub facts are unread asks nothing: every verdict that needs an answer is
// Not judged whatever it is. An answer of another method than conflicts.MethodVersion, a worker
// of another release's, is no answer: it is neither used nor kept, and the pass is not complete.
func (e *Evaluator) ask(ctx context.Context, repo, token string, w *window, cost *passCost) (Answers, bool) {
	answers := Answers{}
	s := w.s
	if s.Unread != "" {
		return answers, true
	}
	all := w.needed()
	if len(all) == 0 {
		return answers, true
	}
	memo := e.memo(repo, s.BaseSHA)
	var needed []conflicts.Question
	for _, q := range all {
		key := ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
		if a, ok := memo.answers[key]; ok {
			answers[key] = a
		} else {
			needed = append(needed, q)
		}
	}
	cost.questions = len(needed)
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, requestsAtOnce)
	for batch := range slices.Chunk(needed, questionsPerRequest) {
		if e.Worker == nil || token == "" || ctx.Err() != nil {
			break
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			response, err := e.Worker.Conflicts(ctx, conflicts.Request{Repo: repo, FetchToken: token, Base: s.BaseSHA, Questions: batch})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				e.log().Warn("dispatch: merge window: ask the conflict worker", "repository", repo, "questions", len(batch), "error", err)
				return
			}
			method, other := 0, 0
			for k, a := range response.Answers {
				if k >= len(batch) || a.Question != batch[k] {
					continue
				}
				if a.Method != conflicts.MethodVersion {
					method, other = a.Method, other+1
					continue
				}
				answers[ConflictKey{Base: s.BaseSHA, Below: a.Question.Below, Head: a.Question.Head, Protected: a.Question.Protected}] = a
			}
			if other > 0 {
				e.log().Warn("dispatch: merge window: the conflict worker answered by another method", "repository", repo,
					"answers", other, "worker_method", method, "method", conflicts.MethodVersion)
			}
		})
	}
	wg.Wait()
	memo.answers = Answers{}
	cost.failed = len(all)
	for key, a := range answers {
		if answered(a) || staleStack(a) {
			memo.answers[key] = a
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
	confirmed                  bool
}

// post creates a check run for each head whose conclusion or title differs from its posted
// verdict, and patches the summary of each whose summary alone differs, failures first, within
// PostsPerMinute. A replacement is unconfirmed durably before HTTP, without losing the old
// run's identity; only a successful response and journal commit confirm its replacement.
//
// A head with a queue stay (stays) gets no new run of either conclusion: GitHub may still hold the
// pull request in its queue, which its check admitted, and its queue place is unread, so no new
// success can be made of it either. The run published there keeps its conclusion and title, and
// only its summary is patched to say why; a head with no run published keeps none. A patch GitHub
// answers 404 or 410 for forgets the run as any patch does, so the head then has none, and a stay
// makes no new one in its place.
func (e *Evaluator) post(ctx context.Context, lease *pgxpool.Conn, log *slog.Logger, repo, owner, name, token string, verdicts []HeadVerdict, stays map[string][]int, now time.Time, cost *passCost, reads *publicationReadBudget) (time.Time, bool) {
	rows, err := e.readVerdicts(ctx, lease, repo)
	if err != nil {
		log.Error("dispatch: merge window: read the posted verdicts", "error", err)
		return time.Time{}, false
	}
	heads := make([]string, len(verdicts))
	for k, v := range verdicts {
		heads[k] = v.Head
	}
	unread, observed := e.observePublications(ctx, lease, repo, owner, name, token, heads, rows, now, reads)
	type change struct {
		verdict HeadVerdict
		summary string
		create  bool
		row     verdictRow
	}
	var changes []change
	for _, v := range verdicts {
		row, ok := rows[v.Head]
		if numbers := stays[v.Head]; len(numbers) > 0 {
			if !ok {
				cost.withheld++
				continue
			}
			cost.kept++
			kept := HeadVerdict{Head: v.Head, Conclusion: row.conclusion, Title: row.title, Summary: queueStaySummary(v, numbers)}
			if sum := summarySHA(kept.Summary); sum != row.summary {
				changes = append(changes, change{verdict: kept, summary: sum, row: row})
			}
			continue
		}
		// A new CREATE intent already invalidated confirmation durably. A failed
		// observation permits its first conservative correction, but is not itself
		// new evidence requiring the same confirmed failure again.
		if unread[v.Head] && v.Conclusion != "failure" {
			continue
		}
		sum := summarySHA(v.Summary)
		switch {
		case !ok || !row.confirmed || row.conclusion != v.Conclusion || row.title != v.Title:
			changes = append(changes, change{verdict: v, summary: sum, create: true, row: row})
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
	all := observed
	for k, c := range changes {
		reservation, due, reserveErr := e.reservePost(ctx, e.GitHub.TokenScope(token), e.clock().Now())
		if reserveErr != nil {
			log.Error("dispatch: merge window: reserve a check-write attempt", "error", reserveErr)
			return time.Time{}, false
		}
		if reservation == 0 {
			cost.deferred = len(changes) - k
			return due, false
		}
		if err := beginPublication(ctx, lease, reservation, repo, c.verdict.Head, c.create); err != nil {
			// No HTTP call was made. The dead lease cannot write the journal, but this
			// exact unsent reservation may still be returned through the shared pool.
			_, _ = e.Pool.Exec(ctx, `delete from merge_window_post_attempts where id=$1`, reservation)
			log.Error("dispatch: merge window: journal the check-write intent", "error", err)
			return time.Time{}, false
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
		limited, isLimited := githubapp.AsRateLimit(err)
		if isLimited && limited.Held {
			if _, releaseErr := e.Pool.Exec(ctx, `delete from merge_window_post_attempts where id = $1`, reservation); releaseErr != nil {
				log.Error("dispatch: merge window: release an unsent attempt", "error", releaseErr)
			}
		}
		var status *githubapp.StatusError
		hasStatus := !isLimited && errors.As(err, &status)
		refused := isLimited || (hasStatus && status.Status < 500)
		if err != nil && refused {
			if restoreErr := refusePublication(ctx, lease, reservation, repo, c.verdict.Head, c.create, c.row.confirmed); restoreErr != nil {
				log.Error("dispatch: merge window: record a refused check write", "error", restoreErr)
			}
		}
		if err != nil {
			cost.refused++
			all = false
			log.Error("dispatch: merge window: post the check run", "head", c.verdict.Head, "create", c.create, "error", err)
			if isLimited {
				return at.Add(limited.Wait), false
			}
			if hasStatus {
				if status.Status == 401 {
					// This attempt reached GitHub and stays charged. Leave the
					// rest of the batch for a new token after the pass backoff.
					e.mu.Lock()
					if e.checkTokens[repo].value == token {
						delete(e.checkTokens, repo)
					}
					e.mu.Unlock()
					return time.Time{}, false
				}
				if !c.create && (status.Status == 404 || status.Status == 410) {
					// Only an answer establishing that the target is gone permits a new run.
					if _, err := lease.Exec(ctx, `delete from merge_window_verdicts where repo = $1 and head_sha = $2`, repo, c.verdict.Head); err != nil {
						log.Error("dispatch: merge window: forget a run GitHub refused to patch", "head", c.verdict.Head, "error", err)
					}
				}
			}
			continue
		}
		if err := confirmPublication(ctx, lease, reservation, repo, c.verdict, id, c.summary, at, c.create || c.row.confirmed); err != nil {
			// This may be a response from a session whose gate a successor now owns.
			// Record only this attempt's receipt, never its old verdict or completion.
			e.publicationReceipt(reservation, id)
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
	if _, err := lease.Exec(ctx, `delete from merge_window_verdicts where repo = $1 and not (head_sha = any($2::text[])) and posted_at < $3`,
		repo, heads, now.Add(-verdictRowLife)); err != nil {
		log.Error("dispatch: merge window: prune the posted verdicts", "error", err)
	}
	if _, err := lease.Exec(ctx, `delete from merge_window_post_attempts a where a.repo=$1 and a.unresolved
		and not (a.head_sha=any($2::text[])) and a.attempted_at<$3
		and not exists (select 1 from merge_window_verdicts v where v.repo=a.repo and v.head_sha=a.head_sha)`,
		repo, heads, now.Add(-verdictRowLife)); err != nil {
		log.Error("dispatch: merge window: prune closed-head publication intents", "error", err)
	}
	return time.Time{}, all
}

// summarySHA is the hex SHA-256 of a summary, as merge_window_verdicts keeps it.
func summarySHA(summary string) string {
	sum := sha256.Sum256([]byte(summary))
	return hex.EncodeToString(sum[:])
}

// readVerdicts is every posted verdict of repo, by head.
// A known later CREATE receipt exposes new uncertainty without letting its stale writer
// mutate this row. IDs only flag that uncertainty; they do not choose the hosted gate's run.
func (e *Evaluator) readVerdicts(ctx context.Context, lease *pgxpool.Conn, repo string) (map[string]verdictRow, error) {
	rows, err := lease.Query(ctx, `select v.head_sha, v.check_run_id, v.conclusion, v.title, v.summary_sha256,
		v.confirmed and not exists (select 1 from merge_window_post_attempts a
			where a.repo=v.repo and a.head_sha=v.head_sha and a.unresolved and a.creates_run
				and a.received_run_id>v.check_run_id)
		from merge_window_verdicts v where v.repo=$1`, repo)
	if err != nil {
		return nil, err
	}
	byHead := map[string]verdictRow{}
	var head string
	var row verdictRow
	_, err = pgx.ForEachRow(rows, []any{&head, &row.id, &row.conclusion, &row.title, &row.summary, &row.confirmed}, func() error {
		byHead[head] = row
		return nil
	})
	return byHead, err
}
