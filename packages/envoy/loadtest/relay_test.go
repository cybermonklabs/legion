package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// TestJoinDeliveryTimesFromPublish: a receipt that carries the stream's store time gets a delivery
// latency from publish; one whose frame carried no readable Envoy-Stored-At gets none.
func TestJoinDeliveryTimesFromPublish(t *testing.T) {
	const msNs = int64(time.Millisecond)
	writes := []writeRec{{Marker: 1, Kind: kindComment, Issue: "LGA-1", InWindow: true, Sent: 990 * msNs, Arrival: 1000 * msNs, Response: 1100 * msNs, Status: 201}}
	commits := []commitRow{{EventID: 10, Type: "comment.created", Marker: 1, CommitNs: 1050 * msNs}}
	receipts := []receipt{
		{EventID: 10, Recv: 1200 * msNs, Published: 1060 * msNs},
		{EventID: 10, Recv: 1400 * msNs, Published: 1060 * msNs},
		{EventID: 10, Recv: 1300 * msNs},
	}
	got, _ := (deliveryJoin{writes: writes, commits: commits, receipts: receipts, watchers: map[string]int{"LGA-1": 3}, durationS: 10}).join()
	if got.DeliveryMsFromPublish.N != 2 || got.DeliveryMsFromPublish.P50 != 140 || got.DeliveryMsFromPublish.Max != 340 {
		t.Errorf("delivery from publish %+v, want n 2, p50 140, max 340", got.DeliveryMsFromPublish)
	}
	if got.DeliveryMsFromArrival.N != 3 || got.Missing != 0 {
		t.Errorf("delivery from arrival n %d, missing %d, want 3 and 0", got.DeliveryMsFromArrival.N, got.Missing)
	}
}

// relayFrame is a relay frame of event id on subject, stream sequence seq, stored at storedAt.
func relayFrame(t *testing.T, subject string, seq string, delivered string, storedAt time.Time, id int64) *nats.Msg {
	t.Helper()
	payload, _ := json.Marshal(map[string]any{"id": id, "type": "comment.created"})
	data, _ := json.Marshal(contracts.Envelope{EventID: "e", Topic: subject, Payload: string(payload)})
	m := nats.NewMsg("notifications.envoy.deliver.ses-lg-0000")
	m.Data = data
	m.Header.Set(bus.RelayHeaderSubject, subject)
	m.Header.Set(bus.RelayHeaderStreamSeq, seq)
	m.Header.Set(bus.RelayHeaderDelivered, delivered)
	m.Header.Set(bus.RelayHeaderStoredAt, storedAt.UTC().Format(time.RFC3339Nano))
	return m
}

// TestRelayHandlerCountsEachSequenceOnce: a session's relay frames are its receipts, each stream
// sequence once, on the agent topic when the frame's subject is the session's agent subject, and
// with the stream's store time; a frame delivered again is counted as a duplicate and redelivery.
func TestRelayHandlerCountsEachSequenceOnce(t *testing.T) {
	ns := &natsSessions{receipts: newCollector[receipt](16), envelopes: envelopeSamples{data: map[string][]byte{}, marked: map[string]bool{}}}
	ns.relay = newRelaySessions(1, 1)
	agent := contracts.LegacyAgentSubject("ses-lg-0000")
	h := ns.relay.handler(ns, 0, agent, 1)
	stored := time.Unix(100, 5)
	h(relayFrame(t, "notifications.dispatch.issue.LGA-1.comment", "7", "1", stored, 10))
	h(relayFrame(t, "notifications.dispatch.issue.LGA-1.comment", "7", "2", stored, 10))
	h(relayFrame(t, agent, "8", "1", stored, 10))

	rs := ns.receipts.snapshot()
	if len(rs) != 2 || rs[0].Agent || !rs[1].Agent || rs[0].Published != stored.UnixNano() || rs[0].EventID != 10 {
		t.Fatalf("receipts %+v, want an issue-topic and an agent-topic receipt of event 10 published at %d", rs, stored.UnixNano())
	}
	d := ns.relay.summary()
	if d.Frames != 3 || d.Duplicates != 1 || d.Redelivered != 1 {
		t.Errorf("frames %d duplicates %d redelivered %d, want 3, 1, 1", d.Frames, d.Duplicates, d.Redelivered)
	}
	// The frames carry no reply subject here: each of the two replies per frame is an error.
	if d.ReplyErrors != 6 {
		t.Errorf("reply errors %d, want 6", d.ReplyErrors)
	}
}

