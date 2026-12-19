package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/pprof"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/redact/redacttest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The rig's result names every holder of the hub's memory formula (hubSizing in
// infra/gcp/clusteredhub.go) beside the server version it read them on. Run on a small fill of a
// cluster of three servers in this process, it reads the linked nats-server's version from /varz,
// and holds the idle memory, both duplicate-map fills, the Raft entries (the meta group, one stream
// group under write, one idle bucket group, and the groups /jsz listed), both subject-index fills
// with their shapes, counts, subject lengths and costs, both consumer counts, the buckets, and the
// block cache's and the backup's peaks on the larger duplicate-map stream.
func TestTheRigsResultNamesEachHolderAndItsServerVersion(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	// The three servers run in this process, so each one's heap profile is this process's.
	profiles := http.NewServeMux()
	profiles.Handle("/debug/pprof/heap", pprof.Handler("heap"))
	profileServer := httptest.NewServer(profiles)
	t.Cleanup(profileServer.Close)
	servers := make([]ServerConfig, len(cluster.Servers))
	for i, server := range cluster.Servers {
		servers[i] = ServerConfig{MonitorURL: server.MonitorURL(), ProfileURL: profileServer.URL}
	}
	cfg := Config{
		NATSURL:   cluster.URL(),
		Servers:   servers,
		Prefix:    "NATSMEM",
		Replicas:  3,
		PerID:     PerIDConfig{Count: 40, Scale: 2, MessageBytes: 256, IDBytes: 36, Window: 72 * time.Hour},
		Raft:      RaftConfig{Streams: 2, Rate: 200, For: 300 * time.Millisecond},
		Consumers: []int{3, 6},
		Buckets:   2,
		SubjectIndex: []SubjectIndexConfig{
			{Name: "intake_deliveries", Shape: IntakeDelivery, Count: 30, Length: 80, LengthFrom: "a test store"},
			{Name: "agent_topics", Shape: NotificationAgent, Count: 50},
		},
		SubjectPayloadBytes: 128,
		SampleEvery:         25 * time.Millisecond,
		Concurrency:         4,
		PublishWindow:       64,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	result, err := Run(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if t.Failed() {
			t.Logf("the result: %s", data)
		}
	}()

	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	requireKeys(t, "the result", doc, "server_version", "measured_at", "idle", "per_id", "raft", "subject_index", "consumers", "buckets", "block_cache", "backup")
	var raft map[string]json.RawMessage
	if err := json.Unmarshal(doc["raft"], &raft); err != nil {
		t.Fatal(err)
	}
	requireKeys(t, "raft", raft, "meta", "stream_under_write", "idle_bucket", "group_count", "durable_groups")
	var subjectIndex []map[string]json.RawMessage
	if err := json.Unmarshal(doc["subject_index"], &subjectIndex); err != nil {
		t.Fatal(err)
	}
	for i, entry := range subjectIndex {
		requireKeys(t, "subject_index["+strconv.Itoa(i)+"]", entry, "name", "shape", "count", "mean_subject_length", "delta_bytes", "bytes_per_entry", "distinct", "one")
	}

	if result.ServerVersion == "" || result.ServerVersion != natsserver.VERSION {
		t.Errorf("server_version %q, want the linked nats-server's %s", result.ServerVersion, natsserver.VERSION)
	}
	if result.MeasuredAt.IsZero() || result.Basis != basisHeap || len(result.Servers) != 3 {
		t.Errorf("measured_at %s, basis %q, %d servers: want a time, %q and 3", result.MeasuredAt, result.Basis, len(result.Servers), basisHeap)
	}
	if len(result.Idle.Servers) != 3 || result.Idle.VarzMem <= 0 || result.Idle.GroupCount != 1 {
		t.Errorf("idle: %d servers, /varz mem %d, %d groups: want 3 servers, above 0, and the meta group alone", len(result.Idle.Servers), result.Idle.VarzMem, result.Idle.GroupCount)
	}

	perIDCounts := []int{cfg.PerID.Count, cfg.PerID.Count * cfg.PerID.Scale}
	if len(result.PerID) != len(perIDCounts) {
		t.Fatalf("per_id holds %d fills, want %d", len(result.PerID), len(perIDCounts))
	}
	for i, fill := range result.PerID {
		if fill.Count != perIDCounts[i] || fill.MessageBytes != cfg.PerID.MessageBytes || fill.IDBytes != cfg.PerID.IDBytes || fill.Window != cfg.PerID.Window.String() || len(fill.Servers) != 3 {
			t.Errorf("per_id[%d]: %d ids of %d B on messages of %d B in a %s window, on %d servers; want %d of %d B on %d B in %s, on 3",
				i, fill.Count, fill.IDBytes, fill.MessageBytes, fill.Window, len(fill.Servers), perIDCounts[i], cfg.PerID.IDBytes, cfg.PerID.MessageBytes, cfg.PerID.Window)
		}
	}

	meta, write, bucket := result.Raft.Meta, result.Raft.StreamUnderWrite, result.Raft.IdleBucket
	if meta.GroupCount != 1 || meta.Frames != holderFrames[raftHolder] || len(meta.Servers) != 3 {
		t.Errorf("raft meta: %d groups, frames %q, %d servers; want 1, %q, 3", meta.GroupCount, meta.Frames, len(meta.Servers), holderFrames[raftHolder])
	}
	if write.Count != cfg.Raft.Streams || write.RatePerSecond != cfg.Raft.Rate || write.GroupCountAfter < 1+cfg.Raft.Streams || len(write.Servers) != 3 {
		t.Errorf("raft stream_under_write: %d groups at %g a second, %d listed after, %d servers; want %d at %g, at least %d, 3",
			write.Count, write.RatePerSecond, write.GroupCountAfter, len(write.Servers), cfg.Raft.Streams, cfg.Raft.Rate, 1+cfg.Raft.Streams)
	}
	if bucket.Count != cfg.Buckets || bucket.GroupCountAfter < 1+cfg.Buckets || len(bucket.Servers) != 3 {
		t.Errorf("raft idle_bucket: %d groups, %d listed after, %d servers; want %d, at least %d, 3", bucket.Count, bucket.GroupCountAfter, len(bucket.Servers), cfg.Buckets, 1+cfg.Buckets)
	}
	if want := 1 + max(cfg.Raft.Streams, cfg.Buckets); result.Raft.GroupCount < want || result.Raft.DurableGroups == "" {
		t.Errorf("raft: group_count %d, durable_groups %q; want at least %d, and where a durable's group is counted", result.Raft.GroupCount, result.Raft.DurableGroups, want)
	}

	if len(result.SubjectIndex) != len(cfg.SubjectIndex) {
		t.Fatalf("subject_index holds %d fills, want %d", len(result.SubjectIndex), len(cfg.SubjectIndex))
	}
	for i, fill := range cfg.SubjectIndex {
		got := result.SubjectIndex[i]
		length := fill.Length
		if length == 0 {
			length = fill.Shape.shortest()
		}
		if got.Name != fill.Name || got.Shape != string(fill.Shape) || got.Count != fill.Count || got.Distinct.Count != fill.Count || got.One.Count != fill.Count ||
			got.MeanSubjectLength != float64(length) || len(got.Example) != length || got.LengthFrom != fill.LengthFrom {
			t.Errorf("subject_index[%d]: %s of %s, %d entries (%d and %d in its fills), mean length %g, example %q from %q; want %s of %s, %d, length %d from %q",
				i, got.Name, got.Shape, got.Count, got.Distinct.Count, got.One.Count, got.MeanSubjectLength, got.Example, got.LengthFrom, fill.Name, fill.Shape, fill.Count, length, fill.LengthFrom)
		}
	}
	intake, agent := result.SubjectIndex[0], result.SubjectIndex[1]
	if intake.Shape == agent.Shape || !strings.HasPrefix(intake.Example, "envoy.intake.deliveries.github.") || !strings.HasPrefix(agent.Example, "notifications.agent.") {
		t.Errorf("subject_index shapes %q (%q) and %q (%q), want intake's delivery subject and an agent's topic", intake.Shape, intake.Example, agent.Shape, agent.Example)
	}

	if len(result.Consumers) != len(cfg.Consumers) {
		t.Fatalf("consumers holds %d counts, want %d", len(result.Consumers), len(cfg.Consumers))
	}
	for i, count := range cfg.Consumers {
		if got := result.Consumers[i]; got.Count != count || got.Replicas != cfg.Replicas || len(got.Servers) != 3 {
			t.Errorf("consumers[%d]: %d of %d copies on %d servers, want %d of %d on 3", i, got.Count, got.Replicas, len(got.Servers), count, cfg.Replicas)
		}
	}
	if result.Buckets.Count != cfg.Buckets || result.Buckets.Replicas != cfg.Replicas {
		t.Errorf("buckets: %d of %d copies, want %d of %d", result.Buckets.Count, result.Buckets.Replicas, cfg.Buckets, cfg.Replicas)
	}

	scaled := result.PerID[len(result.PerID)-1]
	for name, peak := range map[string]Peak{"block_cache": result.BlockCache, "backup": result.Backup} {
		if peak.Stream != scaled.Stream || peak.Messages != uint64(scaled.Count) || peak.Leader == "" || peak.Samples < 2 || len(peak.Servers) != 3 {
			t.Errorf("%s: %d messages of %s, leader %q, %d samples, %d servers; want %d of %s, a leader, at least 2, 3",
				name, peak.Messages, peak.Stream, peak.Leader, peak.Samples, len(peak.Servers), scaled.Count, scaled.Stream)
		}
	}
}

// A server, or whatever answers in its place, refuses the rig's read with 503 under a reason phrase
// that quotes a URL with made-up credentials, its body quoting them too. The rig's error names the
// status by its code and standard phrase (redact.StatusLine) and holds none of the phrase or the
// body. It printed the status line as the server wrote it. Captures natsmem.status-line/get.
func TestARefusedReadNamesItsStatusWithNoPhraseItWrote(t *testing.T) {
	t.Parallel()
	address := redacttest.StatusLineServer(t, http.StatusServiceUnavailable, "", redacttest.Words) + "/varz"
	r := &rig{client: &http.Client{Timeout: time.Minute}}
	_, err := r.get(t.Context(), address)
	if err == nil {
		t.Fatal("get answered the 503's body, want its refusal")
	}
	redacttest.RequireNone(t, "natsmem.status-line/get", err.Error())
	if want := "GET " + address + ": 503 Service Unavailable"; err.Error() != want {
		t.Errorf("get = %q, want %q: the 503 named by its code and standard phrase", err, want)
	}
}

// requireKeys fails t for each of keys that the JSON object named what does not hold.
func requireKeys(t *testing.T, what string, object map[string]json.RawMessage, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, ok := object[key]; !ok {
			t.Errorf("%s names no %s", what, key)
		}
	}
}
