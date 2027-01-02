package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func parentRepositoryOf(payload pullRequestPayload, repoFull, forkParent string) string {
	base := crossRepositoryBase(payload, repoFull)
	if base == "" || !strings.EqualFold(base, forkParent) {
		return ""
	}
	return base
}

func readThroughRowKey(ctx context.Context, client *githubapp.Client, payload pullRequestPayload, repoFull string, forkParent func(context.Context) (string, error)) (key, readVia, ownRepo, ownToken string, skip bool, err error) {
	base := crossRepositoryBase(payload, repoFull)
	if base == "" {
		return repoFull, "", "", "", false, nil
	}
	parentOfFork, err := forkParent(ctx)
	if err != nil {
		if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
			return "", "", "", "", true, nil
		}
		_, limited := githubapp.AsRateLimit(err)
		return "", "", "", "", !limited, fmt.Errorf("read the parent of %s, which %s#%d may be a pull request of: %w", repoFull, base, payload.Number, err)
	}
	parent := parentRepositoryOf(payload, repoFull, parentOfFork)
	if parent == "" {
		slog.Info("dispatch delivery: a commit's pull request is of a repository neither its own nor its parent",
			"repo", repoFull, "number", payload.Number, "base_repo", base, "parent", parentOfFork)
		return "", "", "", "", true, nil
	}
	parentOwner, parentName, splitErr := refs.SplitGitHubRepo(parent)
	if splitErr != nil {
		return repoFull, "", "", "", false, nil
	}
	installed, err := installedForEvents(ctx, client, parentOwner, parentName)
	if err != nil {
		if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
			return "", "", "", "", true, nil
		}
		_, limited := githubapp.AsRateLimit(err)
		return "", "", "", "", !limited, fmt.Errorf("read whether the App is installed on %s, the repository of %s#%d: %w", parent, parent, payload.Number, err)
	}
	if !installed {
		return parent, repoFull, "", "", false, nil
	}
	token, err := client.RepositoryToken(ctx, parentOwner, parentName)
	if err != nil {
		_, limited := githubapp.AsRateLimit(err)
		return "", "", "", "", !limited, fmt.Errorf("mint the installation token of %s, the repository of %s#%d: %w", parent, parent, payload.Number, err)
	}
	return repoFull, "", parent, token, false, nil
}

// ReadThroughCommitPulls teaches Dispatch the pull requests GitHub names for one commit
// (`GET /repos/{o}/{r}/commits/{sha}/pulls`) and writes each one's head row, so a result
// recorded at the head of a pull request no event has reached Dispatch for stands at it at once.
// It is its two halves in turn: ReadCommitPullsForWrite asks GitHub, records repoFull's GitHub id
// and answers the rows, and StoreCommitPulls writes them. It answers how many rows it wrote and
// whether any pull request it saw has sha as its head (atHead). A repository the App cannot read
// writes nothing and comes back as the App's own error, which each caller logs at Info and carries
// on from (issues' Server.readThroughPullRequests): the answer about that result stands as its
// stored rows leave it.
//
// Record-time repair calls this. A results read calls ReadCommitPullsForWrite and StoreCommitPulls
// in turn for a writer (checkkit's ComparisonReader.readThroughHead), or ReadCommitPulls alone for
// a read-only caller, passing the answer to the rest of its own request (HeadAnswers.Add).
//
// atHead reports whether a retained pull request heads the commit. If no retained
// row heads the commit, the results reader may hold the read until a head is stored
// where it hears the events that write that head, bounded by CommitPullHeldMost, or by
// CommitPullMergedHeldMost where every row is merged and has an issue.
// Otherwise it settles for CommitPullSettledFor only if it stored a row; an empty
// answer holds only for the claim's span.
// The rows written say nothing of it on their own: the row of a pull request whose head has
// moved on is written at the head it has now, not at the commit that was asked about.
//
// An attribution that fails part-way leaves the rows attributed before it written, as it always
// has, and answers its error. A write that fails stops the store and answers its error; by then
// every pull request GitHub named has been attributed, since the read comes first, so that
// failure can cost the commit-message reads of the pull requests after the failed row, which
// change nothing stored.
//
// broker is the caller's own event broker, which a row this read re-attributes records its move
// through (UpsertPullRequestHead); a caller that holds none hands over nil and the move is
// written with no event.
func (a *Attributor) ReadThroughCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker,
	repoFull, sha string, now time.Time,
) (written int, atHead bool, err error) {
	pulls, readErr := a.ReadCommitPullsForWrite(ctx, pool, client, nil, repoFull, sha, now)
	written, err = StoreCommitPulls(ctx, pool, broker, pulls, StoredCommitPulls{})
	if err == nil {
		err = readErr
	}
	return written, pulls.AtHead, err
}

