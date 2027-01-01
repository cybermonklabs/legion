package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func streamTimesOf(t *testing.T, step string) ([]streamMessage, streamTimesEnd) {
	t.Helper()
	f, err := os.Open(filepath.Join(step, streamTimesFile))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var messages []streamMessage
	var last string
	lines := bufio.NewScanner(z)
	for lines.Scan() {
		if last != "" {
			var m streamMessage
			if err := json.Unmarshal([]byte(last), &m); err != nil {
				t.Fatal(err)
			}
			messages = append(messages, m)
		}
		last = lines.Text()
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	var end struct {
		End *streamTimesEnd `json:"end"`
	}
	if err := json.Unmarshal([]byte(last), &end); err != nil || end.End == nil {
		t.Fatalf("the file's last line is not its end: %s (%v)", last, err)
	}
	return messages, *end.End
}

// TestStreamTimesKeepsWhatTheStreamStoredInTheWindow publishes to a real stream before and inside a
// step's window. Each message of the window is there with its subject, its ids and the time that the
// stream itself gives, one before the window is not, and both clocks, which are this machine's, differ
// by no more than the stated bound. Once the stream has dropped the window's first messages, the
// record says so.
func TestStreamTimesKeepsWhatTheStreamStoredInTheWindow(t *testing.T) {
	admin := os.Getenv("LEGION_TEST_PG_DSN")
	if admin == "" {
		if os.Getenv("LOADTEST_PG_TESTS") == "required" {
			t.Fatal("LEGION_TEST_PG_DSN is empty in the required Postgres target")
		}
		t.Skip("LEGION_TEST_PG_DSN is not set")
	}
	dir := t.TempDir()
	dsn := filepath.Join(dir, "dsn")
	if err := os.WriteFile(dsn, []byte(testdb.DatabaseOn(t, admin, "", "loadtest_stream_times")), 0o600); err != nil {
		t.Fatal(err)
	}
	_, url := testnats.Start(t)
	js, err := testnats.Connect(t, url).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: testnatsstream.NotificationsStream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	publish := func(subject, id, body string) {
		t.Helper()
		if _, err := js.Publish(subject, []byte(body), nats.MsgId(id)); err != nil {
			t.Fatal(err)
		}
	}
	publish("notifications.dispatch.issue.A-1.comment.created", "before", `{"event_id":"dispatch-1"}`)
	before, err := js.GetMsg(testnatsstream.NotificationsStream, 1)
	if err != nil {
		t.Fatal(err)
	}
	start := before.Time.Add(streamTimesLead + time.Millisecond)
	testwait.Until(t, "the clock to pass the first message", func() (struct{}, bool) {
		return struct{}{}, time.Now().After(before.Time.Add(2 * time.Millisecond))
	})
	publish("notifications.dispatch.issue.A-1.issue.updated", "owner", `{"event_id":"dispatch-2","payload":"{\"event_id\":\"another\"}"}`)
	publish("notifications.agent.ses-1", "direct", `{"event_id":"85d495b870e93d81"}`)
	publish("notifications.agent.ses-2", "", `no envelope`)
	step := filepath.Join(dir, "step")
	if err := os.Mkdir(step, 0o755); err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(map[string]any{"window_start": start, "window_end": start.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(step, "meta.json"), meta, 0o644); err != nil {
		t.Fatal(err)
	}
	read := func() ([]streamMessage, streamTimesEnd) {
		t.Helper()
		if err := runStreamTimes([]string{"-pg-file", dsn, "-nats", url, "-step", step}); err != nil {
			t.Fatal(err)
		}
		return streamTimesOf(t, step)
	}

	messages, end := read()
	want := []streamMessage{
		{Seq: 2, Subject: "notifications.dispatch.issue.A-1.issue.updated", MsgID: "owner", EventID: "dispatch-2"},
		{Seq: 3, Subject: "notifications.agent.ses-1", MsgID: "direct", EventID: "85d495b870e93d81"},
		{Seq: 4, Subject: "notifications.agent.ses-2"},
	}
	for i := range want {
		stored, err := js.GetMsg(testnatsstream.NotificationsStream, want[i].Seq)
		if err != nil {
			t.Fatal(err)
		}
		want[i].StoredAt = stored.Time.UTC()
	}
	if !slices.Equal(messages, want) {
		t.Errorf("the window's messages are %+v, want %+v", messages, want)
	}
	if end.Messages != 3 || end.FirstSeq != 2 || end.LastSeq != 4 || end.NoEventID != 1 || len(end.Problems) != 0 {
		t.Errorf("the end is %+v, want 3 messages from 2 to 4, one with no event id and no problem", end)
	}
	if len(end.Clocks) != 2 {
		t.Fatalf("the clocks were compared %d times, want before and after the read", len(end.Clocks))
	}
	for _, c := range end.Clocks {
		if c.BoundMS <= 0 || c.StreamMinusDatabaseMS > c.BoundMS || c.StreamMinusDatabaseMS < -c.BoundMS {
			t.Errorf("one machine's clock differs from itself by %v ms, more than its bound of %v ms", c.StreamMinusDatabaseMS, c.BoundMS)
		}
	}

	if err := js.PurgeStream(testnatsstream.NotificationsStream, &nats.StreamPurgeRequest{Sequence: 3}); err != nil {
		t.Fatal(err)
	}
	_, end = read()
	if len(end.Problems) != 1 || !strings.Contains(end.Problems[0], "begins at message 3") {
		t.Errorf("the stream dropped the window's first message, and the problems are %q", end.Problems)
	}
}

// TestClockDifferenceIsTheStreamsLessTheDatabases gives both readers clocks that are wrong by a known
// amount and answers that take a known time: the difference is theirs, within a bound that the slow
// answers do not widen.
func TestClockDifferenceIsTheStreamsLessTheDatabases(t *testing.T) {
	t.Parallel()
	asked := 0
	clock := func(ahead time.Duration) func(context.Context) (time.Time, error) {
		return func(context.Context) (time.Time, error) {
			asked++
			if asked%5 != 0 {
				time.Sleep(20 * time.Millisecond)
			}
			return time.Now().Add(ahead), nil
		}
	}
	got, err := compareClocks(t.Context(), clock(40*time.Millisecond), clock(-210*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if d := got.StreamMinusDatabaseMS + 250; d > got.BoundMS || d < -got.BoundMS {
		t.Errorf("the stream is 250 ms behind the database, and the difference is %v ms within %v ms", got.StreamMinusDatabaseMS, got.BoundMS)
	}
	if got.BoundMS >= 10 {
		t.Errorf("the bound is %v ms, which a slow answer gave", got.BoundMS)
	}
}
