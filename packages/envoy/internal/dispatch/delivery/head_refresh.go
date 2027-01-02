package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func headRow(repoFull, readVia string, payload pullRequestPayload, attributed headAttributionResult, checkedAt *time.Time) PullRequestHead {
	var verifiedRepository string
	var author string
	var size pullSizeObservation
	ownPull := strings.EqualFold(payload.Base.Repo.FullName, repoFull)
	if ownPull {
		verifiedRepository = headRepositoryOf(payload, repoFull)
		author = payload.User.Login
		size = payload.sizeObservation()
	}
	return PullRequestHead{
		Repo: repoFull, Number: payload.Number, HeadSHA: payload.Head.SHA, HeadRef: payload.Head.Ref,
		VerifiedHeadRepository: verifiedRepository,
		headRepositoryDeleted:  payload.headRepositoryDeleted,
		PullRequestAuthor:      author,
		BaseRef:                payload.Base.Ref, State: PullRequestHeadState(payload.State, payload.Merged || payload.MergedAt != nil),
		BaseSHA:  payload.Base.SHA,
		IssueKey: attributed.issueKey, AttributionSource: attributed.source, AttributionReason: attributed.reason,
		AttributionComplete: attributed.complete, Title: payload.Title, URL: payload.HTMLURL,
		ReadVia:          readVia,
		PullRepositoryID: payload.Base.Repo.ID, PullRequestID: payload.ID,
		EventAt: payload.UpdatedAt, CheckedAt: checkedAt, MergeCommitSHA: mergeCommitOf(payload),
		MergedAt: payload.MergedAt, commitKeys: readCommitKeys(payloadCommitHead(payload), attributed.messages),
		readInputs: readInputsOf(attributed, checkedAt, true),
		keptForID:  attributed.keptForID, creditableByID: attributed.creditableByID,
		itemWordsRefused: attributed.wordsRefused,
		fileCounts:       size.Counts, fileCountsReadAt: payload.fileCountsReadAt, pullCreatedAt: size.CreatedAt,
	}
}

func payloadCommitHead(payload pullRequestPayload) commitHead {
	return commitHead{
		sha: payload.Head.SHA, base: payload.Base.Ref, commits: payload.Commits,
		merged: payload.Merged || payload.MergedAt != nil, baseRead: true,
	}
}

func headRepositoryOf(payload pullRequestPayload, repoFull string) string {
	if payload.Head.Repo == nil {
		return ""
	}
	if base := payload.Base.Repo.FullName; base != "" && strings.EqualFold(payload.Head.Repo.FullName, base) {
		return repoFull
	}
	return payload.Head.Repo.FullName
}

func crossRepositoryBase(payload pullRequestPayload, repoFull string) string {
	base := payload.Base.Repo.FullName
	if payload.Head.Repo == nil || base == "" || strings.EqualFold(base, repoFull) || !strings.EqualFold(payload.Head.Repo.FullName, repoFull) {
		return ""
	}
	return base
}

func mergeCommitOf(payload pullRequestPayload) string {
	if payload.MergeCommitSHA == nil {
		return ""
	}
	return *payload.MergeCommitSHA
}

func (a *Attributor) attributePayload(ctx context.Context, waits pageClock, q store.Queryer, client *githubapp.Client, messages *CommitMessageReads, token, heldTo, pullRepo, commitsRepo string, payload pullRequestPayload) (headAttributionResult, error) {
	headRepo := heldHeadRepository(payload, heldTo, pullRepo)
	attributed, err := a.attributeHead(ctx, waits, slog.Default(), q, client, func(context.Context) (string, error) { return token, nil },
		messages, headCommitRead{at: payloadCommitHead(payload)}, heldFacts(heldTo, pullRepo, payload), headRepo, commitsRepo, payload.Number)
	if err == nil && payload.headRepositoryDeleted {
		attributed.complete = true
	}
	return attributed, err
}

