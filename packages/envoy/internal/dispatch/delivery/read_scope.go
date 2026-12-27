package delivery

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ReadScope is what one read keeps of its own database work, so that it does not send again a
// statement whose outcome it already holds: the facts of each pull request's row its last write
// sent (StoreCommitPulls), the candidates each attribution that reads through it resolved
// (headAttribution), each branch_commits row it read (readBranchCommit), and each pull request's
// stored row its commit-pulls reads stand in from, with the version of the request's answers of it
// the row was read under (storedHistoryKeys). Its holder carries it on the read's context
// (WithReadScope) and drops it with the read. A lock guards it, since the reads on one context may
// run side by side, and a caller of candidates another caller is reading waits for that read's
// answer; a read that failed is kept by nothing, so a later caller reads again. A branch_commits
// write made under the read's context drops that row's key (writeBranchCommit), and a write of a
// pull request's row drops that pull request's stored row once the write has ended
// (upsertPullRequestHead, Attributor.freshPullRequestHead), so the read reads a row it wrote; a
// stored row read before such a drop is kept by nothing. A nil scope keeps nothing and sends every
// statement.
type ReadScope struct {
	mu         sync.Mutex
	written    map[pullRequestKey]writtenHead
	candidates map[string]*candidatesRead
	branches   map[branchCommitKey]branchCommitRead
	histories  map[pullRequestKey]heldHistory
	drops      map[pullRequestKey]uint64
}

type readScopeKey struct{}

// WithReadScope is ctx carrying scope, which the reads made on it keep their answers in.
func WithReadScope(ctx context.Context, scope *ReadScope) context.Context {
	return context.WithValue(ctx, readScopeKey{}, scope)
}

func readScopeOf(ctx context.Context) *ReadScope {
	scope, _ := ctx.Value(readScopeKey{}).(*ReadScope)
	return scope
}

type writtenHead struct {
	headSHA, headRef, baseRef, state, mergeCommit, before, readVia string
	issueKey, source, reason, title, url                           string
	historyKeys, incompleteBy, incompleteCause                     string
	historyRepo, historyBase                                       string
	credited, complete, fromEvent, reopened                        bool
	windowPending, historyDecided, keyed, stamped                  bool
	eventAt, mergedAt, incompleteAt                                moment
	stamp                                                          stampedProof
	commitKeys, commitHead, commitBase, readInputs                 string
	hasCommitKeys, hasReadInputs                                   bool
	keep                                                           keptRead
	kept                                                           bool
}

type moment struct {
	nanos int64
	set   bool
}

func momentOf(at *time.Time) moment {
	if at == nil {
		return moment{}
	}
	return moment{nanos: at.UnixNano(), set: true}
}

func writtenHeadOf(head PullRequestHead) writtenHead {
	facts := writtenHead{
		headSHA: head.HeadSHA, headRef: head.HeadRef, baseRef: head.BaseRef, state: head.State,
		source: head.AttributionSource, reason: head.AttributionReason, title: head.Title, url: head.URL,
		mergeCommit: head.MergeCommitSHA, before: head.Before, readVia: head.ReadVia,
		complete: head.AttributionComplete, fromEvent: head.FromEvent, reopened: head.Reopened,
		windowPending: head.windowAttributionPending, historyDecided: head.historyDecided,
		historyRepo: head.HistoryRepository(), historyBase: head.historyBase,
		eventAt: momentOf(head.EventAt), mergedAt: momentOf(head.MergedAt),
		incompleteBy: head.incomplete.By, incompleteCause: head.incomplete.Cause,
	}
	if head.IssueKey != nil {
		facts.issueKey, facts.credited = *head.IssueKey, true
	}
	if head.historyKeys != nil {
		var keys strings.Builder
		writeKeyList(&keys, []string{head.historyKeys.repo, head.historyKeys.base})
		writeKeyList(&keys, head.historyKeys.trailers)
		writeKeyList(&keys, head.historyKeys.mentions)
		facts.historyKeys, facts.keyed = keys.String(), true
	}
	if head.stamp != nil {
		facts.stamp, facts.stamped = *head.stamp, true
	}
	if !head.incomplete.At.IsZero() {
		facts.incompleteAt = momentOf(&head.incomplete.At)
	}
	if head.commitKeys != nil {
		var keys strings.Builder
		writeKeyList(&keys, head.commitKeys.trailers)
		writeKeyList(&keys, head.commitKeys.mentions)
		facts.commitKeys, facts.hasCommitKeys = keys.String(), true
		facts.commitHead, facts.commitBase = head.commitKeys.head, head.commitKeys.base
	}
	if head.readInputs != nil {
		facts.readInputs, facts.hasReadInputs = *head.readInputs, true
	}
	if head.keep != nil {
		facts.keep, facts.kept = *head.keep, true
	}
	return facts
}

func (s *ReadScope) wrote(head PullRequestHead) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	last, held := s.written[pullRequestKey{repo: strings.ToLower(head.Repo), number: head.Number}]
	return held && last == writtenHeadOf(head)
}

