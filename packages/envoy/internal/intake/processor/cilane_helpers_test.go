//go:build unix

package processor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ciPublisherFunc is a CI-lane publisher of one function.
type ciPublisherFunc func(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error)

func (f ciPublisherFunc) PublishCIObservation(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error) {
	return f(ctx, item)
}

// ciTries records each try of the CI lane a processor makes, from the GitHub durable or from a
// pending copy: the moment it started on the processor's clock and the delivery's GUID, before the
// publisher under it is asked.
type ciTries struct {
	clock clock.Clock
	mu    sync.Mutex
	at    []time.Time
	guids []string
}

// wrap is under with each try recorded (proctest.ProcessorSetup.CIPublisher).
func (r *ciTries) wrap(under pending.Publisher) pending.Publisher {
	return ciPublisherFunc(func(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error) {
		r.mu.Lock()
		r.at = append(r.at, r.clock.Now())
		r.guids = append(r.guids, item.SourceEventID)
		r.mu.Unlock()
		return under.PublishCIObservation(ctx, item)
	})
}

// count is how many tries were made.
func (r *ciTries) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.at)
}

// of is how many tries were made of the delivery guid.
func (r *ciTries) of(guid string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, tried := range r.guids {
		if tried == guid {
			n++
		}
	}
	return n
}

// try is the n-th try's moment and GUID.
func (r *ciTries) try(n int) (time.Time, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.at[n], r.guids[n]
}

// awaitTries waits until n tries were made.
func (r *ciTries) awaitTries(t testing.TB, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d tries of the CI lane", n), func() (int, bool) { got := r.count(); return got, got >= n })
}

// ciDelivery is a GitHub delivery of a CI kind whose body also maps to two envelopes of the
// GitHub lane: a workflow_run of the default branch, with the repository id that the fixture
// leaves out and the CI lane's routing identity needs.
func ciDelivery(t *testing.T, guid string) githubDelivery {
	t.Helper()
	d := twoEnvelopes(t, guid)
	var body map[string]any
	require.NoError(t, json.Unmarshal(d.body, &body))
	body["repository"].(map[string]any)["id"] = 9007199254740997
	var err error
	d.body, err = json.Marshal(body)
	require.NoError(t, err)
	return d
}

// ciCaseDelivery is the delivery guid of the small case file, with body changed by change where it
// is not nil.
func ciCaseDelivery(t *testing.T, file, guid string, change func(body map[string]any)) githubDelivery {
	t.Helper()
	c := ciCases[slices.IndexFunc(ciCases, func(c ciCase) bool { return c.file == file })]
	body := ciCaseBody(t, c)
	if change != nil {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(body, &decoded))
		change(decoded)
		var err error
		body, err = json.Marshal(decoded)
		require.NoError(t, err)
	}
	return githubDelivery{event: c.event, id: guid, body: body}
}

// refusedProjection is a workflow_job delivery whose projection the mapper refuses: its job has no
// id, the routing identity of the contract's "Exact retained fields".
func refusedProjection(t *testing.T, guid string) githubDelivery {
	t.Helper()
	return ciCaseDelivery(t, "workflow_job-queued", guid, func(body map[string]any) {
		delete(body["workflow_job"].(map[string]any), "id")
	})
}

// sized is d with its body padded by a field no mapper reads to size bytes.
func sized(t *testing.T, d githubDelivery, size int) githubDelivery {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(d.body, &body))
	body["intake_test_padding"] = ""
	base, err := json.Marshal(body)
	require.NoError(t, err)
	require.Less(t, len(base), size)
	body["intake_test_padding"] = strings.Repeat("x", size-len(base))
	d.body, err = json.Marshal(body)
	require.NoError(t, err)
	require.Len(t, d.body, size)
	return d
}

