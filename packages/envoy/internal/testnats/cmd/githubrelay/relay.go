package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/verify"
)

const (
	// zeroSHA is the commit GitHub names for the missing side of a push: the before of a branch
	// it created, the after of one it deleted.
	zeroSHA = "0000000000000000000000000000000000000000"
	// recentlyClosed is how long after a run pull request closes the relay still reads it whole,
	// its reviews and its head's checks, which can still change after the close.
	recentlyClosed = 10 * time.Minute
	// repositoryRefresh is how often the relay reads the repository object every body carries.
	repositoryRefresh = time.Hour
	// hookAttempts and hookRetryDelay are how often, and how far apart, the relay posts a delivery
	// the listener did not take.
	hookAttempts   = 3
	hookRetryDelay = 2 * time.Second
	// githubReadLimit caps one GitHub answer the relay reads.
	githubReadLimit = 32 << 20
	// githubTimeout and hookTimeout bound one GitHub read and one post to the listener. GitHub
	// waits ten seconds for a webhook's answer; the relay waits longer, since the listener is its
	// only consumer.
	githubTimeout = 30 * time.Second
	hookTimeout   = 30 * time.Second
	// rateLimitFallback is how long the relay reads nothing when GitHub names a rate limit but no
	// time it ends.
	rateLimitFallback = time.Minute
)

var (
	// errPaused is a read the relay did not send, since GitHub's rate limit holds it.
	errPaused = errors.New("no GitHub read until the rate limit resets")
	// errRateLimited is a read GitHub refused for its rate limit. Its answer is never data.
	errRateLimited = errors.New("GitHub refused the read for its rate limit")
)

// relayConfig is what the relay's flags name (parseRelayFlags).
type relayConfig struct {
	owner, name  string
	headPrefix   string
	listener     string
	secret       string
	tokens       *tokenSource
	interval     time.Duration
	api          string
	targetID     string
	logPath      string
	bodies       string
	minRemaining int
	once         bool
}

// relay reads one repository through GitHub's REST API and posts each change it sees to the
// listener's GitHub webhook route (packages/envoy/internal/webhook/github.go:108) as the delivery
// GitHub sends for it. It runs on one goroutine.
//
// It remembers what it has seen as sets, never as a whole snapshot: a pull request's state, head
// and draft flag, each review id, each check run's and suite's status, each ref's commit. A read
// that fails leaves what it would have changed as it was, so the next cycle finds the change, and
// no part of the repository it did not read is taken for gone.
type relay struct {
	cfg        relayConfig
	github     *http.Client
	hooks      *http.Client
	log        *jsonLog
	closeLog   func() error
	now        func() time.Time
	retryDelay time.Duration

	// reads holds the last answer and ETag of each URL read, sent back as If-None-Match, so a 304
	// reuses the body (and costs no request of the installation's budget).
	reads map[string]cachedRead
	// pausedUntil is when the relay may read GitHub again after a rate limit.
	pausedUntil time.Time
	// installationID is the installation of the last token the relay read with: every body's
	// installation.id.
	installationID int64

	repository     map[string]any
	repositoryRead time.Time

	baselined  bool
	baselineAt time.Time
	pulls      map[int64]pullRecord
	reviews    map[int64]bool
	runs       map[int64]string
	suites     map[int64]string
	refs       map[string]string
	commits    map[string]map[string]any
	seq        int
	// queue holds the deliveries the listener has not taken, in the order they were first posted,
	// to post again at the start of each cycle (postQueue).
	queue []pending

	// readFailed says a read of this cycle failed, and commitMissed the commits whose read failed
	// in it, so a push and a synchronize of one cycle name the same sender (pusherOf).
	readFailed   bool
	commitMissed map[string]bool
}

// cachedRead is one URL's last answer and its ETag.
type cachedRead struct {
	etag string
	body []byte
}

// pullRecord is what the relay remembers of one run pull request.
type pullRecord struct {
	state   string
	draft   bool
	head    string
	headRef string
	user    map[string]any
}

// pullRead is what one cycle read of a run pull request: the list's object, and for one read in
// full (readInFull) the full object, its reviews and its head's check suites and runs, each with
// whether its read succeeded.
type pullRead struct {
	number      int64
	listed      map[string]any
	full        map[string]any
	reviews     []map[string]any
	reviewsRead bool
	suites      []map[string]any
	suitesRead  bool
	runs        []map[string]any
	runsRead    bool
}

// delivery is one webhook delivery the relay posts: its event, its action, the object it is of
// (for the log) and its body.
type delivery struct {
	event, action, object string
	body                  map[string]any
}

// outbox is one cycle's deliveries by kind, posted pushes first, then pull_request events, then
// check_run, then check_suite, then reviews.
type outbox struct {
	pushes, pulls, runs, suites, reviews []delivery
}

func (o outbox) inOrder() []delivery {
	var all []delivery
	for _, kind := range [][]delivery{o.pushes, o.pulls, o.runs, o.suites, o.reviews} {
		all = append(all, kind...)
	}
	return all
}

// relayEntry is one line of the relay's log.
type relayEntry struct {
	Time      string         `json:"time"`
	Kind      string         `json:"kind"`
	Delivery  string         `json:"delivery,omitempty"`
	Event     string         `json:"event,omitempty"`
	Action    string         `json:"action,omitempty"`
	Object    string         `json:"object,omitempty"`
	Status    int            `json:"status,omitempty"`
	Attempts  int            `json:"attempts,omitempty"`
	Error     string         `json:"error,omitempty"`
	Counts    map[string]int `json:"counts,omitempty"`
	Remaining *int           `json:"remaining,omitempty"`
	Reset     string         `json:"reset,omitempty"`
	Expires   string         `json:"expires_at,omitempty"`
	Retry     bool           `json:"retry,omitempty"`
}

