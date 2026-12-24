//go:build storeaudit

package siterecord

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

// forwardList hands input on until it closes, then ends s, so a page request still unanswered
// when the listing ends gets its fence.
func forwardList[T any](ctx context.Context, input <-chan T, s *scope) <-chan T {
	if input == nil {
		endScope(s, nil)
		return nil
	}
	output := make(chan T)
	go func() {
		defer close(output)
		defer endScope(s, nil)
		var done <-chan struct{}
		if ctx != nil {
			done = ctx.Done()
		}
		for {
			select {
			case value, open := <-input:
				if !open {
					return
				}
				select {
				case output <- value:
				case <-done:
					return
				}
			case <-done:
				return
			}
		}
	}()
	return output
}

// listHandle is a handle of j's connection and options whose trace carries s: a typed listing
// sends from a goroutine of nats.go that only its handle's trace reaches.
func (j recordedJetStream) listHandle(s *scope) (jetstream.JetStream, error) {
	conn := j.Conn()
	options := j.Options()
	opts := []jetstream.JetStreamOpt{jetstream.WithDefaultTimeout(options.DefaultTimeout), jetstream.WithClientTrace(typedTrace(connectionFor(conn), s, options.DefaultTimeout))}
	switch {
	case options.Domain != "":
		return jetstream.NewWithDomain(conn, options.Domain, opts...)
	case options.APIPrefix != "":
		return jetstream.NewWithAPIPrefix(conn, options.APIPrefix, opts...)
	}
	return jetstream.New(conn, opts...)
}

type streamInfoList struct {
	input jetstream.StreamInfoLister
	info  <-chan *jetstream.StreamInfo
	err   error
}

func (l streamInfoList) Info() <-chan *jetstream.StreamInfo { return l.info }

func (l streamInfoList) Err() error {
	if l.err != nil {
		return l.err
	}
	return l.input.Err()
}

type streamNameList struct {
	input jetstream.StreamNameLister
	names <-chan string
	err   error
}

func (l streamNameList) Name() <-chan string { return l.names }

func (l streamNameList) Err() error {
	if l.err != nil {
		return l.err
	}
	return l.input.Err()
}

type bucketNameList struct {
	input jetstream.KeyValueNamesLister
	names <-chan string
	err   error
}

func (l bucketNameList) Name() <-chan string { return l.names }

func (l bucketNameList) Error() error {
	if l.err != nil {
		return l.err
	}
	return l.input.Error()
}

type bucketStatusList struct {
	input    jetstream.KeyValueLister
	statuses <-chan jetstream.KeyValueStatus
	err      error
}

func (l bucketStatusList) Status() <-chan jetstream.KeyValueStatus { return l.statuses }

func (l bucketStatusList) Error() error {
	if l.err != nil {
		return l.err
	}
	return l.input.Error()
}

func closedList[T any]() <-chan T {
	ch := make(chan T)
	close(ch)
	return ch
}

func (j recordedJetStream) listStreams(ctx context.Context, s *scope, opts ...jetstream.StreamListOpt) jetstream.StreamInfoLister {
	handle, err := j.listHandle(s)
	if err != nil {
		endScope(s, err)
		return streamInfoList{info: closedList[*jetstream.StreamInfo](), err: err}
	}
	input := handle.ListStreams(ctx, opts...)
	return streamInfoList{input: input, info: forwardList(ctx, input.Info(), s)}
}

func (j recordedJetStream) streamNames(ctx context.Context, s *scope, opts ...jetstream.StreamListOpt) jetstream.StreamNameLister {
	handle, err := j.listHandle(s)
	if err != nil {
		endScope(s, err)
		return streamNameList{names: closedList[string](), err: err}
	}
	input := handle.StreamNames(ctx, opts...)
	return streamNameList{input: input, names: forwardList(ctx, input.Name(), s)}
}

func (j recordedJetStream) bucketNames(ctx context.Context, s *scope) jetstream.KeyValueNamesLister {
	handle, err := j.listHandle(s)
	if err != nil {
		endScope(s, err)
		return bucketNameList{names: closedList[string](), err: err}
	}
	input := handle.KeyValueStoreNames(ctx)
	return bucketNameList{input: input, names: forwardList(ctx, input.Name(), s)}
}

func (j recordedJetStream) bucketStatuses(ctx context.Context, s *scope) jetstream.KeyValueLister {
	handle, err := j.listHandle(s)
	if err != nil {
		endScope(s, err)
		return bucketStatusList{statuses: closedList[jetstream.KeyValueStatus](), err: err}
	}
	input := handle.KeyValueStores(ctx)
	return bucketStatusList{input: input, statuses: forwardList(ctx, input.Status(), s)}
}
