//go:build testhooks

package main

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func readReviews(context.Context, *store.Pool) error { return nil }

func newAttributor() *delivery.Attributor { return delivery.NewAttributor() }

func configure(e *mergewindow.Evaluator, client *githubapp.Client) {
	e.Rules = delivery.NewBranchRulesReader(client, nil)
}

func produced(s *mergewindow.Snapshot) {
	s.Producer = mergewindow.AdmissionProducer{App: 1, Check: checknames.MergeWindowCheck}
}
