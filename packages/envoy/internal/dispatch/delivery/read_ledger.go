package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// CallKind names a call a read of GitHub makes, as its ReadLedger enters it.
type CallKind string

const (
	CallSlotWait           CallKind = "call-slot wait"
	CallMint               CallKind = "token mint"
	CallInstallationLookup CallKind = "installation lookup"
	CallGrantRead          CallKind = "installation grant read"
	CallPullsList          CallKind = "pulls list"
	CallForkParent         CallKind = "fork parent read"
	CallParentInstallation CallKind = "parent installation lookup"
	CallParentMint         CallKind = "parent token mint"
	CallCommitPages        CallKind = "commit pages"
	CallComparePages       CallKind = "compare pages"
	CallMemoHit            CallKind = "memo hit"
	CallRefreshMint        CallKind = "refresh token mint"
	CallOwnRepository      CallKind = "own-repository read"
	CallPullDetail         CallKind = "pull request detail"
	CallDispatchRead       CallKind = "read of Dispatch's own rows"
)

// ReadOutcome is how one call of a read ended: whole, refused for good (commitReadRefusedForGood,
// a repository the App cannot read, a pull request GitHub does not find), failed, or cut by the
// GitHub deadline on the read's context (CutByGitHubDeadline).
type ReadOutcome string

const (
	ReadWhole   ReadOutcome = "whole"
	ReadRefused ReadOutcome = "refused"
	ReadFailed  ReadOutcome = "failed"
	ReadCut     ReadOutcome = "cut"
)

// PullIdentity is the full identity of the pull request a call was about: the repository its row
// is stored under, its number, the repository of its head, the repository it was read through
// (read_via), its own base repository, and its place in the read's answer. Two pull requests one
// read keys alike, a parent's and a fork's of one number, differ in their base repository and their
// place (readThroughRowKey).
type PullIdentity struct {
	Repo     string
	Number   int
	HeadRepo string
	ReadVia  string
	BaseRepo string
	Index    int
}

func (p PullIdentity) same(q PullIdentity) bool {
	return p.Index == q.Index && p.sameAcrossReads(q)
}

func (p PullIdentity) sameAcrossReads(q PullIdentity) bool {
	return strings.EqualFold(p.Repo, q.Repo) && p.Number == q.Number && strings.EqualFold(p.HeadRepo, q.HeadRepo) &&
		strings.EqualFold(p.ReadVia, q.ReadVia) && strings.EqualFold(p.BaseRepo, q.BaseRepo)
}

// ReadEntry is one call of a read as it ended: its kind, its outcome, its error, and for a call
// about one pull request that pull request's identity. A history read (History: the pull
// request's commit pages or compare pages, or a memo hit of either) also names the head commit
// whose history it read.
type ReadEntry struct {
	Kind    CallKind
	Outcome ReadOutcome
	Err     error
	Pull    *PullIdentity
	History bool
	Head    string

	failsRead bool
}

// ReadLedger is what one read of GitHub for one commit made and how each call ended, kept by the
// read as each call ends (Attributor.ReadCommitPulls, ReadThroughCommitPulls and the merge-time
// refresh's read): every consumer of the read answers whether it was cut, what fails its claim and
// whether it may be stored from these entries alone, and classifies nothing afterwards. Its zero
// value, and a nil one, hold no entry.
type ReadLedger struct {
	sha     string
	entries []ReadEntry
	heads   []ledgerHead
}

type ledgerHead struct {
	pull PullIdentity
	head PullRequestHead
}

func newReadLedger(sha string) *ReadLedger {
	return &ReadLedger{sha: sha}
}

func (l *ReadLedger) enter(ctx context.Context, entry ReadEntry) ReadEntry {
	if entry.Pull != nil {
		pull := *entry.Pull
		entry.Pull = &pull
	}
	entry.Kind = callKindOf(entry.Kind, entry.Err)
	entry.Outcome = outcomeOf(ctx, entry.Err)
	l.entries = append(l.entries, entry)
	return entry
}

func callKindOf(kind CallKind, err error) CallKind {
	var slot *slotWaitError
	var lookup *githubapp.InstallationLookupError
	switch {
	case errors.As(err, &slot):
		return CallSlotWait
	case errors.As(err, &lookup) && lookup.Grant:
		return CallGrantRead
	case errors.As(err, &lookup):
		return CallInstallationLookup
	}
	return kind
}

func outcomeOf(ctx context.Context, err error) ReadOutcome {
	switch {
	case err == nil:
		return ReadWhole
	case CutByGitHubDeadline(ctx, err):
		return ReadCut
	case commitReadRefusedForGood(err), errors.Is(err, ErrPullRequestNotFound):
		return ReadRefused
	}
	return ReadFailed
}

func (l *ReadLedger) enterHistory(ctx context.Context, calls []historyCall, pull PullIdentity, head string) {
	for _, call := range calls {
		_, limited := githubapp.AsRateLimit(call.err)
		l.enter(ctx, ReadEntry{Kind: call.kind, Pull: &pull, Err: call.err, History: true, Head: head, failsRead: limited})
	}
}

func (l *ReadLedger) keep(pull PullIdentity, head PullRequestHead) {
	l.heads = append(l.heads, ledgerHead{pull: pull, head: head})
}

// Entries is every call the read entered, in the order the calls ended.
func (l *ReadLedger) Entries() []ReadEntry {
	if l == nil {
		return nil
	}
	return slices.Clone(l.entries)
}

// Cut reports whether the GitHub deadline cut any call of the read.
func (l *ReadLedger) Cut() bool {
	return l != nil && slices.ContainsFunc(l.entries, func(entry ReadEntry) bool { return entry.Outcome == ReadCut })
}

