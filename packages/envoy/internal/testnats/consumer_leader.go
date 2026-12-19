//go:build unix

package testnats

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// StepDownConsumer transfers the consumer's leadership to a current replica in this cluster.
// It waits for a caught-up follower before requesting the transfer, so a newly created
// consumer does not step down before any follower can take over and re-elect itself.
// It fails the test if the API refuses or no replacement appears within a minute.
func (c *Cluster) StepDownConsumer(t testing.TB, conn *nats.Conn, stream, consumer string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
	defer cancel()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream to move consumer %s/%s: %v", stream, consumer, err)
	}
	// A read sent during the election can go unanswered, rather than arrive late.
	// Bound each attempt as awaitInfo does, so that read cannot consume the whole wait.
	readInfo := func() (*nats.ConsumerInfo, error) {
		attempt, cancel := context.WithTimeout(ctx, readWait)
		defer cancel()
		return js.ConsumerInfo(stream, consumer, nats.Context(attempt))
	}
	// Each Eventually has a minute of its own, so the second would run past ctx, the one minute
	// both waits share, where every read fails at once: await fails the test once ctx has ended.
	await := func(what string, holds func(*nats.ConsumerInfo) bool) {
		t.Helper()
		testwait.Eventually(t, what, func() bool {
			info, err := readInfo()
			if err == nil && holds(info) {
				return true
			}
			if ctx.Err() != nil {
				t.Fatalf("move consumer %s/%s: gave up waiting for %s within a minute: %v", stream, consumer, what, context.Cause(ctx))
			}
			return false
		})
	}
	leader, replacement := "", ""
	await("the consumer's leader and a current replica", func(info *nats.ConsumerInfo) bool {
		if info.Cluster == nil || info.Cluster.Leader == "" {
			return false
		}
		for _, replica := range info.Cluster.Replicas {
			if replica.Current && !replica.Offline && c.Member(replica.Name) >= 0 {
				leader, replacement = info.Cluster.Leader, replica.Name
				return true
			}
		}
		return false
	})
	// The JSON of the server's JSApiLeaderStepdownRequest, written here because the oldest server
	// this package builds against (the forced-order run of 2.10.29) has no Placement.Preferred.
	var request struct {
		Placement struct {
			Preferred string `json:"preferred"`
		} `json:"placement"`
	}
	request.Placement.Preferred = replacement
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("encode consumer leader placement: %v", err)
	}
	answer, err := conn.RequestWithContext(ctx, "$JS.API.CONSUMER.LEADER.STEPDOWN."+stream+"."+consumer, body)
	if err != nil {
		t.Fatalf("step down consumer %s/%s: %v", stream, consumer, err)
	}
	var result struct {
		Success bool           `json:"success"`
		Error   *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &result); err != nil {
		t.Fatalf("decode consumer stepdown answer %s: %v", answer.Data, err)
	}
	if result.Error != nil || !result.Success {
		t.Fatalf("consumer %s/%s refused leader stepdown: %s", stream, consumer, answer.Data)
	}
	await("a different consumer leader", func(info *nats.ConsumerInfo) bool {
		return info.Cluster != nil && info.Cluster.Leader != "" && info.Cluster.Leader != leader
	})
}