func payloadFacts(repoFull string, payload pullRequestPayload) attributionFacts {
	return attributionFacts{
		Repo: repoFull, URL: payload.HTMLURL, Title: payload.Title, Body: payload.Body,
		HeadRef: payload.Head.Ref,
		pull:    PullRequestKey{Repo: payload.Base.Repo.FullName, Number: payload.Number},
		row:     PullRequestKey{Repo: repoFull, Number: payload.Number},
		ids:     pullIdentity{repositoryID: payload.Base.Repo.ID, pullID: payload.ID},
	}
}

func heldFacts(heldTo, pullRepo string, payload pullRequestPayload) attributionFacts {
	facts := payloadFacts(heldTo, payload)
	if !strings.EqualFold(heldTo, pullRepo) {
		facts.Title, facts.Body = "", ""
	}
	facts.ids, facts.row.Repo = heldIdentity(heldTo, pullRepo, payload), pullRepo
	return facts
}

// heldIdentity is GitHub's ids of payload's pull request as attribution holds it to heldTo. A pull
// request held to its head repository rather than its own is held by that head repository's id
// (pullIdentity.heldID), since its own is the parent's, which the fork's project does not record:
// a row of the parent's pull request read through the fork (heldTo is the row's read_via, not
// pullRepo, its key), and an answer keyed under the fork whose head is in the fork and whose base
// is another repository (crossRepositoryBase), the parent's pull request where the App is
// installed on the parent (readThroughRowKey, readOwnRepository). A head GitHub named no id of,
// or no repository at all, holds nothing. repositoryID stays the pull request's own, which a task
// binding names it by.
func heldIdentity(heldTo, pullRepo string, payload pullRequestPayload) pullIdentity {
	ids := pullIdentity{repositoryID: payload.Base.Repo.ID, pullID: payload.ID}
	if strings.EqualFold(heldTo, pullRepo) && crossRepositoryBase(payload, heldTo) == "" {
		return ids
	}
	ids.heldToHead = true
	if payload.Head.Repo != nil {
		ids.headRepositoryID = payload.Head.Repo.ID
	}
	return ids
}

func heldHeadRepository(payload pullRequestPayload, heldTo, pullRepo string) string {
	if payload.Head.Repo != nil && !strings.EqualFold(heldTo, pullRepo) {
		return heldTo
	}
	return headRepositoryOf(payload, heldTo)
}

// RefreshPullRequestHead reads one pull request through the App and writes its head row: the
// reconcile's per-row step. A pull request GitHub cannot find, and a repository the App cannot
// read (no installation, or a repository or resource its token is refused), leave the row as it
// is, stamped so the batch moves on and does not warn about the same row every pass. A name
// GitHub does not allow (refs.SplitGitHubRepo's refs.ErrNotGitHubRepo) is stamped the same
// way, before any GitHub call, and comes back as that error, so the reconcile warns of the row on
// the pass that stamps it and not on every pass; a rate limit remains available through
// githubapp.AsRateLimit and stops the batch. A commit list GitHub fails to return now, any
// failure but those it refuses for good (commitReadRefusedForGood), such as an outage status, a
// timeout or a broken connection, leaves the row incomplete and unread, keeping its issue and its
// rule, so the next pass reads it again (StalePullRequestHeads), as the intake leaves an
// envelope's row it could not complete. A parent's pull request is stamped instead, and read again
// an hour later (ReadParentPullRequests). The refresh returns nil, since attributeHead noted the
// failure on the pass's attempt, and the merge window gets only its delayed link read for such an
// open row (freshPullRequestHead). A commit list GitHub refuses for good (a status that is no
// outage, a page past commitPageLimit, a page that does not decode, a repository the App cannot
// read) stamps the row, and that write, being incomplete, leaves the issue the row holds standing,
// so the row is not read again at every pass; a later write that leaves it unread
// (UpsertPullRequestHead), an event or a link change, has it read again.
//
// repoFull is the key StalePullRequestHeads read off the row: the token is minted for it, the
// attribution holds the pull request's issue to it, and the row is written and stamped under it.
//
// broker is the reconcile's own, so a row this pass re-judges under a newer attribution rule
// records the move on both issues (UpsertPullRequestHead).
//
// The write judges the read's attribution again (UpsertPullRequestHead). A refused commit read
// stays refused in that check while commits could still decide, so a provisional title or body
// mention does not force another read. The refresh's reads wait between their tries on the
// Attributor's page clock (readGitHubPage: the real clock NewAttributor gives it), as the results
// route that calls it needs; the reconcile's own reads and the merge window reconcile's owed ones
// (refreshPullRequestHead) wait on that reconcile's clock.
//
// messages is the results read's memo of its commit-message reads, so a merge-time refresh and a
// discovery of the same read page one pull request's commits once (CommitMessageReads), and nil
// for every other caller.
func (a *Attributor) RefreshPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker, messages *CommitMessageReads,
	repoFull string, number int, now time.Time,
) error {
	_, err := a.freshPullRequestHead(ctx, a.waits, pool, client, broker, messages, repoFull, number, now, headReadMode{})
	return err
}

