package handover_test

import (
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/handover"
	"github.com/sjawhar/envoy/internal/testnats"
)

// heldLease is a reconcile lease a test holds or not (handover.LeaseHolder).
type heldLease struct{ held atomic.Bool }

func (l *heldLease) Holds() bool { return l.held.Load() }

// fixedCoverage is coverage a test fixes (handover.Coverage).
type fixedCoverage struct{ covered, ended []string }

func (c fixedCoverage) Coverage(time.Time, time.Time) ([]string, []string) { return c.covered, c.ended }

// answersTo publishes one ask on conn with a reply subject of the Dispatch replica's family, and
// answers each answer that comes before a quiet of a second once the first has, or within a second
// when none has: the answers of the ask's window. It reports how long the first took.
func answersTo(t *testing.T, conn *natsgo.Conn, nonce string) ([]handover.CoverageAnswer, time.Duration) {
	t.Helper()
	reply := "envoy.intake.coverage.reply.example-dispatch." + nonce
	sub, err := conn.SubscribeSync(reply)
	require.NoError(t, err)
	defer func() { _ = sub.Unsubscribe() }()
	require.NoError(t, conn.Flush())
	sent := time.Now()
	require.NoError(t, conn.PublishRequest(bus.IntakeCoverageAskSubject, reply, nil))
	var answers []handover.CoverageAnswer
	var first time.Duration
	for {
		msg, err := sub.NextMsg(handover.AnswerWithin)
		if errors.Is(err, natsgo.ErrTimeout) {
			return answers, first
		}
		require.NoError(t, err)
		if answers == nil {
			first = time.Since(sent)
		}
		var answer handover.CoverageAnswer
		require.NoError(t, json.Unmarshal(msg.Data, &answer))
		answers = append(answers, answer)
	}
}

// Only the process that holds the reconcile lease answers a coverage ask, within a second of its
// receipt, with what it covers and what it ended in the 2 minutes before; a process that does not
// hold it sends nothing, and the holder that loses it stops answering. Two answerers run on one
// NATS server, the processor's side of the row no lease of Dispatch's coverage table.
func TestOnlyTheReconcileLeaseHolderAnswersTheCoverageAsk(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	coverage := fixedCoverage{covered: []string{"acme/widgets"}, ended: []string{"acme/gadgets"}}
	holder, other := &heldLease{}, &heldLease{}
	holder.held.Store(true)
	for _, lease := range []*heldLease{holder, other} {
		answerer, err := handover.NewAnswerer(handover.AnswererConfig{Conn: testnats.Connect(t, uri), Lease: lease, Coverage: coverage})
		require.NoError(t, err)
		stop, err := answerer.Start()
		require.NoError(t, err)
		t.Cleanup(stop)
	}
	asker := testnats.Connect(t, uri)

	answers, first := answersTo(t, asker, "00000000000000000000000000000001")
	require.Equal(t, []handover.CoverageAnswer{{Covered: []string{"acme/widgets"}, Ended: []string{"acme/gadgets"}}}, answers,
		"the answers to one ask, beside one holder of the lease and one process without it")
	require.Less(t, first, handover.AnswerWithin, "the holder's answer came later than a second after the ask")

	holder.held.Store(false)
	answers, _ = answersTo(t, asker, "00000000000000000000000000000002")
	require.Empty(t, answers, "a process that holds no reconcile lease answered")
}
