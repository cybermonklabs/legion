package outbox

import (
	"context"
	"log/slog"
	"time"
)

func (o *Outbox) passKeptExpiriesWhileNATSAnswers(ctx context.Context, hold fence) (full, failed, silent bool) {
	changed := o.deps.Publisher.ConnectionChanged()
	if !o.deps.Publisher.Connected() {
		return false, false, false
	}
	pass, endPass := context.WithCancel(ctx)
	defer endPass()
	returned := make(chan bool, 1)
	watched := make(chan expiryPassEnd, 1)
	began := o.clock.Now()
	go func() { watched <- o.watchExpiryPass(ctx, changed, returned, endPass, began) }()
	full, failed = o.passKeptExpiries(pass, hold)
	returned <- failed
	end := expiryPassFinished
	select {
	case end = <-watched:
	case <-ctx.Done():
	}
	switch end {
	case expiryPassSilent:
		return full, failed, true
	case expiryPassConnectionChanged:
		slog.Info("dispatch outbox: the expiry pass ended at a change of its NATS connection; it runs again once the client is connected",
			"instance", o.instance)
	}
	return full, failed, false
}

type expiryPassEnd int

const (
	expiryPassFinished expiryPassEnd = iota
	expiryPassConnectionChanged
	expiryPassSilent
)

func (o *Outbox) watchExpiryPass(ctx context.Context, changed <-chan struct{}, returned <-chan bool, endPass context.CancelFunc, began time.Time) expiryPassEnd {
	done, failed := false, false
	returnedNow := func() bool {
		if !done {
			select {
			case failed = <-returned:
				done = true
			default:
			}
		}
		return done
	}
	atConnectionEvent := func() expiryPassEnd {
		if returnedNow() {
			return expiryPassFinished
		}
		endPass()
		return expiryPassConnectionChanged
	}
	due := o.clock.NewTimer(began.Add(probeTimeout).Sub(o.clock.Now()))
	defer due.Stop()
	for {
		select {
		case <-ctx.Done():
			return expiryPassFinished
		case failed = <-returned:
			done = true
		case <-changed:
			return atConnectionEvent()
		case <-due.C():
		}
		switch {
		case !done:
		case connectionReplaced(changed):
			return atConnectionEvent()
		case !failed && o.clock.Now().Sub(began) < probeTimeout:
			return expiryPassFinished
		}
		sent := o.clock.Now()
		answer := make(chan error, 1)
		go func() { answer <- o.deps.Publisher.WindowUntil(nil).Probe(probeTimeout) }()
		var err error
		select {
		case <-ctx.Done():
			return expiryPassFinished
		case <-changed:
			return atConnectionEvent()
		case err = <-answer:
		}
		switch {
		case err == nil && returnedNow():
			return expiryPassFinished
		case err == nil:
			due.Reset(sent.Add(probeTimeout).Sub(o.clock.Now()))
			continue
		case connectionReplaced(changed):
			return atConnectionEvent()
		case ctx.Err() != nil:
			return expiryPassFinished
		}
		slog.Error("dispatch outbox: the expiry pass's NATS connection does not answer, so the holder gives the publisher hold up",
			"instance", o.instance, "error", err)
		endPass()
		return expiryPassSilent
	}
}
