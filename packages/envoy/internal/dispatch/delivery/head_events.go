package delivery

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func envelopeHeadState(payload map[string]string) (state string, stated bool) {
	merged := payload["merged"] == "true"
	if given := payload["state"]; given != "" || merged {
		return PullRequestHeadState(given, merged), true
	}
	switch payload["action"] {
	case "closed":
		return "closed", true
	case "opened", "reopened":
		return "open", true
	}
	return "open", false
}

func (h PullRequestHead) deliveryEffect() string {
	if h.eventOnly {
		return effectPullRequestEvent
	}
	return effectPullRequestHead
}

func (w pullRequestWriter) recordPullRequestHead(ctx context.Context, payload map[string]string, number int) ([]string, error) {
	repoFull := payload["repo"]
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	headEvent := PullRequestHead{eventOnly: w.github == nil}
	if written, err := effectClaimed(ctx, w.pool, headEvent.deliveryEffect()); err != nil {
		return nil, fmt.Errorf("read whether the delivery wrote the head of %s#%d: %w", repoFull, number, err)
	} else if written {
		return nil, nil
	}
	facts := attributionFacts{
		Repo: repoFull, URL: payload["url"], Title: payload["title"], Body: payload["body"],
		HeadRef: payload["head_ref"],
		pull:    PullRequestKey{Repo: repoFull, Number: number},
		row:     PullRequestKey{Repo: repoFull, Number: number},
		ids:     envelopePullIdentity(payload),
	}
	headRepo := payload["head_repo"]
	deleted := headRepo == "" && payload["head_repo_deleted"] == "true"
	read := payload["body_truncated"] != "true"
	if inputs, carried := attributiontext.ParseBodyInputs(payload["body_inputs"]); !read && carried {
		facts.body, read = &inputs, true
	}
	state, stated := envelopeHeadState(payload)
	attributed := headAttributionResult{source: string(sourceNone)}
	head, base := payload["head_sha"], payload["base_ref"]
	at := commitHead{sha: head, base: base, merged: payload["merged"] == "true", baseEvent: true}
	switch {
	case deleted:
		if attributed, err = w.attributor.headAttribution(ctx, w.log, w.pool, facts, ""); err != nil {
			return nil, err
		}
		attributed.complete = true
	case !read:
		if headRepo != "" && !headInOwnRepository(repoFull, headRepo) {
			attributed, err = w.attributor.headAttribution(ctx, w.log, w.pool, facts, headRepo)
			if err != nil {
				return nil, err
			}
		}
	case state == "merged" && facts.ids.heldID() <= 0:
		// A merged envelope that names no GitHub repository id can hold no issue (attributionHeld
		// holds none by a name alone), so it reads no commit list: its write is complete, leaves
		// the row the issue it holds (keepUnidentified), and leaves the row's identity refresh
		// due (upsertHeadEnvelopeIdentityDue), whose read of GitHub brings the ids.
		if attributed, err = w.attributor.headAttribution(ctx, w.log, w.pool, facts, headRepo); err != nil {
			return nil, err
		}
	default:
		commits := headCommitRead{
			at: at,
			stored: func() (*commitKeys, error) {
				return storedCommitKeys(ctx, w.pool, repoFull, number, head, base, facts.ids.pullID)
			},
			bound: w.boundCommitRead,
		}
		if stated {
			commits.kept = func(kept keptRead) (bool, error) {
				stored, err := readKeptHeadAlone(ctx, w.pool, repoFull, number, head, base, kept)
				return stored != nil, err
			}
		}
		attributed, err = w.attributor.attributeHead(ctx, w.clock, w.log, w.pool, w.github,
			func(ctx context.Context) (string, error) { return w.github.RepositoryToken(ctx, owner, repo) }, nil,
			commits, facts, headRepo, facts.Repo, number)
		if limited, ok := githubapp.AsRateLimit(err); ok {
			w.log.Warn("dispatch delivery: a pull request head is written without its commit messages: rate limit",
				"repo", repoFull, "number", number, "error", limited)
			attributed, err = headAttributionResult{source: string(sourceNone)}, nil
		}
		if err != nil {
			return nil, err
		}
	}
	var checkedAt *time.Time
	if attributed.complete && stated && attributed.kept == nil && !attributed.commitReadUnanswered {
		now := time.Now()
		checkedAt = &now
	}
	var check *headAttributionCheck
	if attributed.complete && attributed.kept == nil {
		facts.CommitMessages, facts.commits = attributed.messages, attributed.commits
		check = &headAttributionCheck{attributor: w.attributor, facts: facts, headRepo: headRepo}
	}
	before, reopened := envelopeHeadMove(payload)
	var claim string
	claimRead := state == "open" && w.attributor.readsMergeBotClaims(repoFull) && (deleted || read && headRepo != "")
	if claimRead && !deleted {
		claim = dispatchClaimKeyOf(slices.Values(facts.bodyTrailerLines()))
	}
	ids := facts.ids
	eventAt := envelopeEventTime(payload["updated_at"], receivedAt(ctx))
	signedAt := envelopeTime(payload["updated_at"])
	startsLifetime := payload["action"] == "opened" || reopened
	signedMovement := state == "open" && eventAt != nil && signedAt != nil && eventAt.Equal(*signedAt) &&
		(startsLifetime || (payload["action"] == "synchronize" && before != head))
	return attributed.messages, UpsertPullRequestHead(ctx, w.pool, w.events, PullRequestHead{
		Repo: repoFull, Number: number, HeadSHA: payload["head_sha"], HeadRef: payload["head_ref"],
		VerifiedHeadRepository: headRepo,
		headRepositoryDeleted:  deleted,
		PullRequestAuthor:      payload["author"],
		PullRepositoryID:       ids.repositoryID, PullRequestID: ids.pullID,
		BaseRef: payload["base_ref"], State: state,
		BaseSHA:  payload["base_sha"],
		IssueKey: attributed.issueKey, AttributionSource: attributed.source, AttributionReason: attributed.reason,
		AttributionComplete: attributed.complete, Title: payload["title"], URL: payload["url"],
		EventAt: eventAt, CheckedAt: checkedAt,
		MergeCommitSHA: payload["merge_commit_sha"], MergedAt: envelopeTime(payload["merged_at"]),
		FromEvent: true, Before: before, Reopened: reopened, attributionCheck: check, keptForID: attributed.keptForID, creditableByID: attributed.creditableByID,
		signedMovement: signedMovement, startsLifetime: startsLifetime,
		eventOnly:      headEvent.eventOnly,
		windowClaimKey: claim, windowClaimRead: claimRead, windowClaimInRepo: headInOwnRepository(repoFull, headRepo),
		commitKeys: readCommitKeys(at, attributed.messages),
		readInputs: readInputsOf(attributed, checkedAt, at.baseRead), keep: attributed.kept,
	})
}