// CommitPulls is what one read of GitHub found for one commit (Attributor.ReadCommitPulls or
// Attributor.ReadCommitPullsForWrite): the head row each pull request GitHub named would be
// written as, in the order GitHub named them, whether any pull request it keeps has the commit as
// its head (AtHead; see readThroughRowKey), and whether GitHub named any pull request whose base
// repository is missing or differs from the repository read (OtherBase), even if it keeps no row
// for that pull request. A writer reads them with ReadCommitPullsForWrite to store them
// (StoreCommitPulls). A read-only caller's read (ReadCommitPulls) passes them to the rest of its
// own request (HeadAnswers.Add), whose reads of the results path lay them on the stored rows
// (Branches.ObserveCommitOnBranch among them). The two reads answer alike, except where the issue's
// project has not recorded the repository's GitHub id yet: the writer's read records it from the
// answer before it attributes, so it can credit the rows, and the read-only read records nothing,
// so it does not.
//
// A head can be credited to an issue that the caller of the read may not see. So another package
// gets no head, and asks what it has to know.
type CommitPulls struct {
	heads     []PullRequestHead
	AtHead    bool
	OtherBase bool
	stamped   bool
}

// Any reports whether the read keeps a pull request.
func (p CommitPulls) Any() bool { return len(p.heads) > 0 }

// AllMergedForIssues reports whether the read keeps pull requests, each merged and credited to an issue.
func (p CommitPulls) AllMergedForIssues() bool {
	return p.Any() && !slices.ContainsFunc(p.heads, func(head PullRequestHead) bool {
		return head.State != "merged" || head.IssueKey == nil
	})
}

// UnattributedAt reports whether the attribution of an open or merged pull request with the head sha is not complete.
func (p CommitPulls) UnattributedAt(sha string) bool {
	return slices.ContainsFunc(p.heads, func(head PullRequestHead) bool {
		return head.openOrMerged() && head.HeadSHA == sha && !head.AttributionComplete
	})
}

// UnattributedPast is UnattributedAt for the pull requests whose head is another commit than sha, without those that are
// credited to issue.
func (p CommitPulls) UnattributedPast(sha, issue string) bool {
	return slices.ContainsFunc(p.heads, func(head PullRequestHead) bool {
		return head.openOrMerged() && head.HeadSHA != sha && !head.AttributionComplete && (head.IssueKey == nil || *head.IssueKey != issue)
	})
}

func (h PullRequestHead) openOrMerged() bool { return h.State == "open" || h.State == "merged" }