// runRelay runs cycles cfg.interval apart until ctx ends, which ends it with no error; with
// cfg.once it ends after the baseline and one cycle after it.
func runRelay(ctx context.Context, cfg relayConfig) error {
	r, err := newRelay(cfg)
	if err != nil {
		return err
	}
	defer r.close()
	for {
		baselined := r.baselined
		r.cycle(ctx)
		if ctx.Err() != nil || (cfg.once && baselined) {
			return nil
		}
		wait := cfg.interval
		if paused := r.pausedUntil.Sub(r.now()); paused > wait {
			wait = paused
		}
		if !sleep(ctx, wait) {
			return nil
		}
	}
}

// newRelay opens the relay's log and bodies directory.
func newRelay(cfg relayConfig) (*relay, error) {
	log, closeLog, err := openLog(cfg.logPath, os.Stderr)
	if err != nil {
		return nil, err
	}
	if cfg.bodies != "" {
		if err := os.MkdirAll(cfg.bodies, 0o700); err != nil {
			_ = closeLog()
			return nil, fmt.Errorf("make --bodies: %w", err)
		}
	}
	r := &relay{
		cfg:        cfg,
		github:     &http.Client{Timeout: githubTimeout},
		hooks:      &http.Client{Timeout: hookTimeout},
		log:        log,
		closeLog:   closeLog,
		now:        time.Now,
		retryDelay: hookRetryDelay,
		reads:      map[string]cachedRead{},
		pulls:      map[int64]pullRecord{},
		reviews:    map[int64]bool{},
		runs:       map[int64]string{},
		suites:     map[int64]string{},
		refs:       map[string]string{},
		commits:    map[string]map[string]any{},
	}
	cfg.tokens.ran = r.tokenRan
	return r, nil
}

func (r *relay) close() {
	_ = r.closeLog()
}

// entry writes one line of the relay's log.
func (r *relay) entry(e relayEntry) {
	e.Time = logTime(r.now())
	r.log.line(e)
}

// tokenRan logs one run of the token command: the installation and expiry it gave, never the
// token, or why it failed.
func (r *relay) tokenRan(id int64, expires time.Time, err error) {
	e := relayEntry{Kind: "token"}
	if err != nil {
		e.Error = err.Error()
	} else {
		e.Object = "installation " + strconv.FormatInt(id, 10)
		e.Expires = expires.UTC().Format(time.RFC3339)
	}
	r.entry(e)
}

// cycle posts the deliveries earlier cycles could not deliver (postQueue), then reads what GitHub
// holds of the repository and posts a delivery for each change since the last cycle. The first
// cycle whose every read succeeds is the baseline: it records what it read and posts nothing, since
// everything it read happened before the run's listener could hear it.
func (r *relay) cycle(ctx context.Context) {
	r.readFailed = false
	r.commitMissed = map[string]bool{}
	r.postQueue(ctx)
	if !r.readRepository(ctx) {
		return
	}
	reads := r.readPulls(ctx)
	refs, refsRead := r.readRunRefs(ctx)
	defaultRef := "refs/heads/" + str(r.repository, "default_branch")
	defaultSHA, defaultRead := r.readDefaultRef(ctx)
	if !r.baselined {
		if !r.readFailed && ctx.Err() == nil {
			r.recordBaseline(reads, refs, defaultRef, defaultSHA)
		}
		return
	}
	out := r.changes(ctx, reads, refs, refsRead, defaultRef, defaultSHA, defaultRead)
	for _, d := range out.inOrder() {
		if ctx.Err() != nil {
			return
		}
		r.deliver(ctx, d)
	}
}

// repoPath is the REST path of the repository, followed by suffix.
func (r *relay) repoPath(suffix string) string {
	return "/repos/" + url.PathEscape(r.cfg.owner) + "/" + url.PathEscape(r.cfg.name) + suffix
}

// readRepository reads the repository object at the first cycle and hourly after, and reports
// whether the relay has one: every body carries it as `repository`, and its default_branch names
// the branch whose pushes the relay delivers. contracts reads repository.full_name and
// owner.login (githubRepo, packages/envoy/internal/contracts/normalize.go:545) and
// default_branch (normalize.go:906, :140).
func (r *relay) readRepository(ctx context.Context) bool {
	if r.repository != nil && r.now().Sub(r.repositoryRead) < repositoryRefresh {
		return true
	}
	path := r.repoPath("")
	if body, ok := r.get(ctx, path); ok {
		repository, err := decodeObject(body)
		if err == nil && str(repository, "default_branch") == "" {
			err = errors.New("the repository object names no default_branch")
		}
		if err != nil {
			r.readError(path, err)
		} else {
			r.repository, r.repositoryRead = repository, r.now()
		}
	}
	return r.repository != nil
}

// readPulls reads the newest 50 pull requests and, for each run pull request among them that
// readInFull picks, its full object, reviews and head checks. The list's object lacks the merged
// flag (GitHub gives merged_at there, and merged and merged_by only on GET /pulls/{n}), which
// contracts' summary of a close reads (normalize.go:1038), so a body carries the full object.
func (r *relay) readPulls(ctx context.Context) []pullRead {
	path := r.repoPath("/pulls?state=all&sort=updated&direction=desc&per_page=50")
	body, ok := r.get(ctx, path)
	if !ok {
		return nil
	}
	listed, err := decodeArray(body)
	if err != nil {
		r.readError(path, err)
		return nil
	}
	var reads []pullRead
	for _, pull := range listed {
		number, ok := integer(pull, "number")
		if !ok || !r.runPull(pull) {
			continue
		}
		read := pullRead{number: number, listed: pull}
		if r.readInFull(number, pull) {
			r.readPull(ctx, &read)
		}
		reads = append(reads, read)
	}
	return reads
}