// TestRelayAnswersCountTheSessionsOnConsumerDelivery: the summary counts each session by its last
// registration answer -- consumer delivery, an answer naming no consumer, or none at all -- and
// counts the answers that changed a session's mode.
func TestRelayAnswersCountTheSessionsOnConsumerDelivery(t *testing.T) {
	r := newRelaySessions(4, 2)
	if r.epochs[0] == "" || r.epochs[0] == r.epochs[1] {
		t.Fatalf("epochs %q: want one random epoch per connection", r.epochs)
	}
	r.answered(0, sessionDeliveryConsumer, "stream-a")
	r.answered(1, sessionDeliveryConsumer, "stream-a")
	// An empty answer is not the same as an answer naming a non-consumer mode.
	r.answered(1, "", "")
	r.answered(2, "core", "")
	d := r.summary()
	if d.ConsumerSessions != 1 || d.NoConsumerSessions != 1 || d.Unanswered != 2 || d.ModeChanges != 1 {
		t.Errorf("summary %+v, want 1 consumer, 1 without a consumer, 2 unanswered, 1 mode change", d)
	}
}

// TestRelayResumePointFollowsDoneFrames: as the plugin's, a session's registration carries no
// resume point before it answered a frame done, then its stream and highest done sequence; an
// answer naming another stream starts the resume point again.
func TestRelayResumePointFollowsDoneFrames(t *testing.T) {
	t.Setenv("LOADTEST_NO_RESUME", "")
	r := newRelaySessions(1, 1)
	ns := &natsSessions{
		relay: r, receipts: newCollector[receipt](16),
		envelopes: envelopeSamples{data: map[string][]byte{}, marked: map[string]bool{}},
	}
	r.answered(0, sessionDeliveryConsumer, "stream-a")
	if resume := r.delivery(0).Resume; resume != nil {
		t.Fatalf("resume point before any frame: %+v", *resume)
	}
	handle := r.handler(ns, 0, contracts.LegacyAgentSubject("ses-lg-0000"), 1)
	for _, seq := range []string{"12", "9"} {
		frame := relayFrame(t, "notifications.dispatch.issue.LGA-1.comment", seq, "1", time.Unix(100, 0), 10)
		frame.Header.Set(bus.RelayHeaderStreamID, "stream-a")
		handle(frame)
	}
	resume := r.delivery(0).Resume
	if resume == nil || resume.StreamID != "stream-a" || resume.Seq == nil || *resume.Seq != 12 {
		t.Errorf("resume point %+v, want stream-a at 12", resume)
	}
	r.answered(0, sessionDeliveryConsumer, "stream-b")
	if resume := r.delivery(0).Resume; resume != nil {
		t.Errorf("resume point after the stream changed: %+v", *resume)
	}
}

