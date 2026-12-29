package conflicts

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/runlimit"
)

// ReviewSubject is the exact authorized repository and graph inputs to a review.
type ReviewSubject struct {
	Repo         string `json:"repo"`
	RepositoryID int64  `json:"repository_id"`
	Base         string `json:"base"`
	Head         string `json:"head"`
	Previous     string `json:"previous,omitempty"`
}

// ReviewRequest is sent by Dispatch with its existing repository-scoped contents access. Deadline,
// absent when zero, is the end of the run limit of the request that asks: the worker ends the
// comparison then where that is sooner than reviewComparisonBound. The client sets it.
type ReviewRequest struct {
	ReviewSubject
	FetchToken string    `json:"fetch_token"`
	Deadline   time.Time `json:"deadline,omitzero"`
}

const reviewComparisonBound = 2 * time.Minute

func (r ReviewRequest) secrets() []string { return []string{r.FetchToken} }

// ReviewAnswer proves a unique merge base and, independently, the previous revision's ancestry.
type ReviewAnswer struct {
	Subject          ReviewSubject `json:"subject"`
	MergeBase        string        `json:"merge_base,omitempty"`
	Ambiguous        bool          `json:"ambiguous,omitempty"`
	PreviousAncestor *bool         `json:"previous_is_ancestor,omitempty"`
}

// ErrReviewComparisonUnsupported indicates a worker image without review comparison support.
var ErrReviewComparisonUnsupported = errors.New("the conflict worker does not support review comparison")

func (c *Client) ReviewComparison(ctx context.Context, req ReviewRequest) (ReviewAnswer, error) {
	if limit, limited := runlimit.Of(ctx); limited {
		req.Deadline = limit.Until
	}
	var answer ReviewAnswer
	if err := c.post(ctx, "/v1/review-comparison", req, &answer); err != nil {
		return ReviewAnswer{}, err
	}
	if answer.Subject != req.ReviewSubject || answer.Ambiguous && answer.MergeBase != "" ||
		answer.MergeBase != "" && !reviewCommit(answer.MergeBase, req.Head) || req.Previous == "" && answer.PreviousAncestor != nil {
		return ReviewAnswer{}, errors.New("the conflict worker returned inconsistent review evidence")
	}
	return answer, nil
}

func reviewCommit(id, head string) bool {
	return len(id) == len(head) && commitid.Valid(id) && !commitid.Zero(id)
}

func (h *handler) reviewComparison(w http.ResponseWriter, r *http.Request) {
	var req ReviewRequest
	if !decode(w, r, &req) {
		return
	}
	if CheckRepo(req.Repo) != nil || req.RepositoryID <= 0 || !reviewCommit(req.Head, req.Head) ||
		!reviewCommit(req.Base, req.Head) || req.Previous != "" && !reviewCommit(req.Previous, req.Head) {
		http.Error(w, "the review requires an exact repository and full commit IDs of one format", http.StatusBadRequest)
		return
	}
	missing := ReviewAnswer{Subject: req.ReviewSubject}
	select {
	case h.reviewSlots <- struct{}{}:
	default:
		respond(w, missing)
		return
	}
	done := make(chan ReviewAnswer, 1)
	h.deadlineWork.Go(func() {
		defer func() { <-h.reviewSlots }()
		// Finish a cold fetch even if launch confirmation stops waiting for it.
		timing := cmp.Or[deadlineClock](h.clock, clock.Real())
		end := timing.Now().Add(reviewComparisonBound)
		if !req.Deadline.IsZero() && req.Deadline.Before(end) {
			end = req.Deadline
		}
		ctx, cancel := timing.WithDeadline(context.WithoutCancel(r.Context()), end)
		defer cancel()
		done <- h.compareReview(ctx, req)
	})
	select {
	case answer := <-done:
		respond(w, answer)
	case <-r.Context().Done():
	}
}

func (h *handler) compareReview(ctx context.Context, req ReviewRequest) ReviewAnswer {
	answer := ReviewAnswer{Subject: req.ReviewSubject}
	repo, err := h.repositoryByIdentity(req.Repo, req.RepositoryID)
	if err != nil {
		return answer
	}
	via := remote{token: req.FetchToken}
	if err := repo.prepare(ctx, via, []string{req.Base, req.Head}); err != nil {
		return answer
	}
	previousReady := req.Previous != "" && repo.prepare(ctx, via, []string{req.Previous}) == nil
	if err := h.acquire(ctx); err != nil {
		return answer
	}
	defer h.release()
	repo.objects.RLock()
	defer repo.objects.RUnlock()
	git := gitRunner{repo: repo, dir: repo.dir}
	mergeBases, err := git.local(ctx, "--no-replace-objects", "--no-lazy-fetch", "merge-base", "--all", "--", req.Base, req.Head)
	if err != nil {
		return answer
	}
	bases := strings.Fields(string(mergeBases))
	for _, id := range bases {
		if !reviewCommit(id, req.Head) {
			return answer
		}
	}
	switch len(bases) {
	case 0:
		return answer
	case 1:
		answer.MergeBase = bases[0]
	default:
		answer.Ambiguous = true
		return answer
	}
	if previousReady {
		_, err := git.local(ctx, "--no-replace-objects", "--no-lazy-fetch", "merge-base", "--is-ancestor", "--", req.Previous, req.Head)
		switch {
		case err == nil:
			answer.PreviousAncestor = new(true)
		case exitOne(err):
			answer.PreviousAncestor = new(false)
		}
	}
	return answer
}
