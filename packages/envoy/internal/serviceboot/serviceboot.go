// Package serviceboot holds the settings form, port and duration rules and shutdown mechanisms
// shared by Envoy's services. Each program owns its settings reader, startup and drain order.
package serviceboot

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

// Setting describes one row of a program's settings table. Default is operator-facing prose,
// not the raw fallback passed to a parser. The program derives Default and RuleText from the
// same typed defaults and bounds that its reader uses. File reports support for a _FILE form.
// Required states when the setting is required; the program enforces that condition.
type Setting struct {
	Name        string
	Type        string
	Default     string
	RuleText    string
	Required    string
	Description string
	File        bool
}

// ParsePort parses the decimal port value of the setting name, from 1 through 65535. A caller
// with a listen address first separates its host and port. It resolves any default before this
// call: ParsePort neither reads the environment or files nor substitutes a fallback.
func ParsePort(name, value string) (uint16, error) {
	port, err := strconv.ParseUint(value, 10, 16)
	if err != nil || port == 0 {
		return 0, fmt.Errorf("invalid %s %q: want a port from 1 to 65535", name, value)
	}
	return uint16(port), nil
}

// ParseDuration parses the value of the setting name in Go's duration syntax (time.ParseDuration,
// such as 30s or 1m30s) and refuses a value below minimum. A caller resolves any default before
// this call: ParseDuration neither reads the environment or files nor substitutes a fallback.
func ParseDuration(name, value string, minimum time.Duration) (time.Duration, error) {
	duration, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: want a Go duration such as 30s", name, value)
	}
	if duration < minimum {
		return 0, fmt.Errorf("invalid %s %q: want at least %s", name, value, minimum)
	}
	return duration, nil
}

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
// channel rather than a signal, for Run and the work it drains. A nil stop never closes, so only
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

// Run waits for parent cancellation, then calls drain under a fresh context with drainLimit.
// The fresh context keeps the parent's values, but not its cancellation or deadline. Run owns
// no signal handler or service-specific drain order. It returns the drain error, or
// context.DeadlineExceeded at the limit even if drain ignores cancellation. A program receiving
// that deadline error must exit without waiting again for the unfinished drain.
func Run(parent context.Context, drainLimit time.Duration, drain func(context.Context) error) error {
	<-parent.Done()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), drainLimit)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- drain(ctx) }()
	select {
	case err := <-result:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