// runPull reports whether pull is one of the run's: its head branch starts with the run's prefix
// and lives in the repository itself (a fork's head is no run's, and GitHub sends null for the head
// repository of a deleted fork).
func (r *relay) runPull(pull map[string]any) bool {
	return strings.HasPrefix(str(pull, "head", "ref"), r.cfg.headPrefix) &&
		strings.EqualFold(str(pull, "head", "repo", "full_name"), r.cfg.owner+"/"+r.cfg.name)
}

// readInFull reports whether a run pull request is read whole this cycle: one open, or closed
// less than recentlyClosed ago. After the baseline, also one the relay last saw open (its close is
// still to be delivered, however long a rate limit held the relay), and one it has never seen
// that was created after the baseline (its open and close are both still to be delivered).
func (r *relay) readInFull(number int64, pull map[string]any) bool {
	if str(pull, "state") == "open" {
		return true
	}
	if closed, err := time.Parse(time.RFC3339, str(pull, "closed_at")); err == nil && r.now().Sub(closed) < recentlyClosed {
		return true
	}
	if !r.baselined {
		return false
	}
	if record, ok := r.pulls[number]; ok {
		return record.state == "open"
	}
	return r.createdSinceBaseline(pull)
}

// createdSinceBaseline reports whether pull was created at or after the baseline.
func (r *relay) createdSinceBaseline(pull map[string]any) bool {
	created, err := time.Parse(time.RFC3339, str(pull, "created_at"))
	return err == nil && !created.Before(r.baselineAt.Truncate(time.Second))
}

// readPull reads one run pull request whole: GET /pulls/{n}, its reviews, and its head's check
// suites and check runs.
func (r *relay) readPull(ctx context.Context, read *pullRead) {
	number := strconv.FormatInt(read.number, 10)
	path := r.repoPath("/pulls/" + number)
	body, ok := r.get(ctx, path)
	if !ok {
		return
	}
	full, err := decodeObject(body)
	if err != nil {
		r.readError(path, err)
		return
	}
	read.full = full
	path = r.repoPath("/pulls/" + number + "/reviews?per_page=100")
	if body, ok := r.get(ctx, path); ok {
		if read.reviews, err = decodeArray(body); err != nil {
			r.readError(path, err)
		} else {
			read.reviewsRead = true
		}
	}
	sha := str(full, "head", "sha")
	if sha == "" {
		return
	}
	path = r.repoPath("/commits/" + url.PathEscape(sha) + "/check-suites?per_page=100")
	if body, ok := r.get(ctx, path); ok {
		if read.suites, err = decodeList(body, "check_suites"); err != nil {
			r.readError(path, err)
		} else {
			read.suitesRead = true
		}
	}
	path = r.repoPath("/commits/" + url.PathEscape(sha) + "/check-runs?per_page=100")
	if body, ok := r.get(ctx, path); ok {
		if read.runs, err = decodeList(body, "check_runs"); err != nil {
			r.readError(path, err)
		} else {
			read.runsRead = true
		}
	}
}

// readRunRefs reads the run's branches, refs/heads/PREFIX*, as a map of ref to commit.
func (r *relay) readRunRefs(ctx context.Context) (map[string]string, bool) {
	path := r.repoPath("/git/matching-refs/heads/" + escapeSegments(r.cfg.headPrefix))
	body, ok := r.get(ctx, path)
	if !ok {
		return nil, false
	}
	listed, err := decodeArray(body)
	if err != nil {
		r.readError(path, err)
		return nil, false
	}
	refs := map[string]string{}
	for _, ref := range listed {
		name, sha := str(ref, "ref"), str(ref, "object", "sha")
		if strings.HasPrefix(name, "refs/heads/"+r.cfg.headPrefix) && sha != "" {
			refs[name] = sha
		}
	}
	return refs, true
}

// readDefaultRef reads the commit the default branch points at.
func (r *relay) readDefaultRef(ctx context.Context) (string, bool) {
	path := r.repoPath("/git/ref/heads/" + escapeSegments(str(r.repository, "default_branch")))
	body, ok := r.get(ctx, path)
	if !ok {
		return "", false
	}
	ref, err := decodeObject(body)
	if err == nil && str(ref, "object", "sha") == "" {
		err = errors.New("the ref names no commit")
	}
	if err != nil {
		r.readError(path, err)
		return "", false
	}
	return str(ref, "object", "sha"), true
}

// recordBaseline records what the baseline cycle read, and logs what it counted.
func (r *relay) recordBaseline(reads []pullRead, refs map[string]string, defaultRef, defaultSHA string) {
	for _, read := range reads {
		pull := read.full
		if pull == nil {
			pull = read.listed
		}
		r.pulls[read.number] = recordOf(pull)
		for _, review := range read.reviews {
			if id, ok := integer(review, "id"); ok && !strings.EqualFold(str(review, "state"), "PENDING") {
				r.reviews[id] = true
			}
		}
		for _, run := range read.runs {
			if id, ok := integer(run, "id"); ok {
				r.runs[id] = str(run, "status")
			}
		}
		for _, suite := range read.suites {
			if id, ok := integer(suite, "id"); ok {
				r.suites[id] = str(suite, "status")
			}
		}
	}
	for ref, sha := range refs {
		r.refs[ref] = sha
	}
	r.refs[defaultRef] = defaultSHA
	r.baselined, r.baselineAt = true, r.now()
	r.entry(relayEntry{Kind: "baseline", Counts: map[string]int{
		"pull_requests": len(r.pulls),
		"reviews":       len(r.reviews),
		"check_runs":    len(r.runs),
		"check_suites":  len(r.suites),
		"refs":          len(r.refs),
	}})
}

