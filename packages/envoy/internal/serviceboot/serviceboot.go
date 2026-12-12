// Package serviceboot holds the shutdown mechanisms shared by Envoy's services: SignalContext,
// which turns SIGINT and SIGTERM into a cancellation, and FromStop, which turns a closed stop
// channel into one.
package serviceboot

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

// SignalContext handles SIGINT and SIGTERM from before boot until the first signal. It stops
// that registration and checks for a queued second signal before cancelling the returned
// context. Later signals have their normal terminating disposition, during boot and drain alike.
// Call it with a parent that no signal context controls. The caller owns this process's handling
// of these signals and must not install another handler that swallows the second signal.
// Parent cancellation or the returned cleanup releases the registration and helper goroutine.
func SignalContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer signal.Stop(signals)
		select {
		case <-ctx.Done():
			return
		case <-signals:
		}
		// Stop waits for pending deliveries. A signal already put on the channel would not
		// take its default disposition, so handle it before the first cancellation is visible.
		signal.Stop(signals)
		select {
		case <-signals:
			os.Exit(1)
		default:
		}
		cancel()
	}()
	return ctx, func() {
		signal.Stop(signals)
		cancel()
		<-done
	}
}

// FromStop returns a context cancelled when stop closes, when parent ends or when the returned
// cleanup runs, whichever comes first: the shutdown of a program whose stop arrives as a closed
// channel rather than a signal. A nil stop never closes, so only
// parent or the cleanup ends that context. The cleanup cancels the context and waits for the helper
// goroutine to return, as SignalContext's cleanup does, so no goroutine outlives it; it may run more
// than once.
func FromStop(parent context.Context, stop <-chan struct{}) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-ctx.Done():
		case <-stop:
			cancel()
		}
	}()
	return ctx, func() {
		cancel()
		<-done
	}
}
