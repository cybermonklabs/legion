package delivery

// head_approvals.go is a session's approval of a pull request's head (head_approvals): its record,
// the sessions a pull request names as its authors, which a route refuses such an approval to, and
// the read of the two kinds of approval of one pull request, a session's and a GitHub review.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/distinct"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// HeadApproval is one row of head_approvals: Session's approval of Repo#Number at HeadSHA, recorded
// by Actor. EventSeq is 0, since no event names a head approval.
type HeadApproval struct {
	ID        string
	Repo      string
	Number    int
	HeadSHA   string
	Session   string
	Actor     json.RawMessage
	CreatedAt time.Time
	EventSeq  int64
}

// ReviewApproval is one of a pull request's GitHub reviews as the merge window holds it
// (pull_request_reviews): CommitSHA is the commit an authenticated review event carried only where
// HeadFromEvent is true, and ReviewerType is "" where no writer learned the account's type.
type ReviewApproval struct {
	ReviewID      int64
	Reviewer      string
	ReviewerType  string
	State         string
	CommitSHA     string
	HeadFromEvent bool
	WriteAccess   bool
	SubmittedAt   time.Time
}

// headApprovalColumns are the columns of head_approvals a HeadApproval is scanned from, in its
// field order.
const headApprovalColumns = `id::text, repo, number, head_sha, session, actor, created_at, event_seq`

func scanHeadApproval(row pgx.Row) (HeadApproval, error) {
	var a HeadApproval
	err := row.Scan(&a.ID, &a.Repo, &a.Number, &a.HeadSHA, &a.Session, &a.Actor, &a.CreatedAt, &a.EventSeq)
	return a, err
}

// RecordHeadApproval stores approval (its repository in lower case) in tx, unless its session
// already approved that head of that pull request, and answers the stored row and whether this
// call stored it. The caller commits tx, which a keyed write's commit marks with its
// Idempotency-Key. A new row notifies the merge window's channel at its commit (the table's
// merge_window_notify triggers); an approval recorded again inserts nothing and notifies nobody.
func RecordHeadApproval(ctx context.Context, tx pgx.Tx, approval HeadApproval) (HeadApproval, bool, error) {
	repo := strings.ToLower(approval.Repo)
	stored, err := scanHeadApproval(tx.QueryRow(ctx, `
		insert into head_approvals (repo, number, head_sha, session, actor) values ($1, $2, $3, $4, $5)
		on conflict (repo, number, head_sha, session) do nothing
		returning `+headApprovalColumns, repo, approval.Number, approval.HeadSHA, approval.Session, approval.Actor))
	if err == nil {
		return stored, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return HeadApproval{}, false, fmt.Errorf("record the approval of %s#%d at %s: %w", repo, approval.Number, approval.HeadSHA, err)
	}
	// The row the insert met: under READ COMMITTED this statement's own snapshot is taken after
	// that row committed.
	stored, err = scanHeadApproval(tx.QueryRow(ctx, `
		select `+headApprovalColumns+` from head_approvals where repo = $1 and number = $2 and head_sha = $3 and session = $4`,
		repo, approval.Number, approval.HeadSHA, approval.Session))
	if err != nil {
		return HeadApproval{}, false, fmt.Errorf("read the approval of %s#%d at %s: %w", repo, approval.Number, approval.HeadSHA, err)
	}
	return stored, false, nil
}

// ReadHeadApprovals is every approval Dispatch holds of repo#number, of both kinds: each session's
// approval of a head, oldest first, and each GitHub review the merge window holds, by submission
// time and review id. repo is compared without case.
func ReadHeadApprovals(ctx context.Context, q store.Queryer, repo string, number int) ([]HeadApproval, []ReviewApproval, error) {
	rows, err := q.Query(ctx, `select `+headApprovalColumns+` from head_approvals where repo = lower($1) and number = $2 order by created_at, id`,
		repo, number)
	if err != nil {
		return nil, nil, fmt.Errorf("read the head approvals of %s#%d: %w", repo, number, err)
	}
	sessions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (HeadApproval, error) { return scanHeadApproval(row) })
	if err != nil {
		return nil, nil, fmt.Errorf("read the head approvals of %s#%d: %w", repo, number, err)
	}
	rows, err = q.Query(ctx, `
		select review_id, reviewer, coalesce(reviewer_type, ''), state, commit_sha, head_from_event, write_access, submitted_at
		from pull_request_reviews where lower(repo) = lower($1) and number = $2 order by submitted_at, review_id`, repo, number)
	if err != nil {
		return nil, nil, fmt.Errorf("read the reviews of %s#%d: %w", repo, number, err)
	}
	reviews, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReviewApproval, error) {
		var r ReviewApproval
		err := row.Scan(&r.ReviewID, &r.Reviewer, &r.ReviewerType, &r.State, &r.CommitSHA, &r.HeadFromEvent, &r.WriteAccess, &r.SubmittedAt)
		return r, err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read the reviews of %s#%d: %w", repo, number, err)
	}
	return sessions, reviews, nil
}