// recordOf is what the relay remembers of pull.
func recordOf(pull map[string]any) pullRecord {
	return pullRecord{
		state:   str(pull, "state"),
		draft:   truth(pull, "draft"),
		head:    str(pull, "head", "sha"),
		headRef: str(pull, "head", "ref"),
		user:    obj(pull, "user"),
	}
}

// changes compares one cycle's reads with what the relay saw before, records them, and returns the
// deliveries of what changed. Pull requests are compared before pushes, so a push to a run
// pull request's branch knows that pull request (pushFallback).
func (r *relay) changes(ctx context.Context, reads []pullRead, refs map[string]string, refsRead bool, defaultRef, defaultSHA string, defaultRead bool) outbox {
	var out outbox
	for _, read := range reads {
		r.pullChanges(ctx, read, &out)
	}
	if defaultRead {
		r.pushChange(ctx, defaultRef, defaultSHA, &out)
	}
	if refsRead {
		r.runRefChanges(ctx, refs, &out)
	}
	for _, read := range reads {
		r.checkChanges(read, &out)
		r.reviewChanges(read, &out)
	}
	return out
}

// pullChanges adds the pull_request deliveries of one run pull request's change: opened for one
// first seen open (or first seen closed but created since the baseline, which is then closed too),
// reopened, synchronize for a head that moved (with before and after, as GitHub sends them only on
// synchronize: normalize.go:1199, read by pullRequestFact,
// packages/daemon/internal/intake/decode.go:1447), ready_for_review or converted_to_draft for the
// draft flag, and closed, in that order. A pull request read from the list alone is recorded when
// new and compared with nothing: the list's object has no merged flag.
func (r *relay) pullChanges(ctx context.Context, read pullRead, out *outbox) {
	record, known := r.pulls[read.number]
	if read.full == nil {
		if !known {
			r.pulls[read.number] = recordOf(read.listed)
		}
		return
	}
	pull := read.full
	current := recordOf(pull)
	r.pulls[read.number] = current
	if !known {
		created := r.createdSinceBaseline(pull)
		if current.state == "open" || created {
			out.pulls = append(out.pulls, r.pullEvent("opened", read.number, pull, current.user, nil))
		}
		if current.state == "closed" && created {
			out.pulls = append(out.pulls, r.pullEvent("closed", read.number, pull, closer(pull), nil))
		}
		return
	}
	if record.state == "closed" && current.state == "open" {
		out.pulls = append(out.pulls, r.pullEvent("reopened", read.number, pull, current.user, nil))
	}
	wasOpen := record.state == "open" || current.state == "open"
	if wasOpen && record.head != "" && current.head != "" && current.head != record.head {
		out.pulls = append(out.pulls, r.pullEvent("synchronize", read.number, pull, r.pusherOf(ctx, current.head, current.user),
			map[string]any{"before": record.head, "after": current.head}))
	}
	if current.state == "open" && record.draft != current.draft {
		action := "converted_to_draft"
		if !current.draft {
			action = "ready_for_review"
		}
		out.pulls = append(out.pulls, r.pullEvent(action, read.number, pull, current.user, nil))
	}
	if record.state == "open" && current.state == "closed" {
		out.pulls = append(out.pulls, r.pullEvent("closed", read.number, pull, closer(pull), nil))
	}
}

// closer is the sender of a close: who merged a merged pull request (merged_by, which contracts'
// summary names, normalize.go:1043), else its author, since the REST object names no one who
// closed it.
func closer(pull map[string]any) map[string]any {
	if truth(pull, "merged") {
		if mergedBy := obj(pull, "merged_by"); mergedBy != nil {
			return mergedBy
		}
	}
	return obj(pull, "user")
}

// pullEvent is a pull_request delivery: action, number and the full pull request object, whose
// fields contracts' payload copies (normalize.go:1187-1243: title, user.login, html_url, head.sha,
// head.ref, head.repo.full_name, base.ref, state, draft, merged, merge_commit_sha, merged_at,
// merged_by.login, updated_at, body), with extra (synchronize's before and after).
func (r *relay) pullEvent(action string, number int64, pull, sender map[string]any, extra map[string]any) delivery {
	body := r.envelope(sender)
	body["action"] = action
	body["number"] = number
	body["pull_request"] = pull
	for key, value := range extra {
		body[key] = value
	}
	return delivery{event: "pull_request", action: action, object: "pr " + strconv.FormatInt(number, 10), body: body}
}

// runRefChanges adds the push of each run branch created, moved or deleted. A deletion is read
// only from a list that was read (refs), so a failed read deletes nothing.
func (r *relay) runRefChanges(ctx context.Context, refs map[string]string, out *outbox) {
	names := make([]string, 0, len(refs))
	for name := range refs {
		names = append(names, name)
	}
	for name := range r.refs {
		if _, listed := refs[name]; !listed && strings.HasPrefix(name, "refs/heads/"+r.cfg.headPrefix) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		sha, listed := refs[name]
		if !listed {
			sha = zeroSHA
		}
		r.pushChange(ctx, name, sha, out)
	}
}