// FreshHead is one pull request as a read of GitHub answered it a moment ago, after its row was
// stored. Overtaken says that a change in Dispatch, such as a link, overtook the read's
// attribution, so IssueKey is the issue of before that change, and only the pull request's next
// read answers its issue.
type FreshHead struct {
	PullRequestHead
	Overtaken             bool
	HeadRepository        string
	Locked                bool
	BaseArchived          bool
	CloseCommitReadFailed bool
	CommitReadUnanswered  bool
}

// FromFork reports whether the head is outside the pull request's own repository, including a deleted fork.
func (h FreshHead) FromFork() bool { return !headInOwnRepository(h.Repo, h.HeadRepository) }

// Callers can recognize rate limits with githubapp.AsRateLimit. Its reads wait between their
// tries on the Attributor's page clock, as RefreshPullRequestHead's do.
func (a *Attributor) FreshPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull string, number int, now time.Time,
) (FreshHead, bool, error) {
	read, err := a.freshPullRequestHead(ctx, a.waits, pool, client, broker, nil, repoFull, number, now, headReadMode{forClose: true})
	return read.head, read.answered, err
}

func (a *Attributor) servesWindow(repo string) bool {
	return slices.ContainsFunc(a.mergeWindow, func(configured string) bool { return strings.EqualFold(configured, repo) })
}

func (a *Attributor) refreshPullRequestHead(
	ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull string, number int, now time.Time,
) (attributed, missing bool, err error) {
	read, err := a.freshPullRequestHead(ctx, waits, pool, client, broker, nil, repoFull, number, now, headReadMode{owedRead: true, ownPullRequest: true})
	return read.answered && read.head.AttributionComplete, errors.Is(read.refusal, ErrPullRequestNotFound), err
}

type headRefresh struct {
	head     FreshHead
	answered bool
	applied  bool
	refused  bool
	refusal  error
}

type headReadMode struct {
	owedRead       bool
	forClose       bool
	ownPullRequest bool
	taskBase       *taskPullBaseRead
}

func refusalStands(read headRead) bool {
	return read.commitReadRefused && !read.commitReadUnanswered
}

