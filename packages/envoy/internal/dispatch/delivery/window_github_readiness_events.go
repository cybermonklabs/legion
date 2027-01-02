package delivery

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type windowReadinessReviewRef struct {
	Node   string `json:"node"`
	Commit string `json:"commit"`
}

type windowReadinessReviewProof struct {
	windowReadinessReviewRef
	state string
}

type windowReadinessApproval struct {
	windowReadinessReviewRef
	ID int64     `json:"id"`
	At time.Time `json:"at"`
}

func (a *windowReadinessApproval) proof() windowReadinessReviewProof {
	return windowReadinessReviewProof{a.windowReadinessReviewRef, "APPROVED"}
}

type windowReadinessChangeRequest struct {
	windowReadinessReviewRef
	ID          int64                    `json:"id"`
	Reviewer    string                   `json:"reviewer"`
	ReviewerID  string                   `json:"reviewer_id,omitempty"`
	At          time.Time                `json:"at"`
	Replacement *windowReadinessApproval `json:"replacement,omitempty"`
}

func (w windowReadinessChangeRequest) replacedBy(reviews []windowReview) bool {
	return slices.ContainsFunc(reviews, func(v windowReview) bool {
		if !v.opinion() || v.State != "APPROVED" || v.DatabaseID == w.ID || !w.before(v.SubmittedAt, v.DatabaseID) {
			return false
		}
		if w.ReviewerID != "" {
			return v.Author.ID == w.ReviewerID
		}
		return strings.EqualFold(v.Author.Login, w.Reviewer)
	})
}

func (w windowReadinessChangeRequest) before(at time.Time, id int64) bool {
	return w.At.Before(at) || w.At.Equal(at) && w.ID < id
}

type windowReadinessReviewFences struct {
	dismissals []windowReadinessReviewRef
	requests   []windowReadinessChangeRequest
}

// windowReadinessFence holds what review events said about a pull request until a
// GitHub read proves it. Retry marks facts that a read left uncovered after an invalidation, or with
// no conflict result, which the readiness repair reads again with no event to come: Retries counts
// such reads in a row, and RetryAt, on the repair's clock, is the earliest time the repair reads them
// again (windowReadinessRetry, windowConflictRetry).
type windowReadinessFence struct {
	Head       string                         `json:"head,omitempty"`
	Review     bool                           `json:"review,omitempty"`
	Dismissals []windowReadinessReviewRef     `json:"dismissals,omitempty"`
	Requests   []windowReadinessChangeRequest `json:"change_requests,omitempty"`
	Retry      bool                           `json:"retry,omitempty"`
	Retries    int                            `json:"retries,omitempty"`
	RetryAt    time.Time                      `json:"retry_at,omitzero"`
}

func (f *windowReadinessFence) atHead(head string) {
	if f.Head != head {
		f.Head, f.Review, f.Retries, f.RetryAt = head, false, 0, time.Time{}
	}
}

func (f *windowReadinessFence) apply(o *mergewindow.GitHubReadiness, p windowGitHubPull, verified map[windowReadinessReviewProof]bool) {
	f.atHead(o.Head)
	if f.Review {
		switch o.Review {
		case "CHANGES_REQUESTED", "REVIEW_REQUIRED":
			f.Review = false
		default:
			o.Review = ""
		}
	}
	f.Dismissals = slices.DeleteFunc(f.Dismissals, func(d windowReadinessReviewRef) bool {
		return verified[windowReadinessReviewProof{d, "DISMISSED"}]
	})
	if o.Review != "APPROVED" && o.Review != "NONE" {
		return
	}
	if len(f.Dismissals) != 0 || slices.ContainsFunc(f.Requests, func(w windowReadinessChangeRequest) bool {
		return p.ReviewsUnread || (!verified[windowReadinessReviewProof{w.windowReadinessReviewRef, "DISMISSED"}] &&
			(w.Replacement == nil || !verified[w.Replacement.proof()]) && !w.replacedBy(p.Reviews.Nodes))
	}) {
		o.Review = ""
	}
}