// pushChange adds the push of ref when it no longer points at what the relay last saw: created
// when the relay never saw it (before is zeroSHA), deleted when sha is zeroSHA.
func (r *relay) pushChange(ctx context.Context, ref, sha string, out *outbox) {
	before, known := r.refs[ref]
	if !known {
		before = zeroSHA
	}
	if before == sha {
		return
	}
	if sha == zeroSHA {
		delete(r.refs, ref)
	} else {
		r.refs[ref] = sha
	}
	out.pushes = append(out.pushes, r.pushEvent(ctx, ref, before, sha))
}

// pushEvent is a push delivery of ref from before to after, in the shape GitHub's push webhook has:
// contracts' payload reads ref, after, before, pusher.name, sender.login, head_commit.message and
// the commits list's length (normalize.go:1294-1307), and the daemon's push decoder ref, after,
// before, pusher and sender (packages/daemon/internal/intake/decode.go:1558-1589). The REST API
// names no pusher, so the pusher is pusherOf the head commit, the account a synchronize of the same
// head names too. commits is empty: REST names no list of the commits a push brought.
func (r *relay) pushEvent(ctx context.Context, ref, before, after string) delivery {
	sender := r.pushFallback(ref)
	var headCommit any
	if after != zeroSHA {
		if commit := r.commit(ctx, after); commit != nil {
			headCommit = webhookCommit(commit)
		}
		sender = r.pusherOf(ctx, after, sender)
	}
	body := r.envelope(sender)
	body["ref"] = ref
	body["before"] = before
	body["after"] = after
	body["created"] = before == zeroSHA
	body["deleted"] = after == zeroSHA
	body["forced"] = false
	body["base_ref"] = nil
	body["commits"] = []any{}
	body["head_commit"] = headCommit
	body["pusher"] = map[string]any{"name": str(sender, "login")}
	return delivery{event: "push", object: ref, body: body}
}

// pushFallback is the sender of a push of ref when its head commit names no GitHub account: the
// author of the run pull request whose head branch ref is (the open one, else the newest), who in
// a run pushes its branch, else the repository's owner.
func (r *relay) pushFallback(ref string) map[string]any {
	branch := strings.TrimPrefix(ref, "refs/heads/")
	var best pullRecord
	var bestNumber int64
	for number, record := range r.pulls {
		if record.headRef != branch || record.user == nil {
			continue
		}
		better := bestNumber == 0
		if !better {
			open, bestOpen := record.state == "open", best.state == "open"
			better = open && !bestOpen || open == bestOpen && number > bestNumber
		}
		if better {
			best, bestNumber = record, number
		}
	}
	if bestNumber != 0 {
		return best.user
	}
	return obj(r.repository, "owner")
}

// pusherOf is the account that pushed sha as the relay names it, since the REST API names no
// pusher: the GitHub account of the commit's author, else of its committer, leaving out web-flow
// (the account GitHub commits as for a merge or an edit on github.com), else fallback. A push and a
// synchronize of one head both name this account, because the daemon pairs a synchronize with the
// push of the same move by that sender (pushOf, packages/daemon/internal/classify/decisions.go:553).
func (r *relay) pusherOf(ctx context.Context, sha string, fallback map[string]any) map[string]any {
	commit := r.commit(ctx, sha)
	for _, role := range []string{"author", "committer"} {
		if user := obj(commit, role); str(user, "login") != "" && str(user, "login") != "web-flow" {
			return user
		}
	}
	return fallback
}

// commit is the REST commit sha (GET /repos/{o}/{r}/commits/{sha}), remembered for good since a
// commit never changes, or nil when it cannot be read; a commit whose read failed is not read again
// in the same cycle.
func (r *relay) commit(ctx context.Context, sha string) map[string]any {
	if commit, ok := r.commits[sha]; ok {
		return commit
	}
	if r.commitMissed[sha] {
		return nil
	}
	path := r.repoPath("/commits/" + url.PathEscape(sha))
	body, ok := r.get(ctx, path)
	if !ok {
		r.commitMissed[sha] = true
		return nil
	}
	commit, err := decodeObject(body)
	if err != nil {
		r.readError(path, err)
		r.commitMissed[sha] = true
		return nil
	}
	r.commits[sha] = commit
	return commit
}

// webhookCommit is a REST commit in the shape a push webhook's head_commit has.
func webhookCommit(commit map[string]any) map[string]any {
	person := func(role string) map[string]any {
		identity := map[string]any{"name": str(commit, "commit", role, "name"), "email": str(commit, "commit", role, "email")}
		if login := str(commit, role, "login"); login != "" {
			identity["username"] = login
		}
		return identity
	}
	return map[string]any{
		"id":        str(commit, "sha"),
		"tree_id":   str(commit, "commit", "tree", "sha"),
		"distinct":  true,
		"message":   str(commit, "commit", "message"),
		"timestamp": str(commit, "commit", "committer", "date"),
		"url":       str(commit, "html_url"),
		"author":    person("author"),
		"committer": person("committer"),
		"added":     []any{},
		"removed":   []any{},
		"modified":  []any{},
	}
}

// checkChanges adds the check_run and check_suite deliveries of one pull request's head: created
// for a check run first seen, completed for one whose status became completed (both, created
// first, for one first seen completed), and completed for a suite whose status became completed
// (also one first seen completed, which completed since the relay last read). GitHub's
// requested and rerequested suite actions are instructions to the suite's App, which the listener
// maps to nothing (normalize.go:278-281), so the relay sends none.
func (r *relay) checkChanges(read pullRead, out *outbox) {
	suites := map[int64]map[string]any{}
	for _, suite := range read.suites {
		if id, ok := integer(suite, "id"); ok {
			suites[id] = suite
		}
	}
	if read.runsRead {
		for _, run := range read.runs {
			id, ok := integer(run, "id")
			if !ok {
				continue
			}
			status := str(run, "status")
			before, seen := r.runs[id]
			r.runs[id] = status
			hooked := withSuite(run, suites)
			if !seen {
				out.runs = append(out.runs, r.checkEvent("check_run", "created", id, hooked))
			}
			if status == "completed" && before != "completed" {
				out.runs = append(out.runs, r.checkEvent("check_run", "completed", id, hooked))
			}
		}
	}
	if read.suitesRead {
		for _, suite := range read.suites {
			id, ok := integer(suite, "id")
			if !ok {
				continue
			}
			status := str(suite, "status")
			before := r.suites[id]
			r.suites[id] = status
			if status == "completed" && before != "completed" {
				out.suites = append(out.suites, r.checkEvent("check_suite", "completed", id, suite))
			}
		}
	}
}