func (a *Attributor) freshPullRequestHead(
	ctx context.Context, waits pageClock, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	messages *CommitMessageReads, repoFull string, number int, now time.Time, mode headReadMode,
) (headRefresh, error) {
	var read headRead
	var stamp bool
	err := store.AsOwnerIn(ctx, pool, store.OwnerStoresPullRequestHeads, func(q store.Queryer) error {
		var err error
		read, stamp, err = a.readPullRequestHead(ctx, waits, q, client, messages, repoFull, number, now, mode.forClose, mode.forClose || mode.ownPullRequest, mode.taskBase)
		return err
	})
	refusal := read.refusal
	if refusal == nil {
		refusal = err
	}
	if refusal != nil && observedItemReadRefused(refusal) {
		if refuseErr := refuseObservedItemRead(ctx, pool, PullRequestKey{Repo: refs.RepoKey(repoFull), Number: number}, now); refuseErr != nil {
			return headRefresh{refusal: read.refusal}, errors.Join(err, refuseErr)
		}
	}
	if stamp {
		if mode.taskBase != nil {
			return headRefresh{refusal: read.refusal}, errors.Join(err, read.refusal)
		}
		if !mode.owedRead && a.servesWindow(repoFull) {
			return headRefresh{refusal: read.refusal}, errors.Join(err, stampRefusedWindowHead(ctx, pool, repoFull, number, read.head.unreadMarks, now))
		}
		return headRefresh{refusal: read.refusal}, errors.Join(err, MarkPullRequestHeadChecked(ctx, pool, repoFull, number, read.head.unreadMarks, now))
	}
	if err != nil {
		return headRefresh{}, err
	}
	head := &read.head
	if mode.taskBase != nil {
		if !mode.taskBase.matches(*head) {
			return headRefresh{}, fmt.Errorf("base read of %s#%d no longer names the bound merged pull", repoFull, number)
		}
		if head.BaseRef == "" {
			return headRefresh{}, nil
		}
		head.taskBase = mode.taskBase
	}
	head.windowAttributionPending = !mode.owedRead && head.State == "open" && !head.AttributionComplete &&
		!refusalStands(read) && a.servesWindow(head.Repo)
	written, err := upsertPullRequestHead(store.AsideFromRequest(ctx), pool, broker, *head)
	if err != nil {
		return headRefresh{}, err
	}
	if read.refusal != nil && !written.applied {
		return headRefresh{refusal: read.refusal}, nil
	}
	return headRefresh{
		head: FreshHead{
			PullRequestHead:       *head,
			Overtaken:             written.overtaken,
			HeadRepository:        read.headRepo,
			Locked:                read.locked,
			BaseArchived:          read.baseArchived,
			CloseCommitReadFailed: read.closeCommitReadErr != nil,
			CommitReadUnanswered: read.commitReadUnanswered ||
				(read.closeCommitReadErr != nil && !commitReadRefusedForGood(read.closeCommitReadErr)),
		},
		answered: true,
		applied:  written.applied,
		refused:  written.refused,
	}, nil
}

type headRead struct {
	head                 PullRequestHead
	refusal              error
	headRepo             string
	commitReadRefused    bool
	commitReadUnanswered bool
	closeCommitReadErr   error
	locked               bool
	baseArchived         bool
}

