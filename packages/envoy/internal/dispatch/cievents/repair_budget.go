package cievents

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/metrics"
)

const CIRepairMostReadsPerPass = 1000

const CIRepairReadPace = 100 * time.Millisecond

const CIRepairReadWorkers = 6

const gitHubRateWindow = time.Hour

const lossReceiptRowsPerRead = 4

var errAtKeptShare = errors.New("stub")

type unsettledRequests struct{}

type unsettledKey struct {
	installation int64
	resource     string
}

func (u *unsettledRequests) count(unsettledKey) int64 { return 0 }

type installationReads struct {
	installation int64
	deadline     time.Time
	rateWindow   func(int64, string) (githubrate.Window, bool)
	unsettled    *unsettledRequests
}

func (r *installationReads) permit(context.Context, githubapp.RequestAttempt, func() error) (func(bool, githubrate.WindowSample), error) {
	return func(bool, githubrate.WindowSample) {}, nil
}

func keptShare(limit int) float64 { return math.Ceil(float64(limit) * 30 / 100) }

func repairAllowance(githubrate.Window, int, time.Time, time.Duration) int { return CIRepairReadsPerPass }

func (s *RepairStep) RegisterMetrics(*metrics.Registry) {}
