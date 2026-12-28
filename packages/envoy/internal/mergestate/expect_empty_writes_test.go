package mergestate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	guardStreamInfo = "STREAM.INFO"
	guardMessageGet = "STREAM.MSG.GET"
)

const guardNoMessage = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`

type guardFixture struct {
	stream, subject string

	mu      sync.Mutex
	answers map[string][]string
	asked   []string
}

func (f *guardFixture) RequestWithContext(_ context.Context, subject string, data []byte) (*nats.Msg, error) {
	var request struct {
		SubjectsFilter string `json:"subjects_filter"`
		LastBySubject  string `json:"last_by_subj"`
	}
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, fmt.Errorf("decode the guard's request to %s: %w", subject, err)
	}
	var kind string
	switch {
	case subject == "$JS.API."+guardStreamInfo+"."+f.stream && request.SubjectsFilter == f.subject:
		kind = guardStreamInfo
	case subject == "$JS.API."+guardMessageGet+"."+f.stream && request.LastBySubject == f.subject:
		kind = guardMessageGet
	default:
		return nil, fmt.Errorf("the fixture answers stream %s's filtered info and last message of %s, not %s %s", f.stream, f.subject, subject, data)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, kind)
	answers := f.answers[kind]
	if len(answers) == 0 {
		return nil, fmt.Errorf("the fixture holds no answer to %s", subject)
	}
	if len(answers) > 1 {
		f.answers[kind] = answers[1:]
	}
	return &nats.Msg{Subject: subject, Data: []byte(answers[0])}, nil
}

func guardLeaderInfo(t *testing.T, stream, subject string) string {
	t.Helper()
	peer := func(name string) map[string]any {
		return map[string]any{"name": name, "current": true, "active": 1_000_000, "lag": 0}
	}
	answer, err := json.Marshal(map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_info_response",
		"total":   1,
		"offset":  0,
		"limit":   100_000,
		"config":  map[string]any{"name": stream, "num_replicas": 3, "storage": "file"},
		"created": "2026-12-24T00:00:00Z",
		"state": map[string]any{
			"messages": 4, "bytes": 812, "first_seq": 3, "first_ts": "2026-12-24T00:00:00Z",
			"last_seq": 6, "last_ts": "2026-12-24T00:00:05Z", "num_subjects": 4, "consumer_count": 0,
			"subjects": map[string]uint64{subject: 1},
		},
		"cluster": map[string]any{
			"name":         "hub",
			"leader":       "hub-1",
			"leader_since": "2026-12-24T00:00:01Z",
			"replicas":     []map[string]any{peer("hub-0"), peer("hub-2")},
		},
		"ts": "2026-12-24T00:00:06Z",
	})
	if err != nil {
		t.Fatalf("encode the leader's filtered stream info: %v", err)
	}
	return string(answer)
}

func guardSeries(t *testing.T, registry *metrics.Registry, stream, writer string) (int64, bool) {
	t.Helper()
	const name = "envoy_unreadable_subject_total"
	series := fmt.Sprintf("%s{stream=%q,writer=%q} ", name, stream, writer)
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if value, ok := strings.CutPrefix(line, series); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return count, true
		}
	}
	return 0, false
}

func TestExpectEmptyWritesUseTheGuard(t *testing.T) {
	t.Run("A15", func(t *testing.T) {
		p := PullRequest{Owner: "example-org", Repo: "example-repo", Number: "75"}
		subject := "$KV." + bus.MergeStateBucket + "." + Key(p)
		fixture := &guardFixture{stream: mergeStateStream, subject: subject, answers: map[string][]string{
			guardStreamInfo: {guardLeaderInfo(t, mergeStateStream, subject)},
			guardMessageGet: {guardNoMessage},
		}}
		conn := testnats.Connect(t, testnats.URL(t))
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		connection := mergeConnection{conn, js}
		if err := Open(testwait.Context(t), connection, 1); err != nil {
			t.Fatal(err)
		}
		registry := metrics.New()
		bound := &Bound{Client: connection, Unreadable: bus.RegisterUnreadableSubjects(registry), guardRequests: fixture}
		if _, _, err := bound.Get(Key(p)); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("the record before any write reads %v, want none", err)
		}
		if count, exported := guardSeries(t, registry, mergeStateStream, mergeStateWriter); !exported || count != 0 {
			t.Fatalf("before any write the series of the merge-state writer reads %d, exported %t; want it exported at 0", count, exported)
		}

		_, written, err := update(bound, p, true, func(r *Record) error {
			r.Owed = true
			return nil
		})
		if written || !errors.Is(err, bus.ErrUnreadableSubject) || bus.IsCASConflict(err) {
			t.Fatalf("a record's create over a subject the leader lists and cannot read answered written %t, %v; want bus.ErrUnreadableSubject and no conflict", written, err)
		}
		if _, _, err := bound.Get(Key(p)); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("reading the record after the refused create answered %v, want none: the create was sent over an unreadable subject", err)
		}
		if count, _ := guardSeries(t, registry, mergeStateStream, mergeStateWriter); count != 1 {
			t.Fatalf("the series of the merge-state writer reads %d, want 1", count)
		}
	})
}

type overtakenCreate struct {
	nats.KeyValue
	refused error
}

func (kv *overtakenCreate) Update(key string, value []byte, revision uint64) (uint64, error) {
	if revision != 0 {
		return kv.KeyValue.Update(key, value, revision)
	}
	if _, err := kv.Put(key, []byte(`{}`)); err != nil {
		return 0, fmt.Errorf("another writer stores %s: %w", key, err)
	}
	if err := kv.Delete(key); err != nil {
		return 0, fmt.Errorf("another writer deletes %s: %w", key, err)
	}
	written, err := kv.KeyValue.Update(key, value, revision)
	kv.refused = err
	return written, err
}

func TestARecordsCreateRefusedOverAnotherWritersCreateAndDeleteIsMadeAgain(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := Open(testwait.Context(t), mergeConnection{conn, js}, 1); err != nil {
		t.Fatal(err)
	}
	base, err := bus.OpenKeyValue(testwait.Context(t), conn, js, bus.MergeStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	raced := &overtakenCreate{KeyValue: base.Legacy()}
	bucket := KV{KV: bus.NewKeyValue(raced, base.WatchHandle(), base.Streams()), JS: js}

	_, written, err := update(bucket, testPR, true, func(r *Record) error {
		r.Base = "main"
		return nil
	})
	if !errors.Is(raced.refused, nats.ErrKeyExists) {
		t.Fatalf("the record's first create answered %v, want the server's refusal over another writer's create and delete", raced.refused)
	}
	if err != nil || !written {
		t.Fatalf("the update after the refused create answered written %t, %v; want the record written", written, err)
	}
	value, _, err := bucket.Get(Key(testPR))
	if err != nil {
		t.Fatalf("read the record after the update: %v", err)
	}
	if r, err := decode(Key(testPR), value); err != nil || r.PullRequest != testPR || r.Base != "main" {
		t.Fatalf("the bucket holds %s (%v), want %+v's record on main", value, err, testPR)
	}
}