// CutHeadsClosedUnmerged reports whether the deadline cut the read, and every call it cut is the
// history read of a pull request the read's own answer names closed and unmerged, matched by its
// full identity. Such a pull request changes no comparison, so the read answers its own commit as a
// whole read answers it (HeadAnswers.WithOwn).
func (l *ReadLedger) CutHeadsClosedUnmerged() bool {
	if l == nil {
		return false
	}
	cut := false
	for _, entry := range l.entries {
		if entry.Outcome != ReadCut {
			continue
		}
		cut = true
		if !entry.History || entry.Pull == nil {
			return false
		}
		held, found := l.headOf(*entry.Pull)
		if !found || held.State != "closed" {
			return false
		}
	}
	return cut
}

func (l *ReadLedger) headOf(pull PullIdentity) (PullRequestHead, bool) {
	for _, held := range l.heads {
		if held.pull.same(pull) {
			return held.head, true
		}
	}
	return PullRequestHead{}, false
}

func (l *ReadLedger) historyOf(pull PullIdentity) (ReadEntry, bool) {
	for _, entry := range l.entries {
		if entry.History && entry.Pull != nil && entry.Outcome != ReadWhole && entry.Pull.same(pull) {
			return entry, true
		}
	}
	return ReadEntry{}, false
}

var errPastHeadUnattributed = errors.New("the read left a pull request at a past head without a complete attribution")

// Failing is the failure that fails the claim of the read for issueKey's results, and nil where
// no failure but the deadline's cuts leaves the read short: the first call that fails the whole
// read and was not cut (a failed or refused mint or pulls list, a parent lookup that leaves a pull
// request unread); else the first history read, failed or refused but not cut, of a pull request
// whose head is past the read's commit and whose attribution the read left incomplete, crediting
// another issue or none; else, for such a pull request with no history read that failed, an error
// that names its repository, number and head. So it is never nil for a read that leaves such a pull
// request short where the deadline cut nothing of it, and a claim it fails always names a cause, a
// joining read's included (EarlierRead.Failing).
func (l *ReadLedger) Failing(issueKey string) error {
	if l == nil {
		return nil
	}
	for _, entry := range l.entries {
		if entry.failsRead && (entry.Outcome == ReadFailed || entry.Outcome == ReadRefused) {
			return entry.Err
		}
	}
	var unread *ledgerHead
	for index := range l.heads {
		held := &l.heads[index]
		if !unattributedPastHead(held.head, l.sha, issueKey) {
			continue
		}
		entry, found := l.historyOf(held.pull)
		switch {
		case found && entry.Outcome != ReadCut:
			return entry.Err
		case !found && unread == nil:
			unread = held
		}
	}
	if unread != nil {
		return fmt.Errorf("%w: %s#%d at %s", errPastHeadUnattributed, unread.pull.Repo, unread.pull.Number, unread.head.HeadSHA)
	}
	return nil
}

func unattributedPastHead(head PullRequestHead, sha, issueKey string) bool {
	return (head.State == "open" || head.State == "merged") && head.HeadSHA != sha &&
		!head.AttributionComplete && (head.IssueKey == nil || *head.IssueKey != issueKey)
}

// readError is the error of the first call that fails the whole read, cut or not: the error
// ReadCommitPulls answers beside its rows.
func (l *ReadLedger) readError() error {
	for _, entry := range l.entries {
		if entry.failsRead && entry.Outcome != ReadWhole {
			return entry.Err
		}
	}
	return nil
}

// cutError is the first call of the read the deadline cut, as an error that names the call and
// the pull request it was about, and nil where the deadline cut none.
func (l *ReadLedger) cutError() error {
	if l == nil {
		return nil
	}
	for _, entry := range l.entries {
		if entry.Outcome == ReadCut {
			return &readCutError{entry: entry}
		}
	}
	return nil
}

type readCutError struct {
	entry ReadEntry
}

func (e *readCutError) Error() string {
	if pull := e.entry.Pull; pull != nil {
		return fmt.Sprintf("the GitHub deadline cut the %s of %s#%d: %v", e.entry.Kind, pull.Repo, pull.Number, e.entry.Err)
	}
	return fmt.Sprintf("the GitHub deadline cut the %s: %v", e.entry.Kind, e.entry.Err)
}

func (e *readCutError) Unwrap() error { return e.entry.Err }

// DisagreesWith reports whether l and other hold a pull request of the same full identity, but
// for the place each read's answer gave it, at a different row: two reads of one request that
// GitHub answered apart.
func (l *ReadLedger) DisagreesWith(other *ReadLedger) bool {
	if l == nil || other == nil {
		return false
	}
	for _, mine := range l.heads {
		for _, theirs := range other.heads {
			if mine.pull.sameAcrossReads(theirs.pull) && !sameRow(mine.head, theirs.head) {
				return true
			}
		}
	}
	return false
}

func sameRow(a, b PullRequestHead) bool {
	return strings.EqualFold(a.Repo, b.Repo) && a.Number == b.Number && a.HeadSHA == b.HeadSHA && a.HeadRef == b.HeadRef &&
		a.BaseRef == b.BaseRef && a.State == b.State && sameText(a.IssueKey, b.IssueKey) &&
		a.AttributionComplete == b.AttributionComplete && a.MergeCommitSHA == b.MergeCommitSHA &&
		sameMoment(a.MergedAt, b.MergedAt) && a.ReadVia == b.ReadVia
}

// Storable is the answer of a read delivery made that the GitHub deadline cut nowhere, the one
// value StoreCommitPulls writes and RecordCommitPullAnswered records (CommitPulls.Storable).
type Storable struct {
	pulls CommitPulls
}
