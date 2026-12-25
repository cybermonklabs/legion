package testnats_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

type firstReadUnanswered struct {
	natsgo.JetStreamContext
	reads   atomic.Int32
	release chan struct{}
}

func (js *firstReadUnanswered) StreamInfo(stream string, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	if js.reads.Add(1) == 1 {
		ended := context.Background()
		for _, opt := range opts {
			switch bound := opt.(type) {
			case natsgo.ContextOpt:
				ended = bound.Context
			case natsgo.MaxWait:
				var cancel context.CancelFunc
				ended, cancel = context.WithTimeout(context.Background(), time.Duration(bound))
				defer cancel()
			}
		}
		select {
		case <-ended.Done():
			return nil, natsgo.ErrTimeout
		case <-js.release:
			return nil, natsgo.ErrTimeout
		}
	}
	since := time.Now()
	return &natsgo.StreamInfo{
		Config: natsgo.StreamConfig{Name: stream, Replicas: 3},
		Cluster: &natsgo.ClusterInfo{Leader: "n1", LeaderSince: &since, Replicas: []*natsgo.PeerInfo{
			{Name: "n2", Current: true},
			{Name: "n3", Current: true},
		}},
	}, nil
}

func TestACopiesWaitReadsAgainSoonAfterAReadDrawsNoAnswer(t *testing.T) {
	js := &firstReadUnanswered{release: make(chan struct{})}
	t.Cleanup(func() { close(js.release) })
	began := time.Now()
	info := testnats.AwaitStreamCopies(t, js, "COPIES", 3)
	if info.Cluster == nil || info.Cluster.Leader != "n1" {
		t.Fatalf("the wait returned %+v, not the answer of the read it sent after the unanswered one", info)
	}
	if took := time.Since(began); took >= 5*time.Second {
		t.Fatalf("the wait took %s to read again after a read that drew no answer; a read the server never answers must not hold it for long", took)
	}
}