// ReadCommitPulls is the read-only form of ReadCommitPullsForWrite, and writes nothing: it asks
// GitHub for the pull requests of one commit (`GET /repos/{o}/{r}/commits/{sha}/pulls`) and
// answers the head row each one would be written as. An attribution that fails answers the rows
// attributed before it with its error, so a writer's read (ReadCommitPullsForWrite) still stores
// those.
//
// Each row is attributed through all five sources, the commit messages included (attributeHead),
// exactly as the envelope writer attributes one. Attributing from fewer and calling it complete
// would delete an attribution this read-through cannot make: the write carries the pull
// request's own updated_at, so it lands on a row a `pull_request` event or the reconcile
// attributed by its commit messages and would overwrite that issue with none.
// A row whose commit messages could not be read is answered incomplete and with no read time
// instead: it keeps the attribution the row holds and leaves the row unread
// (UpsertPullRequestHead), so the reconcile reads it again, a merged row included, rather than
// this read-through standing as the last word. A complete row is stamped read at now.
//
// repoFull comes from outside — the repository the check's issue resolves to — and every row is
// keyed under it as it is given, but a parent's pull request of a repository the App is installed
// on nowhere. GitHub lists, for a fork's commit, the parent's pull request whose head is that
// commit: its head lives in repoFull and its base is the repository GitHub names as repoFull's
// parent (parentRepositoryOf), which one read of repoFull answers (GET /repos/{o}/{r}, its
// `parent`), made only where an answer has that shape. No event of that repository reaches
// Dispatch, so the row is keyed under it, as GitHub spells it, with ReadVia naming repoFull, the
// fork whose installation reads it and the repository its attribution is held to, as a fork's own
// pull request's is, by its branch and commits alone (heldFacts); its commit messages are read
// from its own repository (attributePayload). Where the App is installed on the parent, the
// parent's own `pull_request` events keep its row, under the parent and attributed against it,
// and the read-through keys the answer under repoFull as before, but pages the pull request's
// commits from the parent with the parent's installation token (readThroughRowKey): the fork's pull
// request of the same number is another one. Each such answer costs one installation lookup
// (installedForEvents), which nothing caches. A rate limit on that lookup, on the parent's token, or
// on the read of repoFull's parent, answers the rows attributed before it with the limit, as a
// failed attribution does. Other lookup errors leave that pull request unstored and make the
// discovery incomplete, while the read goes on. A pull request of that shape whose base is any
// other repository is another fork's: it is stored nowhere
// (readThroughRowKey). Its reads wait between their tries on the Attributor's page clock
// (readGitHubPage), the real clock NewAttributor gives it.
//
// messages is the results read's memo of the commit-message reads its attributions make, which a
// read's commit-pulls reads share, side by side and in turn, so one read pages one pull request's
// commits once (CommitMessageReads); the record-time read-through passes nil.
//
// Each request the read sends with an installation token takes one permit of that installation's
// commit-pulls budget: each page, each retry, the read of a fork's parent and the reads of a
// parent's pull request on the parent's token. Where the client holds repoFull's installation in
// memory (githubapp.Client.KnownInstallation), the read asks that installation's budget before it
// sends anything, its token mint included (startCommitPulls), which takes the permit of its first
// request. A budget that is spent or cannot be read refuses the read: it sends nothing, and answers
// no pull request and an error that wraps ErrCommitPullPaced. Each request of a read the budget did
// not refuse takes its permit before it goes, a send the transport makes again included, whatever
// the budget holds (countCommitPullRead), so a read that started answers all it read;
// CommitPullReadsPerHour bounds what the budget can hold then. Where the client holds none, the
// read is not asked and sends what exact main sends: before a request of the client resolves
// repoFull's installation, again once the client's entry for it ends, 10 minutes after the request
// that fetched it, and again once the client forgets it, at a failed mint of repoFull's
// installation token or a mint of a token scoped to repoFull that GitHub refuses; and at every read
// by a repository reader. Each send begins under a minute after the take that counts it read the
// database's clock (CommitPullReadsPerHour), and one whose permit cannot be counted goes uncounted.
// A request a held rate limit stops, or one answered from a cache, takes no permit. A read gives
// its first permit back at its end where its first request went nowhere before it was charged,
// also where its caller left, and before that request is counted where it went on another
// installation, so the read holds two only where that give-back fails; a first request asked past
// commitPullPrepaidSpan moves the read's permit to the minute of its own count. The App's own
// requests (an installation lookup, a token mint) are on the App's budget and take none.
func (a *Attributor) ReadCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, repoFull, sha string, now time.Time,
) (CommitPulls, error) {
	return a.pacedCommitPulls(ctx, pool, client, messages, repoFull, sha, now, false)
}

// ReadCommitPullsForWrite is ReadCommitPulls for a caller that stores the rows: before it
// attributes them, it records GitHub's id of repoFull from the answer (recordAnsweredRepositoryID),
// so a project that has not recorded it yet credits the rows at this first read. It asks the
// commit-pulls budget as ReadCommitPulls does.
func (a *Attributor) ReadCommitPullsForWrite(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, repoFull, sha string, now time.Time,
) (CommitPulls, error) {
	return a.pacedCommitPulls(ctx, pool, client, messages, repoFull, sha, now, true)
}

// pacedCommitPulls is ReadCommitPulls and ReadCommitPullsForWrite: it asks the budget of the
// installation the client holds for repoFull before readCommitPulls sends anything, and counts
// each request of a read the budget let start (ReadCommitPulls).
func (a *Attributor) pacedCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, repoFull, sha string, now time.Time,
	recordRepositoryID bool,
) (CommitPulls, error) {
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return CommitPulls{}, err
	}
	installation, _ := client.KnownInstallation(owner, repo)
	pacing, err := startCommitPulls(ctx, pool, installation)
	if err != nil {
		return CommitPulls{}, fmt.Errorf("%w for %s at %s", err, repoFull, sha)
	}
	defer pacing.settle(ctx)
	return a.readCommitPulls(githubapp.WithRESTInstallationPermit(ctx, pacing.permit), pool, client, messages, repoFull, sha, now, recordRepositoryID)
}