// HeadAuthors is a pull request as GitHub answers it now, for an approval of its head: Head, its
// head commit; Sessions, every session its commits' Omp-Session trailers name (sessionTrailers),
// then each one its body names, by an Omp-Session line or a Legion footer (bodySessions), each once;
// Listed and Commits, how many commits GitHub listed and how many it says the pull request holds;
// and LastListed, the SHA of the last commit it listed. GitHub lists at most 250 commits of a pull
// request, so where it listed fewer than it holds a trailer of an unlisted commit may name another
// author. And the head and the list come from two reads, so a push between them gives a list that
// ends at another commit than Head, whose trailers are no word of Head's authors.
type HeadAuthors struct {
	Head       string
	Sessions   []string
	Listed     int
	Commits    int
	LastListed string
}

// Complete is whether GitHub listed every commit of the pull request, so Sessions holds every
// session its trailers name.
func (h HeadAuthors) Complete() bool { return h.Listed >= h.Commits }

// OfHead is whether the commit list GitHub answered ends at Head, so its trailers are Head's.
func (h HeadAuthors) OfHead() bool { return h.LastListed == h.Head }

// headAuthorsPayload is what ReadHeadAuthors reads of GET /repos/{owner}/{repo}/pulls/{number}.
type headAuthorsPayload struct {
	Body    string `json:"body"`
	Commits int    `json:"commits"`
	Head    struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

// ReadHeadAuthors reads repoFull#number through the App: its head, its body and its commit count
// (GET /repos/{owner}/{repo}/pulls/{number}), then its commits with their SHAs, every page, within
// the intake's bounds of a commit read (maxCommitPages, commitPageLimit). Its reads wait between
// their tries on the Attributor's page clock. A pull request or repository GitHub answers 404 or
// 410 for is ErrPullRequestNotFound; githubapp.ErrNoAppKey and a refused or failed read come back
// as they are.
func (a *Attributor) ReadHeadAuthors(ctx context.Context, client *githubapp.Client, repoFull string, number int) (HeadAuthors, error) {
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return HeadAuthors{}, err
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return HeadAuthors{}, fmt.Errorf("mint installation token for %s PR #%d: %w", repoFull, number, err)
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), number)
	body, status, header, err := readGitHubPage(ctx, a.waits, client, token, path)
	if err != nil {
		return HeadAuthors{}, fmt.Errorf("fetch %s PR #%d: %w", repoFull, number, err)
	}
	if status == http.StatusNotFound || status == http.StatusGone {
		return HeadAuthors{}, fmt.Errorf("fetch %s PR #%d: %w (status %d)", repoFull, number, ErrPullRequestNotFound, status)
	}
	if err := githubapp.CheckRepositoryResponse(status, header, body, repoFull, path); err != nil {
		return HeadAuthors{}, fmt.Errorf("fetch %s PR #%d: %w", repoFull, number, err)
	}
	var payload headAuthorsPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return HeadAuthors{}, fmt.Errorf("decode %s PR #%d: %w", repoFull, number, githubapp.ShownErr(err))
	}
	if payload.Head.SHA == "" {
		return HeadAuthors{}, fmt.Errorf("fetch %s PR #%d: GitHub answered no head commit", repoFull, number)
	}
	commits, _, err := client.PullRequestCommits(ctx, owner, repo, number, maxCommitPages, commitPageLimit,
		func() (string, error) { return client.RepositoryToken(ctx, owner, repo) }, pageRetry(a.waits))
	if err != nil {
		return HeadAuthors{}, fmt.Errorf("fetch the commits of %s PR #%d: %w", repoFull, number, err)
	}
	// Each commit's Omp-Session trailers, by the intake's rule (sessionTrailers), then the body's.
	sessions := distinct.New()
	for _, commit := range commits {
		for _, match := range ompSessionTrailer.FindAllStringSubmatch(commit.Message, -1) {
			sessions.Add(match[1])
		}
	}
	for _, session := range bodySessions(payload.Body) {
		sessions.Add(session)
	}
	authors := HeadAuthors{Head: payload.Head.SHA, Sessions: sessions.List(), Listed: len(commits), Commits: payload.Commits}
	if len(commits) > 0 {
		authors.LastListed = commits[len(commits)-1].SHA
	}
	return authors, nil
}

// legionFooterOpen opens a Legion footer: a JSON object naming, among other things, the session
// that wrote the text it closes, up to the next `-->`.
const legionFooterOpen = "<!-- legion:"

// bodySessions is every session a pull request's body names, in the order it names them: each
// `Omp-Session:` line (the trailer's shape, ompSessionTrailer), and the session of each Legion
// footer whose JSON reads. A footer that does not read names nobody.
func bodySessions(body string) []string {
	var sessions []string
	for _, match := range ompSessionTrailer.FindAllStringSubmatch(body, -1) {
		sessions = append(sessions, match[1])
	}
	for rest := body; ; {
		at := strings.Index(rest, legionFooterOpen)
		if at < 0 {
			return sessions
		}
		rest = rest[at+len(legionFooterOpen):]
		end := strings.Index(rest, "-->")
		if end < 0 {
			return sessions
		}
		var footer struct {
			Session string `json:"session"`
		}
		if json.Unmarshal([]byte(rest[:end]), &footer) == nil && strings.TrimSpace(footer.Session) != "" {
			sessions = append(sessions, strings.TrimSpace(footer.Session))
		}
		rest = rest[end:]
	}
}