// pendingCopies is each copy ENVOY_INTAKE_CI_PENDING holds, in stream order, read with the
// stream's message get and no consumer.
func pendingCopies(t testing.TB, rig *proctest.Rig) []*natsgo.RawStreamMsg {
	t.Helper()
	info, err := rig.JS.StreamInfo(bus.IntakeCIPendingStream)
	require.NoError(t, err)
	var copies []*natsgo.RawStreamMsg
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := rig.JS.GetMsg(bus.IntakeCIPendingStream, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		require.NoError(t, err)
		copies = append(copies, msg)
	}
	return copies
}

func pendingCopyCount(t testing.TB, rig *proctest.Rig) uint64 {
	t.Helper()
	info, err := rig.JS.StreamInfo(bus.IntakeCIPendingStream)
	require.NoError(t, err)
	return info.State.Msgs
}

// copiesOf is each copy of the delivery guid the pending stream holds.
func copiesOf(t testing.TB, rig *proctest.Rig, guid string) []*natsgo.RawStreamMsg {
	t.Helper()
	var found []*natsgo.RawStreamMsg
	for _, msg := range pendingCopies(t, rig) {
		if strings.HasPrefix(msg.Subject, bus.IntakeCIPendingSubjects+".github."+bus.SenderToken(guid)+".") {
			found = append(found, msg)
		}
	}
	return found
}

// awaitCopies waits until the pending stream holds n copies.
func awaitCopies(t testing.TB, rig *proctest.Rig, n int) []*natsgo.RawStreamMsg {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d copies in %s", n, bus.IntakeCIPendingStream), func() ([]*natsgo.RawStreamMsg, bool) {
		copies := pendingCopies(t, rig)
		return copies, len(copies) == n
	})
}

// objectNames is the name of each object bucket holds, read as intaketest.Rig.Objects reads the body
// store: from the meta subjects, with the stream's message get and no consumer.
func objectNames(t testing.TB, rig *proctest.Rig, bucket string) []string {
	t.Helper()
	stream, metas := "OBJ_"+bucket, "$O."+bucket+".M.>"
	info, err := rig.JS.StreamInfo(stream, &natsgo.StreamInfoRequest{SubjectsFilter: metas})
	require.NoError(t, err)
	var names []string
	for subject := range info.State.Subjects {
		record, err := rig.JS.GetLastMsg(stream, subject)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		require.NoError(t, err)
		var object natsgo.ObjectInfo
		require.NoError(t, json.Unmarshal(record.Data, &object))
		if !object.Deleted {
			names = append(names, object.Name)
		}
	}
	slices.Sort(names)
	return names
}

// awaitPendingBodies waits until the pending body store holds n bodies, and answers their names.
func awaitPendingBodies(t testing.TB, rig *proctest.Rig, n int) []string {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d pending bodies", n), func() ([]string, bool) {
		names := objectNames(t, rig, bus.IntakeCIPendingBodiesBucket)
		return names, len(names) == n
	})
}

// awaitCount waits until the series of name with labels in registry sum to want.
func awaitCount(t testing.TB, registry *metrics.Registry, name string, labels map[string]string, want int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s%v at %d", name, labels, want), func() (int64, bool) {
		got := intaketest.Count(registry, name, labels)
		return got, got == want
	})
}

// gapLines is each CI-gap line of reason the rig's processors wrote.
func gapLines(t testing.TB, rig *proctest.Rig, reason string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range intaketest.LinesOf(t, rig.Logs, pending.GapLine) {
		if line["reason"] == reason {
			lines = append(lines, line)
		}
	}
	return lines
}

// requireGap requires that the delivery guid is counted once as a gap of reason and logged once,
// at level, with its sender's id.
func requireGap(t testing.TB, rig *proctest.Rig, registry *metrics.Registry, guid, reason, level string) {
	t.Helper()
	awaitCount(t, registry, pending.GapsMetric, map[string]string{"reason": reason, "hook": intaketest.FirstAppHookID}, 1)
	var found []map[string]any
	for _, line := range gapLines(t, rig, reason) {
		if line["delivery"] == guid {
			found = append(found, line)
		}
	}
	require.Len(t, found, 1, "the gap %s of %s was logged %d times", reason, guid, len(found))
	require.Equal(t, level, found[0]["level"])
}

