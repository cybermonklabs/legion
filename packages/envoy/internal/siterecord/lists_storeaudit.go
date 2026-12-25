//go:build storeaudit

package siterecord

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

// forwardList hands input on until it closes, then ends s with the listing's error, listed's, or
// errUnshown for a legacy listing, which passes a nil listed: a page request still unanswered when
// the listing ends gets its fence, or its drop where nats.go gave it an error before its publish.
// The channel it returns closes only once input has, so the error it returns from then on is the
// listing's own, or ctx's where ctx ended before a value reached the caller.
func forwardList[T any](ctx context.Context, input <-chan T, listed func() error, s *scope) (<-chan T, func() error) {
	var stopped error
	ended := func() error {
		if stopped != nil || listed == nil {
			return stopped
		}
		return listed()
	}
	if input == nil {
		endScope(s, errUnshown)
		return nil, ended
	}
	output := make(chan T)
	go func() {
		defer close(output)
		var done <-chan struct{}
		if ctx != nil {
			done = ctx.Done()
		}
		for value := range input {
			if stopped != nil {
				continue
			}
			select {
			case output <- value:
			case <-done:
				stopped = ctx.Err()
			}
		}
		err := errUnshown
		if listed != nil {
			err = listed()
		}
		endScope(s, err)
	}()
	return output, ended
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
	info  <-chan *jetstream.StreamInfo
	ended func() error
}

func (l streamInfoList) Info() <-chan *jetstream.StreamInfo { return l.info }

func (l streamInfoList) Err() error { return l.ended() }

type streamNameList struct {
	names <-chan string
	ended func() error
}

func (l streamNameList) Name() <-chan string { return l.names }

func (l streamNameList) Err() error { return l.ended() }

type bucketNameList struct {
	names <-chan string
	ended func() error
}

func (l bucketNameList) Name() <-chan string { return l.names }

func (l bucketNameList) Error() error { return l.ended() }

type bucketStatusList struct {
	statuses <-chan jetstream.KeyValueStatus
	ended    func() error
}

func (l bucketStatusList) Status() <-chan jetstream.KeyValueStatus { return l.statuses }

func (l bucketStatusList) Error() error { return l.ended() }

func closedList[T any]() <-chan T {
	ch := make(chan T)
	close(ch)
	return ch
}

func failed(err error) func() error { return func() error { return err } }

func (j recordedJetStream) listStreams(ctx context.Context, s *scope, opts ...jetstream.StreamListOpt) jetstream.StreamInfoLister {
	handle, err := j.listHandle(s)
	if err != nil {
		endScope(s, err)
		return streamInfoList{info: closedList[*jetstream.StreamInfo](), ended: failed(err)}
	}
	input := handle.ListStreams(ctx, opts...)
	info, ended := forwardList(ctx, input.Info(), input.Err, s)
	return streamInfoList{info: info, ended: ended}
}

func (j recordedJetStream) streamNames(ctx context.Context, s *scope, opts ...jetstream.StreamListOpt) jetstream.StreamNameLister {
	handle, err := j.listHandle(s)
	if err != nil {
		endScope(s, err)
		return streamNameList{names: closedList[string](), ended: failed(err)}
	}
	input := handle.StreamNames(ctx, opts...)
	names, ended := forwardList(ctx, input.Name(), input.Err, s)
	return streamNameList{names: names, ended: ended}
}

func (j recordedJetStream) bucketNames(ctx context.Context, s *scope) jetstream.KeyValueNamesLister {
	handle, err := j.listHandle(s)
	if err != nil {
		endScope(s, err)
		return bucketNameList{names: closedList[string](), ended: failed(err)}
	}
	input := handle.KeyValueStoreNames(ctx)
	names, ended := forwardList(ctx, input.Name(), input.Error, s)
	return bucketNameList{names: names, ended: ended}
}

func (j recordedJetStream) bucketStatuses(ctx context.Context, s *scope) jetstream.KeyValueLister {
	handle, err := j.listHandle(s)
	if err != nil {
		endScope(s, err)
		return bucketStatusList{statuses: closedList[jetstream.KeyValueStatus](), ended: failed(err)}
	}
	input := handle.KeyValueStores(ctx)
	statuses, ended := forwardList(ctx, input.Status(), input.Error, s)
	return bucketStatusList{statuses: statuses, ended: ended}
}