// withSuite is a REST check run with its check_suite, which REST gives as {id} alone, replaced by
// the full suite of that id, as a webhook carries it: contracts reads check_run.check_suite's
// head_branch to attribute a run whose pull_requests list is empty (githubCIHeadBranchPullRequest,
// normalize.go:950) and to tell a default-branch Actions job (githubActionsJob, normalize.go:907).
// A run whose suite was not read keeps REST's {id}.
func withSuite(run map[string]any, suites map[int64]map[string]any) map[string]any {
	id, ok := integer(run, "check_suite", "id")
	suite, found := suites[id]
	if !ok || !found {
		return run
	}
	hooked := make(map[string]any, len(run))
	for key, value := range run {
		hooked[key] = value
	}
	hooked["check_suite"] = suite
	return hooked
}

// checkEvent is a check_run or check_suite delivery of object, whose key in the body is the event's
// name (contracts reads body[event], normalize.go:267). The sender is the object's App's bot.
// GithubCIObservation reads head_sha, app.id, status, conclusion, and a run's id, name, html_url,
// completed_at and started_at, a suite's id, pull_requests and updated_at (normalize.go:346-392);
// githubCIPullRequests reads pull_requests[].number (normalize.go:917-937).
func (r *relay) checkEvent(event, action string, id int64, object map[string]any) delivery {
	app := obj(object, "app")
	appID, _ := integer(app, "id")
	body := r.envelope(map[string]any{"login": str(app, "slug") + "[bot]", "type": "Bot", "id": appID})
	body["action"] = action
	body[event] = object
	return delivery{event: event, action: action, object: event + " " + strconv.FormatInt(id, 10), body: body}
}

// reviewChanges adds a pull_request_review submitted delivery for each review id not seen before
// whose state is not PENDING. A pending review is not recorded, so its submit, which keeps its id,
// is delivered when it comes.
func (r *relay) reviewChanges(read pullRead, out *outbox) {
	if !read.reviewsRead || read.full == nil {
		return
	}
	for _, review := range read.reviews {
		id, ok := integer(review, "id")
		if !ok || r.reviews[id] || strings.EqualFold(str(review, "state"), "PENDING") {
			continue
		}
		r.reviews[id] = true
		out.reviews = append(out.reviews, r.reviewEvent(read.full, id, review))
	}
}

// reviewEvent is a pull_request_review submitted delivery: {action, review, pull_request,
// repository, sender: review.user}. contracts' payload reads review.body, user.login, html_url,
// state, id, submitted_at, commit_id and pull_request.title and head.sha (normalize.go:1165-1186),
// and the daemon's review decoder those fields of the payload (decode.go:1492-1523). The state is
// lower-cased: REST spells it APPROVED, a webhook approved, and the daemon and Dispatch read
// either (decode.go:1521 lower-cases it; delivery's window_facts.go upper-cases it).
func (r *relay) reviewEvent(pull map[string]any, id int64, review map[string]any) delivery {
	hooked := make(map[string]any, len(review))
	for key, value := range review {
		hooked[key] = value
	}
	hooked["state"] = strings.ToLower(str(review, "state"))
	body := r.envelope(obj(review, "user"))
	body["action"] = "submitted"
	body["review"] = hooked
	body["pull_request"] = pull
	return delivery{event: "pull_request_review", action: "submitted", object: "review " + strconv.FormatInt(id, 10), body: body}
}

// envelope is what every body carries: repository, sender and installation.
func (r *relay) envelope(sender map[string]any) map[string]any {
	return map[string]any{
		"repository":   r.repository,
		"sender":       sender,
		"installation": map[string]any{"id": r.installationID},
	}
}

// deliver posts one delivery under a fresh delivery id, writes its body to the bodies directory,
// and logs it once with its final status and attempts. A delivery the listener did not take, but
// for a 401, is queued to post again (postQueue): the relay has recorded the change it reports, so
// no later cycle would deliver it.
func (r *relay) deliver(ctx context.Context, d delivery) {
	entry := relayEntry{Kind: "delivery", Event: d.event, Action: d.action, Object: d.object}
	id, err := newDeliveryID()
	if err != nil {
		entry.Error = "make a delivery id: " + err.Error()
		r.entry(entry)
		return
	}
	entry.Delivery = id
	body, err := json.Marshal(d.body)
	if err != nil {
		entry.Error = "encode the body: " + err.Error()
		r.entry(entry)
		return
	}
	r.seq++
	var written error
	if r.cfg.bodies != "" {
		name := fmt.Sprintf("%06d-%s-%s-%s.json", r.seq, d.event, d.action, id)
		written = os.WriteFile(filepath.Join(r.cfg.bodies, name), body, 0o600)
	}
	entry.Status, entry.Attempts, err = r.post(ctx, id, d.event, body)
	if err != nil && entry.Status != http.StatusUnauthorized {
		r.queue = append(r.queue, pending{id: id, event: d.event, action: d.action, object: d.object, body: body})
	}
	switch {
	case err != nil:
		entry.Error = err.Error()
	case written != nil:
		entry.Error = "write the body: " + written.Error()
	}
	r.entry(entry)
}