// fillCIEvents fills ENVOY_CI_EVENTS to a limit of the messages it holds, one of the test's own at
// least, so it refuses each further publication as full, and answers a function that gives it room
// again.
func fillCIEvents(t testing.TB, rig *proctest.Rig) (repair func()) {
	t.Helper()
	info, err := rig.JS.StreamInfo(bus.CIEventsStream)
	require.NoError(t, err)
	if info.State.Msgs == 0 {
		_, err := rig.JS.Publish(bus.CISubjects+".intake-fill.intake-fill.workflow_job", []byte("{}"))
		require.NoError(t, err)
		info, err = rig.JS.StreamInfo(bus.CIEventsStream)
		require.NoError(t, err)
	}
	config := info.Config
	config.MaxMsgs = int64(info.State.Msgs)
	_, err = rig.JS.UpdateStream(&config)
	require.NoError(t, err)
	return func() {
		roomy := config
		roomy.MaxMsgs = -1
		_, err := rig.JS.UpdateStream(&roomy)
		require.NoError(t, err, "give %s room again", bus.CIEventsStream)
	}
}

// setPendingStream changes the pending stream's configuration by change.
func setPendingStream(t testing.TB, rig *proctest.Rig, change func(*natsgo.StreamConfig)) {
	t.Helper()
	info, err := rig.JS.StreamInfo(bus.IntakeCIPendingStream)
	require.NoError(t, err)
	config := info.Config
	change(&config)
	_, err = rig.JS.UpdateStream(&config)
	require.NoError(t, err)
}

// ciPublicationsOf is how many publications ENVOY_CI_EVENTS holds of each of guids.
func ciPublicationsOf(t testing.TB, rig *proctest.Rig, guids []string) map[string]int {
	t.Helper()
	counts, _ := ciPublicationSnapshot(t, rig, guids)
	return counts
}

// ciPublicationSnapshot reads the CI stream once and decodes each envelope once for both counts
// and stored order. It matches the same identities as ciMessagesOf, not text inside a payload.
func ciPublicationSnapshot(t testing.TB, rig *proctest.Rig, guids []string) (map[string]int, []string) {
	t.Helper()
	counts := make(map[string]int, len(guids))
	identities := make([]struct{ guid, id, tokenID string }, 0, len(guids))
	for _, guid := range guids {
		if _, exists := counts[guid]; exists {
			continue
		}
		counts[guid] = 0
		identities = append(identities, struct{ guid, id, tokenID string }{
			guid: guid, id: "github." + guid, tokenID: "github:token:" + bus.SenderToken(guid),
		})
	}
	var order []string
	for _, msg := range rig.CIPublished(t) {
		var item contracts.Envelope
		require.NoError(t, json.Unmarshal(msg.Data, &item), "a message of %s is no envelope", bus.CIEventsStream)
		id := msg.Header.Get(natsgo.MsgIdHdr)
		for _, identity := range identities {
			if item.SourceEventID == identity.guid || id == identity.id || id == identity.tokenID {
				counts[identity.guid]++
				order = append(order, identity.guid)
			}
		}
	}
	return counts, order
}

// sendAndAwait sends d through to and waits until the delivery stream holds no delivery, so a row
// sends more deliveries than the delivery stream at its limit holds.
func sendAndAwait(t *testing.T, rig *proctest.Rig, to *intaketest.Receiver, d githubDelivery) {
	t.Helper()
	requireStored(t, send(t, to, d), "the delivery "+d.id)
	awaitAcknowledged(t, rig)
}

// slackPublished reports whether the notification stream holds the envelope of the Slack event
// eventID.
func slackPublished(t testing.TB, rig *proctest.Rig, eventID string) bool {
	t.Helper()
	return rig.PublicationIDs(t)[listenerKey(delivery.Slack, eventID, slackTopic(t))] == 1
}
