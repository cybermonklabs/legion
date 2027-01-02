//go:build testhooks

package main

import (
	"context"
	"fmt"
	"os"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// readReviews records what this build's own read of GitHub records of each review: that its
// reviewer can write to the repository. The harness of a newer build makes no such read.
func readReviews(ctx context.Context, pool *store.Pool) error {
	if os.Getenv("PROOF_BLIND") != "" {
		return nil
	}
	_, err := pool.Exec(ctx, `update pull_request_reviews set write_access = true where not write_access`)
	return err
}

func newAttributor() *delivery.Attributor {
	return delivery.NewAttributor().WithApprovalCheck(mergewindow.ApprovalCheck{})
}

func configure(*mergewindow.Evaluator, *githubapp.Client) {}

// produced ends the process where this build cannot read a review: it would judge nothing, and a
// scene would pass with no write of it.
func produced(s *mergewindow.Snapshot) {
	for _, p := range s.PullRequests {
		if slices.Contains(p.Unread, mergewindow.UnreadReviews) {
			fmt.Println("FATAL this build reads no review of a pull request:", p.UnreadCauses)
			os.Exit(1)
		}
	}
}