// envelopePullIdentity is GitHub's ids an envelope carries for its pull request, 0 for each it
// carries none of or none that parses.
func envelopePullIdentity(payload map[string]string) pullIdentity {
	repositoryID, repositoryErr := strconv.ParseInt(payload["pull_repository_id"], 10, 64)
	pullID, pullErr := strconv.ParseInt(payload["pull_request_id"], 10, 64)
	if repositoryErr != nil {
		repositoryID = 0
	}
	if pullErr != nil {
		pullID = 0
	}
	return pullIdentity{repositoryID: repositoryID, pullID: pullID}
}

const headWriteReserve = 20 * time.Second

func (w pullRequestWriter) boundCommitRead(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok || w.deadlines == nil {
		return ctx, func() {}
	}
	return w.deadlines.WithTimeout(ctx, deadline.Sub(w.deadlines.Now())-headWriteReserve)
}

func envelopeTime(value string) *time.Time {
	if value == "" {
		return nil
	}
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil
	}
	return &at
}

const envelopeClockLead = 5 * time.Minute

func envelopeEventTime(value string, received time.Time) *time.Time {
	at := envelopeTime(value)
	if at != nil && at.After(received.Add(envelopeClockLead)) {
		return &received
	}
	return at
}

type receivedAtKey struct{}

func withReceivedAt(ctx context.Context, at time.Time) context.Context {
	if at.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, receivedAtKey{}, at)
}

func receivedAt(ctx context.Context) time.Time {
	if at, ok := ctx.Value(receivedAtKey{}).(time.Time); ok {
		return at
	}
	return time.Now()
}