// TestTablesShowSessionDelivery: the session-delivery table shows the sessions on consumer
// delivery, the latency from publish, and the listener's and NATS's trends; a step with no
// delivery summary shows "-" where consumer delivery has no value.
func TestTablesShowSessionDelivery(t *testing.T) {
	consumers, pulls, sessionPulls := 1003.0, 40.0, 33.3
	consumer := stepData{name: "after", sum: summary{
		Config:   summaryConfig{Step: "after"},
		Events:   eventsSummary{DeliveryMsFromPublish: stat{N: 10, P50: 12, P99: 80}, DeliveryMsFromArrival: stat{N: 10, P50: 900, P99: 4000}},
		Sessions: sessionsSummary{Delivery: &sessionDeliverySummary{ConsumerSessions: 1000, Frames: 50}},
		Resources: &resourcesSummary{JSConsumersMax: &consumers, PullRequestsPerS: &pulls, SessionPullRequestsPerS: &sessionPulls,
			RSSMiBMax: map[string]float64{"listener": 90}, Trends: map[string]trend{"listener": {CoresFirstThird: 0.1, CoresLastThird: 0.12, RSSMiBFirstThird: 80, RSSMiBLastThird: 85}}},
	}}
	unmeasured := stepData{name: "before", sum: summary{Config: summaryConfig{Step: "before"}}}
	rows, sources := sessionDeliveryRows(t, renderTables([]stepData{consumer, unmeasured}))
	if !slices.Contains(sources, "Envoy-Stored-At") {
		t.Errorf("the publish-latency table's source references %q omit the frame's stored-at header", sources)
	}
	after := rows["after"]
	for _, col := range []struct {
		name, format string
		want         []float64
	}{
		{"sessions on consumer / without one", "%f / %f", []float64{1000, 0}},
		{"delivery ms from publish p50 / p99", "%f / %f", []float64{12, 80}},
		{"listener cores first / last third", "%f / %f", []float64{0.1, 0.12}},
		{"listener RSS MiB first / last third (max)", "%f / %f (%f)", []float64{80, 85, 90}},
		{"JetStream consumers max (server-wide)", "%f", []float64{1003}},
		{"pull requests/s all / session", "%f / %f", []float64{40, 33.3}},
	} {
		got := make([]float64, len(col.want))
		args := make([]any, len(got))
		for i := range got {
			args[i] = &got[i]
		}
		if n, err := fmt.Sscanf(strings.ReplaceAll(after[col.name], ",", ""), col.format, args...); n != len(got) || err != nil || !slices.Equal(got, col.want) {
			t.Errorf("column %q = %q, want values %v", col.name, after[col.name], col.want)
		}
	}
	if got := after["ENVOY_NOTIFICATIONS consumers start / end (sessions registered)"]; got != "? / ? (0)" {
		t.Errorf("unread stream counts = %q, want both start and end unavailable", got)
	}
	for _, name := range []string{"sessions on consumer / without one", "JetStream consumers max (server-wide)"} {
		if got := rows["before"][name]; got != "-" {
			t.Errorf("unmeasured column %q = %q, want unavailable", name, got)
		}
	}
}

func sessionDeliveryRows(t *testing.T, md string) (map[string]map[string]string, []string) {
	t.Helper()
	var table string
	for _, section := range strings.Split(md, "\n## ") {
		for line := range strings.SplitSeq(section, "\n") {
			if !strings.HasPrefix(line, "|") {
				continue
			}
			header := runEvidenceCells(line)
			if slices.Contains(header, "delivery ms from publish p50 / p99") &&
				slices.Contains(header, "sessions on consumer / without one") {
				if table != "" {
					t.Fatal("more than one table has the session-delivery columns")
				}
				table = section
			}
			break
		}
	}
	if table == "" {
		t.Fatal("no table has the session-delivery columns")
	}
	rows := make(map[string]map[string]string)
	var header []string
	for _, line := range strings.Split(table, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := runEvidenceCells(line)
		if header == nil {
			header = cells
			continue
		}
		if strings.Trim(cells[0], "-:") == "" {
			continue
		}
		if len(cells) != len(header) {
			t.Fatalf("row %q has %d cells for %d columns", cells[0], len(cells), len(header))
		}
		row := make(map[string]string, len(cells)-1)
		for i := 1; i < len(cells); i++ {
			row[header[i]] = cells[i]
		}
		rows[cells[0]] = row
	}
	if len(rows) == 0 {
		t.Fatal("the session delivery table has no rows")
	}
	var sources []string
	parts := strings.Split(table, "`")
	for i := 1; i+1 < len(parts); i += 2 {
		sources = append(sources, parts[i])
	}
	return rows, sources
}

func runEvidenceCells(line string) []string {
	cells := strings.Split(strings.Trim(line, "|"), "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}
