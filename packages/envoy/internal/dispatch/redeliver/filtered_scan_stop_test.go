package redeliver_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/publishertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAContinuousSweepWaitsForItsFilteredScanStopBeforeItReturns(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		state, watch := publishertest.HoldRedeliveryScanStop(t)
		defer watch.Close()
		sweeper := &redeliver.Sweeper{
			GitHub: noSweepDeliveries{}, Logger: slog.Default(),
			Open: func(context.Context) (redeliver.State, error) { return state, nil },
		}
		done := make(chan error, 1)
		go func() {
			_, err := sweeper.Sweep(context.Background(), redeliver.Options{DryRun: true})
			done <- err
		}()
		testwait.Receive(t, "the filtered scan's Stop to begin", watch.Entered)
		synctest.Wait()
		select {
		case err := <-done:
			t.Errorf("continuous Sweep returned while its filtered scan's Stop was held: %v; publisher shutdown can race the consumer delete", err)
			done <- err
		default:
		}
		watch.Release()
		if err := testwait.Receive(t, "the sweep to finish after its filtered scan's Stop", done); err != nil {
			t.Fatal(err)
		}
		select {
		case <-watch.Stopped:
		default:
			t.Error("Sweep finished before its filtered scan's Stop returned")
		}
	})
}

type noSweepDeliveries struct{}

func (noSweepDeliveries) DeliveryPage(context.Context, string) (githubapp.DeliveryPage, error) {
	return githubapp.DeliveryPage{}, nil
}
func (noSweepDeliveries) Redeliver(context.Context, int64) error {
	return errors.New("an empty dry run must not request a redelivery")
}
