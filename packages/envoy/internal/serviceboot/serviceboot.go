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

type Setting struct {
	Name        string
	Type        string
	Default     string
	RuleText    string
	Required    string
	Description string
	File        bool
}

func ParsePort(name, value string) (uint16, error) {
	port, err := strconv.ParseUint(value, 10, 16)
	if err != nil || port == 0 {
		return 0, fmt.Errorf("invalid %s %q: want a port from 1 to 65535", name, value)
	}
	return uint16(port), nil
}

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
