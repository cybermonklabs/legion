package router

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// tailRouter is the router's reader of one of envoy_presence and envoy_session_positions: it
// publishes each value to the owner of its session's partition (step; store.TailSession), keeps
// the newest value of each key, and once it has read the bucket to its tail, publishes that mark to
// every partition. It answers a partition's new owner, which asks for its tail, with the newest
// value of each of the partition's keys and the mark. One goroutine runs it, so what each owner is
// handed keeps the bucket's order.
type tailRouter struct {
	r      *Router
	bucket string
	step   Step
	// values are the values the tail reader read, in stream order, and asks the tail requests of
	// new owners.
	values chan store.TailValue
	asks   chan tailAsk
	stop   func()
	// latest is the newest value of each key with its session's partition; tailed is whether the
	// reader has read the bucket to its tail, and queued the asks that came before it had.
	latest map[string]keptValue
	tailed bool
	queued []tailAsk
}

// keptValue is the newest value of a key and the partition of its session.
type keptValue struct {
	value     store.TailValue
	partition uint32
}

// tailAsk is a new owner's request for its partition's tail; done is closed once it is published.
type tailAsk struct {
	partition uint32
	done      chan struct{}
}

// startTail starts the router's reader of bucket (store.Owner.ReadTail) and the goroutine that
// routes what it reads as step, under the router's running context.
func (r *Router) startTail(ctx context.Context, runs *sync.WaitGroup, bucket string, step Step) (*tailRouter, error) {
	t := &tailRouter{
		r: r, bucket: bucket, step: step,
		values: make(chan store.TailValue, 256), asks: make(chan tailAsk),
		latest: map[string]keptValue{},
	}
	stop, empty, err := r.owner.ReadTail(ctx, bucket, func(v store.TailValue) {
		select {
		case t.values <- v:
		case <-r.running.Done():
		}
	})
	if err != nil {
		return nil, err
	}
	t.stop = stop
	runs.Add(1)
	go func() {
		defer runs.Done()
		t.run(empty)
	}()
	return t, nil
}

// run routes each value read and answers each ask until the router's running context ends; a
// bucket that held nothing has its tail read at once.
func (t *tailRouter) run(empty bool) {
	if empty {
		t.reachTail()
	}
	for {
		select {
		case <-t.r.running.Done():
			return
		case v := <-t.values:
			t.take(v)
		case ask := <-t.asks:
			if !t.tailed {
				t.queued = append(t.queued, ask)
				continue
			}
			t.serve(ask)
		}
	}
}

// take publishes v to the owner of its session's partition and keeps it as its key's newest value;
// a value that reaches the tail has the tail's mark published to every partition after it.
func (t *tailRouter) take(v store.TailValue) {
	if partition, ok := t.partitionOf(v); ok {
		if v.Removes {
			delete(t.latest, v.Key)
		} else {
			t.latest[v.Key] = keptValue{value: v, partition: partition}
		}
		routed := v
		routed.ReachesTail = false
		t.publish(partition, routed)
	}
	if v.ReachesTail && !t.tailed {
		t.reachTail()
	}
}

// partitionOf is the partition of v's session (store.TailSession), and false for a value that
// names no session. A removal's is that of the value it removes where the router kept it, since a
// position's removal carries no mailbox subject to read its session from.
func (t *tailRouter) partitionOf(v store.TailValue) (uint32, bool) {
	if kept, ok := t.latest[v.Key]; ok && v.Removes {
		return kept.partition, true
	}
	sid, ok := store.TailSession(t.bucket, v)
	if !ok {
		return 0, false
	}
	return native.FanoutPartition(sid, t.r.cfg.Partitions), true
}

// reachTail publishes the tail's mark to every partition and answers each ask that waited for it.
func (t *tailRouter) reachTail() {
	t.tailed = true
	for p := range t.r.cfg.Partitions {
		t.publish(p, store.TailValue{ReachesTail: true})
	}
	for _, ask := range t.queued {
		t.serve(ask)
	}
	t.queued = nil
}

// serve publishes to ask's partition the newest value of each of its keys, each of the tail, in
// stream order, then the tail's mark.
func (t *tailRouter) serve(ask tailAsk) {
	var values []store.TailValue
	for _, kept := range t.latest {
		if kept.partition == ask.partition {
			v := kept.value
			v.InTail, v.ReachesTail = true, false
			values = append(values, v)
		}
	}
	slices.SortFunc(values, func(a, b store.TailValue) int { return cmp.Compare(a.Seq, b.Seq) })
	for _, v := range values {
		t.publish(ask.partition, v)
	}
	t.publish(ask.partition, store.TailValue{ReachesTail: true})
	close(ask.done)
}

// publish publishes v to partition's owner as a route of the reader's step, which asks no answer.
func (t *tailRouter) publish(partition uint32, v store.TailValue) {
	body, err := json.Marshal(Route{Step: t.step, Term: t.r.owner.Term(), Write: writeOf(v)})
	if err == nil {
		err = t.r.conn.Publish(RouteSubject(partition), body)
	}
	if err != nil {
		t.r.log.Warn("the router could not hand an owner a value of its tail", "step", t.step, "partition", partition, "key", v.Key, "error", err)
	}
}

// answerTail answers a new owner's tail request: each tail reader publishes the newest value of
// each of the partition's keys and the tail's mark to the partition, and the router then answers
// StatusSent. A reader that has not read its bucket to its tail yet answers once it has, and an
// ask the readers have not published within the route bound is answered with nothing, which the
// owner sends again.
func (r *Router) answerTail(msg *nats.Msg) {
	var req TailRequest
	if err := json.Unmarshal(msg.Data, &req); err != nil || req.Partition >= r.cfg.Partitions {
		r.respond(msg, Confirmation{Status: StatusRefused, Partition: req.Partition, Reason: "not a tail request of a partition"})
		return
	}
	wait, cancel := r.clock.WithTimeout(r.running, r.cfg.routeWait())
	defer cancel()
	for _, t := range r.tails {
		ask := tailAsk{partition: req.Partition, done: make(chan struct{})}
		select {
		case t.asks <- ask:
		case <-wait.Done():
			return
		}
		select {
		case <-ask.done:
		case <-wait.Done():
			return
		}
	}
	r.respond(msg, Confirmation{Status: StatusSent, Partition: req.Partition, Term: r.owner.Term()})
}

// respond answers msg with answer, reporting a failure.
func (r *Router) respond(msg *nats.Msg, answer Confirmation) {
	body, err := json.Marshal(answer)
	if err == nil {
		err = msg.Respond(body)
	}
	if err != nil {
		r.log.Warn("the router could not answer a request", "subject", msg.Subject, "error", err)
	}
}