// pending is a delivery the listener has not taken: its delivery id and body as first posted, so
// the listener's dedupe key (github.<delivery>) folds a copy it did publish before it failed to
// answer.
type pending struct {
	id, event, action, object string
	body                      []byte
}

// postQueue posts each queued delivery once, in the order they were first posted, ahead of the
// cycle's new deliveries; the cycle's interval spaces the posts, so a listener that is down holds
// no cycle for long. A delivery leaves the queue on a 2xx, or on a 401, which another post cannot
// change; any other answer keeps it for the next cycle. Each post is logged as a delivery with its
// delivery id and retry true.
func (r *relay) postQueue(ctx context.Context) {
	var kept []pending
	for i, queued := range r.queue {
		if ctx.Err() != nil {
			kept = append(kept, r.queue[i:]...)
			break
		}
		status, err := r.postOnce(ctx, queued.id, queued.event, queued.body)
		entry := relayEntry{Kind: "delivery", Delivery: queued.id, Event: queued.event, Action: queued.action, Object: queued.object,
			Status: status, Attempts: 1, Retry: true}
		if err != nil {
			entry.Error = err.Error()
			if status != http.StatusUnauthorized {
				kept = append(kept, queued)
			}
		}
		r.entry(entry)
	}
	r.queue = kept
}

// post posts body to the listener, again up to hookAttempts in all, retryDelay apart, while the
// listener answers no 2xx or cannot be reached. A 401 is not posted again: the listener refused
// the signature (github.go:137), which another post cannot change. Every attempt carries the same
// delivery id, so the listener's dedupe key (github.<delivery>) folds a repeat it already
// published.
func (r *relay) post(ctx context.Context, id, event string, body []byte) (status, attempts int, err error) {
	for attempts = 1; ; attempts++ {
		status, err = r.postOnce(ctx, id, event, body)
		if err == nil {
			return status, attempts, nil
		}
		if status == http.StatusUnauthorized || attempts >= hookAttempts || !sleep(ctx, r.retryDelay) {
			return status, attempts, err
		}
	}
}

// postOnce posts body once, with the headers GitHub sends with a webhook delivery of an App:
// X-GitHub-Event, X-GitHub-Delivery and X-Hub-Signature-256, which the route reads
// (github.go:130-137), and the hook target headers it logs (github.go:148-149).
func (r *relay) postOnce(ctx context.Context, id, event string, body []byte) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.cfg.listener, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "GitHub-Hookshot/githubrelay")
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-GitHub-Delivery", id)
	request.Header.Set("X-Hub-Signature-256", verify.GithubSignature(r.cfg.secret, body))
	request.Header.Set("X-GitHub-Hook-ID", "0")
	request.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
	request.Header.Set("X-GitHub-Hook-Installation-Target-ID", r.cfg.targetID)
	response, err := r.hooks.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(response.Body, 512))
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return response.StatusCode, fmt.Errorf("the listener answered %d: %s", response.StatusCode, strings.TrimSpace(string(answer)))
	}
	return response.StatusCode, nil
}

// newDeliveryID is a random UUID version 4, the form of GitHub's X-GitHub-Delivery.
func newDeliveryID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}

// get reads path and reports whether it could. A failed read marks the cycle as one that read less
// than all and is logged as a github_error line, but for one the rate limit held or refused, which
// the rate_limit line already names.
func (r *relay) get(ctx context.Context, path string) ([]byte, bool) {
	body, err := r.read(ctx, path)
	if err != nil {
		r.readFailed = true
		if !errors.Is(err, errPaused) && !errors.Is(err, errRateLimited) && ctx.Err() == nil {
			r.readError(path, err)
		}
		return nil, false
	}
	return body, true
}

// readError marks the cycle as one that read less than all and logs a github_error line for path.
func (r *relay) readError(path string, err error) {
	r.readFailed = true
	r.entry(relayEntry{Kind: "github_error", Object: path, Error: err.Error()})
}

// read GETs path from GitHub with the installation token, sending the ETag of its last answer as
// If-None-Match so a 304 reuses that answer. Every answer's rate-limit headers are read (noteRate),
// a 304's too. A 401 drops the token and reads once more with a fresh one. A 403 or 429 that names
// a rate limit pauses the relay and is an error, never data, as is every answer but 200 and 304: an
// error body must never read as an empty list.
func (r *relay) read(ctx context.Context, path string) ([]byte, error) {
	for attempt := 1; ; attempt++ {
		if r.now().Before(r.pausedUntil) {
			return nil, errPaused
		}
		owned, err := r.cfg.tokens.get(ctx)
		if err != nil {
			return nil, err
		}
		r.installationID = owned.ID
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.cfg.api+path, nil)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Accept", "application/vnd.github+json")
		request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		request.Header.Set("User-Agent", "githubrelay")
		request.Header.Set("Authorization", "Bearer "+owned.Token)
		cached, isCached := r.reads[path]
		if isCached && cached.etag != "" {
			request.Header.Set("If-None-Match", cached.etag)
		}
		response, err := r.github.Do(request)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, githubReadLimit))
		response.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read GitHub's answer: %w", err)
		}
		r.noteRate(response.Header)
		switch {
		case response.StatusCode == http.StatusNotModified && isCached:
			return cached.body, nil
		case response.StatusCode == http.StatusOK:
			r.reads[path] = cachedRead{etag: response.Header.Get("ETag"), body: body}
			return body, nil
		case response.StatusCode == http.StatusUnauthorized && attempt == 1:
			r.cfg.tokens.expire(owned.Token)
			continue
		case rateLimitAnswer(response.StatusCode, body):
			remaining, _ := remainingOf(response.Header)
			r.pause(rateLimitEnd(response.Header, r.now()), remaining)
			return nil, errRateLimited
		}
		return nil, fmt.Errorf("status %d: %s", response.StatusCode, githubMessage(body))
	}
}