func (a *Attributor) readPullRequestHead(
	ctx context.Context, waits pageClock, q store.Queryer, client *githubapp.Client,
	messages *CommitMessageReads, repoFull string, number int, now time.Time, forClose, ownPullRequest bool, taskBase *taskPullBaseRead,
) (headRead, bool, error) {
	marks, err := unreadMarksMade(ctx, q)
	if err != nil {
		return headRead{}, false, err
	}
	refused := headRead{head: PullRequestHead{unreadMarks: marks}}
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return refused, true, err
	}
	readVia, ownRepo, err := pullRequestReadVia(ctx, q, repoFull, number)
	if err != nil {
		return headRead{}, false, err
	}
	if taskBase != nil && readVia != taskBase.readVia {
		return headRead{}, false, fmt.Errorf("base read of %s#%d changed installation route", repoFull, number)
	}
	heldTo, tokenOwner, tokenRepo := repoFull, owner, repo
	if readVia != "" {
		heldTo = readVia
		if tokenOwner, tokenRepo, err = refs.SplitGitHubRepo(readVia); err != nil {
			return refused, true, err
		}
	}
	token, err := client.RepositoryToken(ctx, tokenOwner, tokenRepo)
	if err != nil {
		if RepositoryUnreadable(err) {
			refused.refusal = err
			return refused, true, nil
		}
		return headRead{}, false, fmt.Errorf("mint installation token for %s PR #%d: %w", repoFull, number, err)
	}
	commitsRepo, commitsToken := repoFull, token
	var payload pullRequestPayload
	if ownRepo != "" && readVia == "" && !ownPullRequest {
		own, ownPayload, ownToken, err := a.readOwnRepository(ctx, waits, client, repoFull, ownRepo, number)
		if err != nil {
			return headRead{}, false, err
		}
		if own != "" {
			payload, commitsRepo, commitsToken = ownPayload, own, ownToken
		}
	}
	if commitsRepo == repoFull {
		if payload, err = fetchPullRequestPayload(ctx, waits, client, token, owner, repo, number); err != nil {
			if errors.Is(err, ErrPullRequestNotFound) || RepositoryUnreadable(err) {
				refused.refusal = err
				return refused, true, nil
			}
			return headRead{}, false, err
		}
	}
	if headRepositoryOf(payload, repoFull) == "" && !payload.headRepositoryDeleted {
		refusal := fmt.Errorf("GitHub did not name the head repository of %s#%d", repoFull, number)
		if forClose || taskBase != nil || readVia != "" || payload.State != "open" || payload.Merged || payload.MergedAt != nil {
			return headRead{}, false, refusal
		}
		if payload.Number != number || payload.ID <= 0 || payload.UpdatedAt == nil ||
			payload.Head.SHA == "" || payload.Head.Ref == "" || payload.Base.Ref == "" ||
			payload.HTMLURL == "" || payload.Title == "" {
			return headRead{}, false, fmt.Errorf("GitHub returned incomplete head facts for %s#%d", repoFull, number)
		}
		head := headRow(repoFull, "", payload, headAttributionResult{source: string(sourceNone)}, nil)
		head.unreadMarks = marks
		return headRead{head: head, refusal: refusal}, false, nil
	}
	attributed, err := a.attributePayload(ctx, waits, q, client, messages, commitsToken, heldTo, repoFull, commitsRepo, payload)
	if err != nil {
		return headRead{}, false, err
	}
	var closeCommitReadErr error
	if forClose && attributed.ownHead && attributed.named && attributed.rank == rankSingleTitle {
		_, closeCommitReadErr = messages.read(ctx, waits, client, func() (string, error) { return token, nil }, owner, repo, number)
		if limited, ok := githubapp.AsRateLimit(closeCommitReadErr); ok {
			return headRead{}, false, limited
		}
		if closeCommitReadErr != nil {
			githubreads.NoteFailuref(ctx, "read commits before closing %s PR #%d: %w", repoFull, number, closeCommitReadErr)
		}
	}
	checkedAt := &now
	if attributed.commitReadUnanswered && readVia == "" {
		checkedAt = nil
	}
	headRepo := heldHeadRepository(payload, heldTo, repoFull)
	facts := heldFacts(heldTo, repoFull, payload)
	facts.CommitMessages = attributed.messages
	head := headRow(repoFull, "", payload, attributed, checkedAt)
	head.owesRead = attributed.commitReadUnanswered && readVia != ""
	head.HeldRepositoryID = facts.ids.storedHeldID()
	head.unreadMarks = marks
	head.attributionCheck = &headAttributionCheck{
		attributor: a, facts: facts, headRepo: headRepo, readVia: readVia, commitReadRefused: attributed.commitReadRefused,
	}
	head.itemEvidence = itemEvidenceOf(facts, payloadFacts(repoFull, payload), headRepo, a, attributed.whole)
	if head.State == "open" && a.readsMergeBotClaims(repoFull) {
		head.windowClaimRead = true
		if payload.Head.Repo != nil {
			head.windowClaimKey = dispatchClaimKey(payload.Body)
		}
		head.windowClaimInRepo = headInOwnRepository(repoFull, headRepositoryOf(payload, repoFull))
	}
	return headRead{
		head:                 head,
		headRepo:             headRepo,
		locked:               payload.Locked,
		baseArchived:         payload.Base.Repo.Archived,
		commitReadRefused:    attributed.commitReadRefused,
		commitReadUnanswered: attributed.commitReadUnanswered,
		closeCommitReadErr:   closeCommitReadErr,
	}, false, nil
}

