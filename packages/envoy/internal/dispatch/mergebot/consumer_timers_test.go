package mergebot

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// A consumer whose settings name neither timer keeps production's: a failed event goes back for
// 10 s and a handler is cut at 20 s, so an event behind a poisoned one waits at most 90 s. A
// negative timer is refused. NewRunnerConsumer contacts neither NATS nor the store, so stand-ins
// that answer nothing serve, and no timer runs.
func TestRunnerConsumerKeepsProductionsTimersWhenNoneIsSet(t *testing.T) {
	t.Parallel()
	type noJetStream struct{ natsgo.JetStreamContext }
	type noStore struct{ RunnerEventStore }
	c, err := NewRunnerConsumer(noJetStream{}, noStore{}, RunnerConsumerSettings{ProjectToken: "infra"})
	if err != nil {
		t.Fatal(err)
	}
	if c.retryDelay != 10*time.Second || c.handlerDeadline != 20*time.Second {
		t.Fatalf("retry delay %s and handler deadline %s, want 10s and 20s", c.retryDelay, c.handlerDeadline)
	}
	if worst := poisonBound * (c.handlerDeadline + c.retryDelay); worst != 90*time.Second {
		t.Fatalf("an event behind a poisoned one waits at most %s, want 90s", worst)
	}
	for _, settings := range []RunnerConsumerSettings{
		{ProjectToken: "infra", RetryDelay: -time.Second},
		{ProjectToken: "infra", HandlerDeadline: -time.Second},
	} {
		if _, err := NewRunnerConsumer(noJetStream{}, noStore{}, settings); err == nil {
			t.Errorf("a consumer with retry delay %s and handler deadline %s was made, want a refusal", settings.RetryDelay, settings.HandlerDeadline)
		}
	}
}