func (f *windowReadinessFence) recordReview(p map[string]string) {
	id, _ := strconv.ParseInt(p["review_id"], 10, 64)
	proof := windowReadinessReviewRef{Node: p["review_node_id"], Commit: p["commit_id"]}
	if p["action"] == "dismissed" {
		switch {
		case id <= 0 || proof.Node == "" || proof.Commit == "":
			f.Review = true
		case !slices.Contains(f.Dismissals, proof):
			f.Dismissals = append(f.Dismissals, proof)
		}
		return
	}
	changes := strings.EqualFold(p["state"], "changes_requested")
	at := envelopeTime(p["submitted_at"])
	if id <= 0 || p["author"] == "" || at == nil {
		f.Review = f.Review || changes
		return
	}
	w := windowReadinessChangeRequest{windowReadinessReviewRef: proof,
		ID: id, Reviewer: p["author"], ReviewerID: p["review_author_node_id"], At: *at}
	i := slices.IndexFunc(f.Requests, func(old windowReadinessChangeRequest) bool {
		if old.ReviewerID != "" && w.ReviewerID != "" {
			return old.ReviewerID == w.ReviewerID
		}
		return strings.EqualFold(old.Reviewer, w.Reviewer)
	})
	if !changes {
		if i >= 0 && proof.Node != "" && proof.Commit != "" {
			request := &f.Requests[i]
			old := request.Replacement
			if id != request.ID && request.before(*at, id) &&
				(old == nil || old.At.Before(*at) || old.At.Equal(*at) && old.ID < id) {
				request.Replacement = &windowReadinessApproval{windowReadinessReviewRef: proof, ID: id, At: *at}
			}
		}
		return
	}
	switch {
	case i < 0:
		f.Requests = append(f.Requests, w)
	case f.Requests[i].before(w.At, w.ID):
		if a := f.Requests[i].Replacement; a != nil && w.before(a.At, a.ID) {
			w.Replacement = a
		}
		f.Requests[i] = w
	}
}

func invalidateWindowReadiness(ctx context.Context, tx pgx.Tx, source windowSource) error {
	p := source.p
	kind := p["kind"]
	number, _ := strconv.Atoi(p["number"])
	var branch, sha string
	if source.owes != "" {
		kind, number = "unread", source.number
	}
	switch kind {
	case "review":
		if p["action"] != "dismissed" && !strings.EqualFold(p["state"], "approved") && !strings.EqualFold(p["state"], "changes_requested") {
			return nil
		}
		sha = p["head_sha"]
		if number > 0 && sha != "" {
			if _, err := tx.Exec(ctx, windowFactsInsert, source.repo, number, sha); err != nil {
				return err
			}
		}
		if p["action"] == "dismissed" {
			// GitHub keeps an approval at an earlier commit across pushes, so its dismissal
			// matters whichever head the event names.
			sha = ""
		}
	case "pr":
		switch p["action"] {
		case "opened", "reopened", "synchronize", "edited", "converted_to_draft", "ready_for_review", "closed", "review_requested", "review_request_removed":
		default:
			return nil
		}
	case "push":
		var ok bool
		branch, ok = strings.CutPrefix(p["ref"], "refs/heads/")
		if !ok || branch == "" {
			return nil
		}
		var recorded bool
		if err := tx.QueryRow(ctx, `select exists(select from merge_window_repositories
			where repo = $1 and default_branch = $2 and base_sha = $3)`, source.repo, branch, p["after"]).Scan(&recorded); err != nil {
			return err
		}
		if recorded {
			if err := advanceWindowTaskBase(ctx, tx, source.repo, branch, p["before"], p["after"], envelopeTime(p["pushed_at"])); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `select pg_notify($2, '') where exists (`+windowReadinessLandingMembers+`)`,
				source.repo, MergeWindowRefreshChannel)
			return err
		}
	case "unread":
	default:
		return nil
	}
	if number == 0 && kind != "push" {
		return nil
	}
	rows, err := tx.Query(ctx, `select f.number, f.head_sha, f.github_readiness, f.github_readiness_fence
		from pull_request_window_facts f
		where f.repo = $1 and ($2 = 0 or f.number = $2)
		and ($3 = '' or f.github_readiness->>'base_ref' = $3)
		and ($4 = '' or $4 in (f.head_sha, f.github_readiness->>'head'))
		order by f.number for update of f`, source.repo, number, branch, sha)
	if err != nil {
		return err
	}
	type held struct {
		number int
		head   string
		o      *mergewindow.GitHubReadiness
		f      *windowReadinessFence
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (held, error) {
		var h held
		err := row.Scan(&h.number, &h.head, &h.o, &h.f)
		return h, err
	})
	if err != nil {
		return err
	}
	if kind == "push" {
		after := p["after"]
		if commitid.Zero(after) {
			after = ""
		}
		if err := advanceWindowTaskBase(ctx, tx, source.repo, branch, p["before"], after, envelopeTime(p["pushed_at"])); err != nil {
			return err
		}
	}
	changed := false
	for _, h := range found {
		if kind == "review" && sha != "" && h.head != sha {
			continue
		}
		if kind != "review" && h.o != nil {
			h.head = h.o.Head
		}
		if h.f == nil {
			h.f = &windowReadinessFence{Head: h.head}
		}
		switch kind {
		case "review":
			h.f.atHead(h.head)
			h.f.recordReview(p)
			if h.o != nil {
				h.o.Review = ""
				h.o.NonCandidate = false
			}
		case "push":
			if h.o != nil {
				h.o.Conflict, h.o.MergeabilityPending = "UNKNOWN", false
				h.o.NonCandidate = false
			}
		default:
			if h.o != nil {
				h.o.Conflict, h.o.MergeabilityPending, h.o.Review = "UNKNOWN", false, ""
				h.o.NonCandidate = false
			}
		}
		if _, err := tx.Exec(ctx, `update pull_request_window_facts set github_readiness = $3, github_readiness_fence = $4,
			github_readiness_invalidated_at = clock_timestamp()
			where repo = $1 and number = $2`, source.repo, h.number, h.o, h.f); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	_, err = tx.Exec(ctx, `select pg_notify($1, ''), pg_notify($2, '')`, MergeWindowRefreshChannel, mergewindow.MergeWindowChannel)
	return err
}