func (s *ReadScope) keepWritten(head PullRequestHead) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.written == nil {
		s.written = map[pullRequestKey]writtenHead{}
	}
	s.written[pullRequestKey{repo: strings.ToLower(head.Repo), number: head.Number}] = writtenHeadOf(head)
}

type candidatesRead struct {
	done       chan struct{}
	candidates []attributionCandidate
	abandoned  bool
}

func (s *ReadScope) attributionCandidates(ctx context.Context, key string, resolve func() ([]attributionCandidate, error)) ([]attributionCandidate, error) {
	if s == nil {
		return resolve()
	}
	for {
		s.mu.Lock()
		held, found := s.candidates[key]
		if !found {
			if s.candidates == nil {
				s.candidates = map[string]*candidatesRead{}
			}
			held = &candidatesRead{done: make(chan struct{})}
			s.candidates[key] = held
		}
		s.mu.Unlock()
		if !found {
			candidates, err := resolve()
			if err != nil {
				s.mu.Lock()
				if s.candidates[key] == held {
					delete(s.candidates, key)
				}
				s.mu.Unlock()
				held.abandoned = true
			}
			held.candidates = candidates
			close(held.done)
			return candidates, err
		}
		select {
		case <-held.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if !held.abandoned {
			return held.candidates, nil
		}
	}
}

func candidatesKey(repo, url string, inputs AttributionInputs) string {
	var key strings.Builder
	writeKeyText(&key, repo)
	writeKeyText(&key, url)
	for _, list := range [][]string{inputs.TitleOnlyKeys, inputs.TitleKeys, inputs.CitedIssues, inputs.BranchKeys, inputs.CommitKeys, inputs.BodyTrailerKeys, inputs.CommitTrailerKeys} {
		writeKeyList(&key, list)
	}
	return key.String()
}

func writeKeyText(key *strings.Builder, text string) {
	key.WriteString(strconv.Itoa(len(text)))
	key.WriteByte(':')
	key.WriteString(text)
}

func writeKeyList(key *strings.Builder, list []string) {
	if list == nil {
		key.WriteByte('-')
		return
	}
	key.WriteString(strconv.Itoa(len(list)))
	key.WriteByte('[')
	for _, text := range list {
		writeKeyText(key, text)
	}
}

type branchCommitKey struct {
	repo, branch, sha string
}

func branchCommitKeyOf(repoFull, branch, sha string) branchCommitKey {
	return branchCommitKey{repo: strings.ToLower(repoFull), branch: branch, sha: sha}
}

type branchCommitRead struct {
	answer BranchCommit
	found  bool
}

func (s *ReadScope) branchCommit(key branchCommitKey) (branchCommitRead, bool) {
	if s == nil {
		return branchCommitRead{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	read, held := s.branches[key]
	return read, held
}

func (s *ReadScope) keepBranchCommit(key branchCommitKey, read branchCommitRead) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.branches == nil {
		s.branches = map[branchCommitKey]branchCommitRead{}
	}
	s.branches[key] = read
}

func (s *ReadScope) forgetBranchCommit(key branchCommitKey) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.branches, key)
}

type heldHistory struct {
	history storedHistory
	found   bool
	version uint64
}

func (s *ReadScope) storedHistories(repo string, numbers []int32, version func(pullRequestKey) uint64,
	read func([]int32) (map[int]storedHistory, error),
) (map[int]storedHistory, error) {
	if s == nil {
		return read(numbers)
	}
	type unreadPull struct {
		pull           pullRequestKey
		version, drops uint64
	}
	repo = strings.ToLower(repo)
	stored := map[int]storedHistory{}
	var unread []unreadPull
	s.mu.Lock()
	for _, number := range numbers {
		pull := pullRequestKey{repo: repo, number: int(number)}
		laid := version(pull)
		if held, found := s.histories[pull]; found && held.version == laid {
			if held.found {
				stored[pull.number] = held.history
			}
			continue
		}
		unread = append(unread, unreadPull{pull: pull, version: laid, drops: s.drops[pull]})
	}
	s.mu.Unlock()
	if len(unread) == 0 {
		return stored, nil
	}
	asked := make([]int32, len(unread))
	for index, pull := range unread {
		asked[index] = int32(pull.pull.number)
	}
	answer, err := read(asked)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.histories == nil {
		s.histories = map[pullRequestKey]heldHistory{}
	}
	for _, pull := range unread {
		history, found := answer[pull.pull.number]
		if found {
			stored[pull.pull.number] = history
		}
		if s.drops[pull.pull] == pull.drops {
			s.histories[pull.pull] = heldHistory{history: history, found: found, version: pull.version}
		}
	}
	return stored, nil
}

func (s *ReadScope) forgetStoredHistory(repo string, number int) {
	if s == nil {
		return
	}
	pull := pullRequestKey{repo: strings.ToLower(repo), number: number}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.histories, pull)
	if s.drops == nil {
		s.drops = map[pullRequestKey]uint64{}
	}
	s.drops[pull]++
}