func (a *Attributor) readOwnRepository(ctx context.Context, waits pageClock, client *githubapp.Client, repoFull, own string, number int) (string, pullRequestPayload, string, error) {
	owner, repo, err := refs.SplitGitHubRepo(own)
	if err != nil {
		return "", pullRequestPayload{}, "", nil
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		if RepositoryUnreadable(err) || errors.Is(err, githubapp.ErrInstallationSuspended) {
			return "", pullRequestPayload{}, "", nil
		}
		return "", pullRequestPayload{}, "", fmt.Errorf("mint installation token for %s PR #%d, the pull request %s#%d is: %w", own, number, repoFull, number, err)
	}
	payload, err := fetchPullRequestPayload(ctx, waits, client, token, owner, repo, number)
	if err != nil {
		if errors.Is(err, ErrPullRequestNotFound) || RepositoryUnreadable(err) {
			return "", pullRequestPayload{}, "", nil
		}
		return "", pullRequestPayload{}, "", err
	}
	if crossRepositoryBase(payload, repoFull) == "" {
		return "", pullRequestPayload{}, "", nil
	}
	return own, payload, token, nil
}

// ReadPullRequestHead reads exactly what RefreshPullRequestHead reads, but writes nothing.
// Its caller adds the answer to its request's HeadAnswers instead of the shared store. Its reads
// wait between their tries on the Attributor's page clock, as RefreshPullRequestHead's do, and its
// commit-message read goes through messages, the results read's memo, as RefreshPullRequestHead's.
func (a *Attributor) ReadPullRequestHead(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads,
	repoFull string, number int, now time.Time, answers HeadAnswers,
) (CommitPulls, error) {
	var read headRead
	var stamp bool
	err := store.AsOwnerIn(ctx, pool, store.OwnerAttributesPullRequests, func(q store.Queryer) error {
		var err error
		read, stamp, err = a.readPullRequestHead(ctx, a.waits, q, client, messages, repoFull, number, now, false, false, nil)
		return err
	})
	if !stamp {
		if err != nil {
			return CommitPulls{}, err
		}
		return CommitPulls{Heads: []PullRequestHead{read.head}}, nil
	}
	pulls, found, readErr := refreshStamp(ctx, pool, repoFull, number, now, answers)
	if readErr != nil || !found {
		return CommitPulls{}, errors.Join(err, readErr)
	}
	return pulls, err
}

// refreshStamp is the answer a read-only refresh gives its request where the writer's refresh would
// stamp the row it could not read (MarkPullRequestHeadChecked): the row as the request reads it
// (headForRefresh), read at now, and false where no row is stored.
func refreshStamp(ctx context.Context, q store.Queryer, repoFull string, number int, now time.Time, answers HeadAnswers) (CommitPulls, bool, error) {
	head, found, err := headForRefresh(ctx, q, repoFull, number, answers)
	if err != nil || !found {
		return CommitPulls{}, false, err
	}
	head.CheckedAt = &now
	return CommitPulls{Heads: []PullRequestHead{head}, stamped: true}, true, nil
}

// RepositoryUnreadable reports whether err is the App saying it cannot read a repository: it is
// installed on none that covers it (githubapp.ErrNoInstallation), or its token is refused the
// repository or the resource (githubapp.ErrRepositoryUnreadable, a 403 or 404 that
// githubapp.RateLimit does not read as a rate limit; the pull request read makes its own 404
// ErrPullRequestNotFound instead). Both are GitHub's answer about the repository and not a read
// that failed: no retry changes either until someone gives the App the repository, while a rate
// limit, a 5xx and a transport failure are reads to make again. So the reconcile stamps the row
// read rather than warning about it and reading it again at every pass, and the results route
// counts a pull request an issue links in such a repository for nothing, as it counts one GitHub
// answers 404 for (issues' Server.linkedRepositoryHolds).
func RepositoryUnreadable(err error) bool {
	return errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrRepositoryUnreadable)
}
