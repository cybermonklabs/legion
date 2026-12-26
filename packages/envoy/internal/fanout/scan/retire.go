package scan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// RetireSubject is the subject of partition's retire route, envoy.fanout.v1.route.retire.<partition>,
// in the route family fan-out's storage user holds.
func RetireSubject(partition uint32) string {
	return "envoy.fanout.v1.route.retire." + strconv.FormatUint(uint64(partition), 10)
}

const retireWait = 5 * time.Second

var errRetireEnded = errors.New("scan: the partition's owner ended before it took the retire step")

type retireRequest struct {
	Session string `json:"sid"`
}

type retireAnswer struct {
	Done  bool   `json:"done"`
	Error string `json:"error,omitempty"`
}

type retireResult struct {
	done bool
	err  error
}

type retireCall struct {
	sid    string
	result chan retireResult
}

// Retire is the retire of session sid for the replica's move-back endpoint (service.MoveOps): the
// retire step (Partition.Retire) of the owner of the session's partition, on that owner's
// goroutine, where this arm runs the partition, and otherwise a request on the partition's retire
// route (RetireSubject), which forwards it to the replica that does. It reports done only where
// that step does; a route no owner answers, no responder among them, leaves it not done. ctx
// bounds the wait.
func (a *Arm) Retire(ctx context.Context, sid string) (bool, error) {
	partition := native.FanoutPartition(sid, a.cfg.Partitions)
	a.mu.Lock()
	p := a.owned[partition]
	a.mu.Unlock()
	if p != nil {
		return p.retireOnTurn(ctx, sid)
	}
	return forwardRetire(ctx, a.conn, partition, sid)
}

func forwardRetire(ctx context.Context, conn *nats.Conn, partition uint32, sid string) (bool, error) {
	body, err := json.Marshal(retireRequest{Session: sid})
	if err != nil {
		return false, err
	}
	msg, err := conn.RequestWithContext(ctx, RetireSubject(partition), body)
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("scan: forward the retire of %s to partition %d's owner: %w", sid, partition, err)
	}
	var answer retireAnswer
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return false, fmt.Errorf("scan: partition %d's owner answered the retire of %s with %q: %w", partition, sid, msg.Data, err)
	}
	if answer.Error != "" {
		return false, fmt.Errorf("scan: partition %d's owner did not retire %s: %s", partition, sid, answer.Error)
	}
	return answer.Done, nil
}

func (p *Partition) subscribeRetires(ctx context.Context) error {
	if err := p.cfg.mayServe(ctx); err != nil {
		return err
	}
	var err error
	if p.retireSub, err = p.client.Conn.Subscribe(RetireSubject(p.partition), p.serveRetire); err != nil {
		return fmt.Errorf("scan: subscribe to partition %d's retire route: %w", p.partition, err)
	}
	flush, cancel := context.WithTimeout(ctx, retireWait)
	defer cancel()
	if err := p.client.Conn.FlushWithContext(flush); err != nil {
		return fmt.Errorf("scan: subscribe to partition %d's retire route: %w", p.partition, err)
	}
	return nil
}

func (p *Partition) serveRetire(msg *nats.Msg) {
	if err := p.cfg.mayServe(p.running); err != nil {
		return
	}
	var answer retireAnswer
	var request retireRequest
	if err := json.Unmarshal(msg.Data, &request); err != nil {
		answer.Error = fmt.Sprintf("the request %q is no retire: %v", msg.Data, err)
	} else {
		ctx, cancel := context.WithTimeout(p.running, retireWait)
		done, err := p.retireOnTurn(ctx, request.Session)
		cancel()
		if p.running.Err() != nil {
			return
		}
		answer.Done = done
		if err != nil {
			answer.Error = err.Error()
		}
	}
	body, err := json.Marshal(answer)
	if err == nil {
		err = msg.Respond(body)
	}
	if err != nil {
		p.log.Warn("the owner could not answer a retire on its route", "error", err)
	}
}

func (p *Partition) retireOnTurn(ctx context.Context, sid string) (bool, error) {
	call := retireCall{sid: sid, result: make(chan retireResult, 1)}
	select {
	case p.retires <- call:
	case <-p.running.Done():
		return false, errRetireEnded
	case <-ctx.Done():
		return false, ctx.Err()
	}
	select {
	case result := <-call.result:
		return result.done, result.err
	case <-p.running.Done():
		return false, errRetireEnded
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func (p *Partition) retireTurn(ctx context.Context) error {
	for {
		select {
		case call := <-p.retires:
			done, err := p.Retire(ctx, call.sid)
			call.result <- retireResult{done: done, err: err}
			if stop := p.stopped(ctx); stop != nil {
				return stop
			}
		default:
			return nil
		}
	}
}