// noteRate pauses the relay until the budget resets when an answer shows fewer requests left in the
// installation's budget than cfg.minRemaining: other sessions spend the same installation's budget.
func (r *relay) noteRate(header http.Header) {
	remaining, ok := remainingOf(header)
	if !ok || remaining >= r.cfg.minRemaining {
		return
	}
	r.pause(resetOf(header, r.now()), remaining)
}

// pause makes the relay read nothing until until (a minute from now when until has passed), and
// logs one rate_limit line when that moves the pause later.
func (r *relay) pause(until time.Time, remaining int) {
	if !until.After(r.now()) {
		until = r.now().Add(rateLimitFallback)
	}
	if !until.After(r.pausedUntil) {
		return
	}
	r.pausedUntil = until
	r.entry(relayEntry{Kind: "rate_limit", Remaining: &remaining, Reset: until.UTC().Format(time.RFC3339)})
}

// remainingOf is an answer's X-RateLimit-Remaining, and whether it carries one.
func remainingOf(header http.Header) (int, bool) {
	remaining, err := strconv.Atoi(header.Get("X-RateLimit-Remaining"))
	return remaining, err == nil
}

// resetOf is when GitHub says the budget resets (X-RateLimit-Reset, in epoch seconds), else
// rateLimitFallback from now.
func resetOf(header http.Header, now time.Time) time.Time {
	if seconds, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		return time.Unix(seconds, 0)
	}
	return now.Add(rateLimitFallback)
}

// rateLimitEnd is when a rate-limited answer says to read again: its Retry-After (seconds, as
// GitHub's secondary limits give it), else its reset.
func rateLimitEnd(header http.Header, now time.Time) time.Time {
	if seconds, err := strconv.Atoi(header.Get("Retry-After")); err == nil && seconds >= 0 {
		return now.Add(time.Duration(seconds) * time.Second)
	}
	return resetOf(header, now)
}

// rateLimitAnswer reports whether an answer is GitHub refusing a request for a rate limit, primary
// or secondary: a 403 or a 429 whose body says so.
func rateLimitAnswer(status int, body []byte) bool {
	return (status == http.StatusForbidden || status == http.StatusTooManyRequests) &&
		strings.Contains(strings.ToLower(string(body)), "rate limit")
}

// githubMessage is the message of a GitHub error body, cut to 200 bytes, or a note that it has none.
func githubMessage(body []byte) string {
	var answer struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Message == "" {
		return "(no message)"
	}
	if len(answer.Message) > 200 {
		return answer.Message[:200] + "…"
	}
	return answer.Message
}

// sleep waits d, and reports false when ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// escapeSegments path-escapes each /-separated segment of name, keeping its slashes, as a ref path
// in the URL keeps them.
func escapeSegments(name string) string {
	segments := strings.Split(name, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/")
}

// decodeJSON decodes body into into with numbers kept as json.Number, so every id a body carries
// is posted as GitHub wrote it.
func decodeJSON(body []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	return decoder.Decode(into)
}

// decodeObject decodes a JSON object.
func decodeObject(body []byte) (map[string]any, error) {
	var object map[string]any
	if err := decodeJSON(body, &object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, errors.New("the answer is not a JSON object")
	}
	return object, nil
}

// decodeArray decodes a JSON array of objects; null is no array.
func decodeArray(body []byte) ([]map[string]any, error) {
	var items []map[string]any
	if err := decodeJSON(body, &items); err != nil {
		return nil, err
	}
	if items == nil {
		return nil, errors.New("the answer is not a JSON array")
	}
	return items, nil
}

// decodeList decodes the array under field of a JSON object, as GitHub pages check suites
// ({"total_count", "check_suites"}) and check runs ({"total_count", "check_runs"}).
func decodeList(body []byte, field string) ([]map[string]any, error) {
	var page map[string]json.RawMessage
	if err := json.Unmarshal(body, &page); err != nil {
		return nil, err
	}
	raw, ok := page[field]
	if !ok {
		return nil, fmt.Errorf("the answer has no %s", field)
	}
	return decodeArray(raw)
}

// lookup is the value at keys inside object, nil where any step is missing or no object.
func lookup(object map[string]any, keys ...string) any {
	var current any = object
	for _, key := range keys {
		step, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = step[key]
	}
	return current
}

// str is the string at keys inside object, "" where there is none.
func str(object map[string]any, keys ...string) string {
	value, _ := lookup(object, keys...).(string)
	return value
}

// obj is the object at keys inside object, nil where there is none.
func obj(object map[string]any, keys ...string) map[string]any {
	value, _ := lookup(object, keys...).(map[string]any)
	return value
}

// truth is the boolean at keys inside object, false where there is none.
func truth(object map[string]any, keys ...string) bool {
	value, _ := lookup(object, keys...).(bool)
	return value
}

// integer is the whole number at keys inside object, and whether there is one.
func integer(object map[string]any, keys ...string) (int64, bool) {
	switch value := lookup(object, keys...).(type) {
	case json.Number:
		n, err := value.Int64()
		return n, err == nil
	case float64:
		return int64(value), value == math.Trunc(value)
	}
	return 0, false
}