func (a *Attributor) readCommitPulls(
	ctx context.Context, pool *store.Pool, client *githubapp.Client, messages *CommitMessageReads, repoFull, sha string, now time.Time,
	recordRepositoryID bool,
) (CommitPulls, error) {
	owner, repo, token, err := repositoryRead(ctx, client, repoFull)
	if err != nil {
		return CommitPulls{}, err
	}
	marks, err := unreadMarksMade(ctx, pool)
	if err != nil {
		return CommitPulls{}, err
	}
	payloads, err := fetchCommitPullPayloads(ctx, a.waits, client, owner, repo, sha)
	if err != nil {
		return CommitPulls{}, err
	}
	if recordRepositoryID {
		recordAnsweredRepositoryID(ctx, pool, payloads, repoFull)
	}
	var pulls CommitPulls
	var parentLookupErr error
	var parentOfRepo string
	parentRead := false
	forkParent := func(ctx context.Context) (string, error) {
		if !parentRead {
			parent, err := fetchRepositoryParent(ctx, a.waits, client, token, owner, repo)
			if err != nil {
				return "", err
			}
			parentOfRepo, parentRead = parent, true
		}
		return parentOfRepo, nil
	}
	for _, payload := range payloads {
		if base := payload.Base.Repo.FullName; base == "" || !strings.EqualFold(base, repoFull) {
			pulls.OtherBase = true
		}
		key, readVia, ownRepo, ownToken, skip, err := readThroughRowKey(ctx, client, payload, repoFull, forkParent)
		if err != nil {
			if !skip {
				return pulls, err
			}
			if parentLookupErr == nil {
				parentLookupErr = err
			}
		}
		if skip {
			continue
		}
		if payload.Head.SHA == sha {
			pulls.AtHead = true
		}
		commitsRepo, commitsToken := key, token
		if ownRepo != "" {
			commitsRepo, commitsToken = ownRepo, ownToken
		}
		attributed, err := a.attributePayload(ctx, a.waits, pool, client, messages, commitsToken, repoFull, key, commitsRepo, payload)
		if err != nil {
			return pulls, err
		}
		head := headRow(key, readVia, payload, attributed, nil)
		head.commitRead = true
		head.HeldRepositoryID = heldIdentity(repoFull, key, payload).storedHeldID()
		head.unreadMarks = marks
		if attributed.complete {
			facts := heldFacts(repoFull, key, payload)
			facts.CommitMessages = attributed.messages
			head.CheckedAt = &now
			head.readInputs = readInputsOf(attributed, &now, true)
			head.attributionCheck = &headAttributionCheck{attributor: a, facts: facts, headRepo: heldHeadRepository(payload, repoFull, key)}
		}
		pulls.heads = append(pulls.heads, head)
	}
	return pulls, parentLookupErr
}

func recordAnsweredRepositoryID(ctx context.Context, pool *store.Pool, payloads []pullRequestPayload, repoFull string) {
	for _, payload := range payloads {
		id := int64(0)
		switch {
		case strings.EqualFold(payload.Base.Repo.FullName, repoFull):
			id = payload.Base.Repo.ID
		case payload.Head.Repo != nil && strings.EqualFold(payload.Head.Repo.FullName, repoFull):
			id = payload.Head.Repo.ID
		}
		if id <= 0 {
			continue
		}
		if err := recordProjectRepositoryIDs(store.AsideFromRequest(ctx), pool, repoFull, id); err != nil {
			slog.Warn("dispatch: save a repository's GitHub id", append([]any{"repo", repoFull}, apirefusal.LogFields(err)...)...)
		}
		return
	}
}

// StoredCommitPulls holds the last answer that one results read stored for each pull request
// (StoreCommitPulls). GitHub names a pull request at every commit it carries, so the answers for
// the result commits of an issue repeat the same pull requests.
type StoredCommitPulls map[pullRequestKey]PullRequestHead

// StoreCommitPulls is the store half of ReadThroughCommitPulls: it writes each head row pulls
// holds, in order, under the key its read gave it (ReadCommitPulls: the repository the read was
// asked under, or a parent's pull request's own), on the row stored under another spelling of it
// where one is. Each write records its attribution move through broker and a merge's
// branch answer with it (UpsertPullRequestHead). It writes no row whose answer differs from the
// one in stored only in the time of its read and the marks it began after: the row holds that
// answer, or what another writer has learned since. It answers how many of the answer's rows are
// stored, and stops at the first write that fails.
func StoreCommitPulls(ctx context.Context, pool *store.Pool, broker *events.Broker, pulls CommitPulls, stored StoredCommitPulls) (int, error) {
	ctx = store.WithBackgroundPass(store.AsideFromRequest(ctx))
	held := 0
	for _, head := range pulls.heads {
		pull, answer := pullRequestKey{repo: strings.ToLower(head.Repo), number: head.Number}, head
		answer.CheckedAt, answer.unreadMarks, answer.attributionCheck = nil, 0, nil
		if !reflect.DeepEqual(stored[pull], answer) {
			if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
				return held, err
			}
			stored[pull] = answer
		}
		held++
	}
	return held, nil
}
