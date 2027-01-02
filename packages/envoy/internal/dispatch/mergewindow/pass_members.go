package mergewindow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// needsInputJudgement reports whether the pass over input must judge it again for the merge bot of
// repo: where the bot holds no judgment of input from this evaluator, or where the judgment recorded
// for repo (recorded, merge_window_decision_inputs) is not the one this evaluator gave its bot. A
// bot starts a staging only under the recorded judgment (mergebotstore's start), so after another
// replica judged the same input and left, this replica's bot holds a judgment no start accepts
// until this replica judges again.
func (e *Evaluator) needsInputJudgement(repo, input string, recorded int64) bool {
	if !e.judgesFor(repo) {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.botInputs[repo] != input || e.botJudgements[repo] != recorded
}

func (e *Evaluator) judgesFor(repo string) bool {
	return e.OnEvaluation != nil && e.WantsJudgement != nil && e.WantsJudgement(repo)
}

type classification int

const (
	classUnread classification = iota
	classCurrent
	classHeld
	classDue
)

type member struct {
	repo, owner, name string
	order             int
	token             string
	mintErr           error
	log               *slog.Logger
	ctx               context.Context
	cost              passCost
	unread            string

	class            classification
	now              time.Time
	snapshot         Snapshot
	state            passState
	fingerprint      string
	wake             time.Time
	mintGiveWaySince time.Time
	undecided        []int64
	fill             bool
	judgement        int64
	inputReadAt      time.Time
	labelsSet        bool
	unreadStacks     map[int]time.Time
	runningStacks    map[int]time.Time
}

func (m *member) logPass() {
	cost := &m.cost
	m.log.Info("dispatch: merge window pass", "heads", cost.heads, "questions", cost.questions, "answered", cost.answered,
		"unanswered", cost.failed, "information_questions", cost.informing, "information_answered", cost.informed,
		"information_refreshing", cost.refreshing, "information_refreshed", cost.refreshed,
		"created", cost.created, "patched", cost.patched, "deferred", cost.deferred,
		"refused", cost.refused, "queue_stays_kept", cost.kept,
		"queue_stays_withheld", cost.withheld, "waiting_for_facts", cost.waiting, "queue_entries", len(m.snapshot.Queue), "queue_cap", m.snapshot.QueueCap,
		"queue_entries_against_held", cost.againstHeld, "admissions", cost.admissions,
		"github_unread", m.unread, "requests", cost.requests.Counts(), "judgement", m.judgement, "ask_by", cost.askBy.UTC().Format(time.RFC3339Nano),
		"information_by", cost.informBy.UTC().Format(time.RFC3339Nano), "information_refresh_by", cost.refreshBy.UTC().Format(time.RFC3339Nano))
}

func (m *member) logIfCalled() {
	if len(m.cost.requests.Counts()) > 0 {
		m.logPass()
	}
}

type installationGroup struct {
	installation string
	members      []*member
}

type mintFailure struct {
	err   error
	until time.Time
	tries int
}

func (e *Evaluator) boundMintFailure(repo string, err error, now time.Time, tries int) time.Time {
	wait := passRetryAfter(tries)
	if limited, ok := githubapp.AsRateLimit(err); ok {
		wait = limited.Wait
	}
	until := now.Add(wait)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.mintFailures == nil {
		e.mintFailures = map[string]mintFailure{}
	}
	e.mintFailures[repo] = mintFailure{err: err, until: until, tries: tries + 1}
	return until
}

func (e *Evaluator) installations(lease *pgxpool.Conn, members []*member) []installationGroup {
	var groups []installationGroup
	index := map[string]int{}
	for _, m := range members {
		if m.class != classDue {
			continue
		}
		m.token = e.cachedRepoToken(m.repo, &e.checkTokens)
		m.markGiveWayMint(m.state)
		e.mu.Lock()
		failed := e.mintFailures[m.repo]
		e.mu.Unlock()
		switch now := e.clock().Now(); {
		case !strings.Contains(m.repo, "/"):
			m.mintErr = errors.New("the repository is not owner/name")
		case m.token != "":
		case now.Before(failed.until) && m.mintGiveWaySince.IsZero():
			m.mintErr, m.state.mintRetryAt = failed.err, failed.until
		case now.Before(m.state.mintRetryAt) && m.mintGiveWaySince.IsZero():
			m.class, m.wake = classHeld, sooner(m.wake, m.state.mintRetryAt)
			continue
		default:
			e.mintCheckToken(lease, m, failed.tries)
		}
		if m.token != "" {
			e.mu.Lock()
			delete(e.permissionLogged, m.repo)
			e.mu.Unlock()
		}
		if m.token == "" {
			groups = append(groups, installationGroup{members: []*member{m}})
			continue
		}
		installation := e.GitHub.TokenScope(m.token)
		k, seen := index[installation]
		if !seen {
			k, index[installation] = len(groups), len(groups)
			groups = append(groups, installationGroup{installation: installation})
		}
		groups[k].members = append(groups[k].members, m)
	}
	return groups
}

func (e *Evaluator) mintCheckToken(lease *pgxpool.Conn, m *member, tries int) {
	if m.mintErr = e.beginGiveWayMint(lease, m); m.mintErr != nil {
		return
	}
	m.mintGiveWaySince = time.Time{}
	m.token, m.mintErr = e.repoToken(m.ctx, m.owner, m.name, m.repo, &e.checkTokens, e.GitHub.RepositoryChecksToken)
	if m.mintErr != nil {
		until := e.boundMintFailure(m.repo, m.mintErr, e.clock().Now(), tries)
		m.state.mintRetryAt, m.wake = until, sooner(m.wake, until)
		e.recordMintRetry(lease, m, &until)
		return
	}
	if !m.state.mintRetryAt.IsZero() {
		e.recordMintRetry(lease, m, nil)
		m.state.mintRetryAt = time.Time{}
	}
	e.mu.Lock()
	delete(e.mintFailures, m.repo)
	e.mu.Unlock()
}

func (e *Evaluator) classify(lease *pgxpool.Conn, m *member) {
	ctx, log := m.ctx, m.log
	m.class, m.now = classUnread, e.clock().Now()
	undecided, err := e.undecided(ctx, lease, m.repo)
	if err != nil {
		log.Error("dispatch: merge window: read the decision journal's undecided rows", "error", err)
	}
	m.undecided = undecided
	if e.judgesFor(m.repo) {
		if err := lease.QueryRow(ctx, `select clock_timestamp()`).Scan(&m.inputReadAt); err != nil {
			m.inputReadAt = time.Time{}
			log.Warn("dispatch: merge window: read the time before the window's read; the bot's evaluation has none", "error", err)
		}
	}
	s, err := e.snapshot(ctx, m.repo, m.now)
	if err != nil {
		log.Error("dispatch: merge window: read the window", "error", err)
		return
	}
	if s.readAt != nil {
		m.wake = giveWayAt(s, time.Time{})
	}
	for _, entry := range s.Queue {
		if entry.AgainstHeld {
			m.cost.againstHeld++
		}
	}
	m.unread = s.Unread
	heads := slices.Clone(s.MergeGroups)
	for _, p := range s.PullRequests {
		heads = append(heads, p.Head)
	}
	state, err := e.readPass(ctx, lease, m.repo, heads, m.now)
	if err != nil {
		log.Error("dispatch: merge window: read the completed input", "error", err)
		m.wake = sooner(m.wake, m.now.Add(time.Minute))
		return
	}
	if err := e.keepNotReadSince(ctx, lease, m.repo, s.Unread == notReadYet, &state, m.now); err != nil {
		log.Error("dispatch: merge window: keep when the passes began to find the repository not read", "error", err)
		m.wake = sooner(m.wake, m.now.Add(time.Minute))
		return
	}
	s = GiveWayUnreadSince(s, state.notReadSince, m.now)
	m.unread, m.wake = s.Unread, sooner(giveWayAt(s, state.notReadSince), s.rulesRetryAt)
	stored, err := storedUnreadStacks(ctx, lease, m.repo)
	if err != nil {
		log.Error("dispatch: merge window: read the times stacks have been unread from", "error", err)
		m.wake = sooner(m.wake, m.now.Add(time.Minute))
		return
	}
	prior := stored.continuing(state)
	m.unreadStacks = unreadStacksSince(s, prior, m.now)
	m.runningStacks = runningStacks(m.unreadStacks, prior)
	var stacksEnd time.Time
	s, stacksEnd = endUnreadStacks(s, m.unreadStacks, m.now, GitHubReadBound)
	if s.Unread == "" && !s.GiveWay {
		m.wake = sooner(m.wake, stacksEnd)
	}
	if s.Published, err = e.published(ctx, lease, m.repo, s); err != nil {
		log.Error("dispatch: merge window: read the runs published at heads whose queue move waits", "error", err)
		m.wake = sooner(m.wake, m.now.Add(time.Minute))
		return
	}
	build := e.Build
	if build == "" {
		build = connectionBuild()
	}
	m.snapshot, m.fingerprint = s, fingerprintOf(build, s)
	m.markGiveWayMint(state)
	recordedInput := state.pending
	if recordedInput == "" {
		recordedInput = state.completed
	}
	mintHeld := !e.ReadOnly && m.token == "" && m.now.Before(state.mintRetryAt) && m.mintGiveWaySince.IsZero()
	switch {
	case !mintHeld && recordedInput != "" && m.fingerprint == recordedInput && e.needsInputJudgement(m.repo, recordedInput, state.judgement):
		m.class = classDue
	case m.fingerprint != "" && state.completed == m.fingerprint && !state.observe:
		if !state.retryAt.IsZero() && !m.now.Before(state.retryAt) {
			m.class = classDue
		} else {
			m.class, m.wake = classCurrent, sooner(m.wake, state.retryAt)
		}
	case state.pending == m.fingerprint && m.now.Before(state.retryAt):
		m.class, m.wake = classHeld, sooner(m.wake, state.retryAt)
	default:
		m.class = classDue
	}
	if state.pending != m.fingerprint && state.completed != m.fingerprint {
		state.failures = 0
	}
	if len(m.undecided) > 0 && state.decided != m.fingerprint && m.class == classCurrent {
		m.class = classDue
	}
	if mintHeld && m.class == classDue {
		m.class, m.wake = classHeld, sooner(m.wake, state.mintRetryAt)
	}
	// A pass that waits for the next try of a failed rules read has read no rules of its own: another
	// replica may have read them since and decided under them. It decides nothing until its own read
	// is due (ReadBranchRules).
	if s.rulesWaiting && m.class == classDue {
		m.class, m.wake = classHeld, sooner(m.wake, s.rulesRetryAt)
	}
	m.fill = len(m.undecided) > 0 && state.decided == m.fingerprint && m.class != classDue
	m.state = state
}

func (m *member) markGiveWayMint(state passState) {
	if !m.snapshot.GiveWay || m.token != "" {
		return
	}
	since := state.notReadSince.Truncate(time.Microsecond)
	if m.snapshot.readAt != nil {
		since = m.snapshot.readAt.Truncate(time.Microsecond)
	}
	if !since.Equal(state.mintGiveWaySince) {
		m.mintGiveWaySince = since
	}
}

func (e *Evaluator) logMintFailure(log *slog.Logger, repo string, err error) {
	if errors.Is(err, githubapp.ErrNoChecksWrite) {
		e.noChecksWrite(log, repo)
		return
	}
	log.Error("dispatch: merge window: mint the repository's check token", "error", err)
}

func (e *Evaluator) noChecksWrite(log *slog.Logger, repo string) {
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
}

func fingerprintOf(build string, s Snapshot) string {
	s.readAt = nil
	s.GitHubReadinessCompleteAt = nil
	if s.QueueCap == 0 {
		s.Queue, s.QueueUnread = nil, ""
	} else {
		queue := make([]QueueEntry, len(s.Queue))
		for k, entry := range s.Queue {
			queue[k] = QueueEntry{Number: entry.Number}
		}
		s.Queue = queue
	}
	s.PullRequests = slices.Clone(s.PullRequests)
	for k := range s.PullRequests {
		s.PullRequests[k].Rank.Priority = nil
		s.PullRequests[k].Labels = nil
		if observation := s.PullRequests[k].GitHubReadiness; observation != nil {
			observed := observation.withoutReadTimes()
			s.PullRequests[k].GitHubReadiness = &observed
		}
	}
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