func (r *WindowReconcile) readinessReviewFences(ctx context.Context, repo string, cost *windowPassCost) (map[int]windowReadinessReviewFences, error) {
	if held, ok := cost.readinessReviewFences[repo]; ok {
		return held, nil
	}
	rows, err := r.pool.Query(ctx, `select number, github_readiness_fence->'dismissals', github_readiness_fence->'change_requests'
		from pull_request_window_facts where repo = $1 and github_readiness_fence ?| array['dismissals', 'change_requests']`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	held := make(map[int]windowReadinessReviewFences)
	for rows.Next() {
		var number int
		var reviews windowReadinessReviewFences
		if err := rows.Scan(&number, &reviews.dismissals, &reviews.requests); err != nil {
			return nil, err
		}
		held[number] = reviews
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if cost.readinessReviewFences == nil {
		cost.readinessReviewFences = make(map[string]map[int]windowReadinessReviewFences)
	}
	cost.readinessReviewFences[repo] = held
	return held, nil
}

func (f windowReadinessReviewFences) reviewsToVerify(p windowGitHubPull) []windowReadinessReviewProof {
	var proofs []windowReadinessReviewProof
	for _, d := range f.dismissals {
		proofs = append(proofs, windowReadinessReviewProof{d, "DISMISSED"})
	}
	for _, w := range f.requests {
		if w.replacedBy(p.Reviews.Nodes) {
			continue
		}
		d := windowReadinessReviewProof{w.windowReadinessReviewRef, "DISMISSED"}
		if w.Node != "" && w.Commit != "" && !slices.Contains(proofs, d) {
			proofs = append(proofs, d)
		}
		if w.Replacement != nil {
			proofs = append(proofs, w.Replacement.proof())
		}
	}
	return proofs
}

func (r *WindowReconcile) readVerifiedReadinessReviews(ctx context.Context, repo windowRepo, p windowGitHubPull, decision string,
	proofs []windowReadinessReviewProof, cost *windowPassCost) map[windowReadinessReviewProof]bool {
	var witnessed map[windowReadinessReviewProof]bool
	for _, d := range proofs {
		var data struct {
			Node *struct {
				ID     string             `json:"id"`
				State  string             `json:"state"`
				Commit windowReadinessOID `json:"commit"`
				Pull   struct {
					Number int             `json:"number"`
					Head   string          `json:"headRefOid"`
					Review json.RawMessage `json:"reviewDecision"`
					Repo   struct {
						Name string `json:"nameWithOwner"`
					} `json:"repository"`
				} `json:"pullRequest"`
			} `json:"node"`
		}
		if _, err := r.query(ctx, repo, `query($id:ID!){node(id:$id){... on PullRequestReview{
		   id state commit{oid} pullRequest{number headRefOid reviewDecision repository{nameWithOwner}}
		}} rateLimit{cost}}`, windowReviewNodeVariables{ID: d.Node}, &data, cost); err != nil {
			cost.leftUnreadError(repo.full, p.Number, "could not verify the readiness review", windowReadFailure{err}, "github_readiness_review")
			continue
		}
		n := data.Node
		if n != nil && n.ID == d.Node && n.State == d.state &&
			n.Commit.OID == d.Commit && n.Pull.Number == p.Number && n.Pull.Head == p.Head &&
			strings.EqualFold(n.Pull.Repo.Name, repo.gitHubName()) && windowReviewDecision(n.Pull.Review) == decision {
			if witnessed == nil {
				witnessed = make(map[windowReadinessReviewProof]bool)
			}
			witnessed[d] = true
		}
	}
	return witnessed
}
