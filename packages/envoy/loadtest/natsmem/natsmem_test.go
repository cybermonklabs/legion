<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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

// requireKeys fails t for each of keys that the JSON object named what does not hold.
func requireKeys(t *testing.T, what string, object map[string]json.RawMessage, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, ok := object[key]; !ok {
			t.Errorf("%s names no %s", what, key)
		}
	}
}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/pprof"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/pprof/profile"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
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
	servers := make([]ServerConfig, len(cluster.Servers))
	for i, server := range cluster.Servers {
		profileServer := httptest.NewServer(profiles)
		t.Cleanup(profileServer.Close)
		servers[i] = ServerConfig{MonitorURL: server.MonitorURL(), ProfileURL: profileServer.URL}
	}
	receipt := filepath.Join(t.TempDir(), "backup-calls")
	parsed, _, err := parseFlags([]string{"--", os.Args[0], "-test.run=^TestNatsmemHelperBackup$", "--", cluster.URL(), receipt, "3", "example-bucket", "example-prefix"}, io.Discard)
	if err != nil {
		t.Fatal(err)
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
		BackupCmd:           parsed.BackupCmd,
		Settle:              25 * time.Millisecond,
		ForcedSampleEvery:   25 * time.Millisecond,
		QuiesceTimeout:      30 * time.Second,
		NullFor:             50 * time.Millisecond,
		// This plumbing test profiles all three servers and the test runner in one heap.
		// The deterministic endpoint tests below hold the real gate to small tolerances.
		EpsilonBytes:       128 << 20,
		ResidualBytes:      128 << 20,
		RaftToleranceBytes: 128 << 20,
		PhaseFile:          filepath.Join(t.TempDir(), "phases"),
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
	for _, forbidden := range []string{os.Args[0], "example-bucket", "example-prefix", "example-stdout", receipt, cfg.Prefix} {
		if bytes.Contains(data, []byte(forbidden)) {
			t.Errorf("public result contains private backup input %q", forbidden)
		}
	}
	for _, row := range topology.Declared() {
		if row.Bucket != nil && bytes.Contains(data, []byte(row.Bucket.Bucket)) {
			t.Errorf("public result contains a bucket name")
		}
	}
	calls, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(calls), "\n"); got != 1+len(result.Backup.Runs) {
		t.Errorf("backup calls %d, want one preflight plus %d measured runs", got, len(result.Backup.Runs))
	}
	if !strings.HasPrefix(string(calls), "0\n") {
		t.Errorf("preflight did not run on empty stores: %q", calls)
	}
	if result.Preflight.ExitCode != 0 || result.Preflight.Before.Messages != 0 || result.Preflight.Before != result.Preflight.After || result.NullWindow.Samples < 2 || result.Controls.QuiesceTimeout == "" {
		t.Errorf("missing command, null-window or quiescence controls: %+v", result)
	}
	for _, cost := range []Cost{result.Buckets.Cost, result.Raft.StreamUnderWrite.Cost, result.PerID[0].Cost, result.PerID[1].Cost, result.Consumers[0].Cost, result.SubjectIndex[0].Distinct} {
		if len(cost.Baseline.Before) != 3 || len(cost.Baseline.AfterDelete) != 3 {
			t.Errorf("missing before or negative-control residuals: %+v", cost.Baseline)
		}
	}
	phases, err := os.ReadFile(cfg.PhaseFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"buckets-start", "buckets-end", "backup-unforced-start", "backup-unforced-end"} {
		if !strings.Contains(string(phases), " "+marker+"\n") {
			t.Errorf("missing phase %s", marker)
		}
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
	requireKeys(t, "the result", doc, "mode", "rig_revision", "gates", "server_version", "measured_at", "idle", "per_id", "raft", "subject_index", "consumers", "buckets", "block_cache", "backup", "null_window", "backup_preflight", "controls")
	if result.Mode != "holders" || !result.Gates.Passed || len(result.Gates.Servers) != 3 || result.Gates.ProfileBinding == "" {
		t.Errorf("gate readings: mode %q, %+v; want holders and three matched 2.15.3 slots", result.Mode, result.Gates)
	}
	for i, fill := range result.PerID {
		if !fill.StreamGate.Passed || fill.StreamGate.Replicas != 3 || len(fill.StreamGate.Servers) != 3 {
			t.Errorf("per_id[%d] stream gate %+v, want three replicas read back on the three servers", i, fill.StreamGate)
		}
	}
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
	for _, run := range result.Backup.Runs {
		if run.Command == nil || run.Command.ExitCode != 0 || run.Command.Before != run.Command.After || run.Samples < 2 {
			t.Errorf("backup run lacks successful command/state/sample evidence: %+v", run)
		}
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

// TestNatsmemHelperBackup is selected by an anchored -test.run in a child, never by an inherited
// environment marker. Without the explicit -- arguments a normal package run does nothing here.
func TestNatsmemHelperBackup(t *testing.T) {
	t.Parallel()
	separator := slices.Index(os.Args, "--")
	if separator < 0 {
		return
	}
	args := os.Args[separator+1:]
	if len(args) < 5 {
		t.Fatal("backup helper requires server, receipt, replicas and two private sentinels")
	}
	replicas, err := strconv.Atoi(args[2])
	if err != nil {
		t.Fatal(err)
	}
	nc := testnats.Connect(t, args[0], nats.Name("natsmem-helper-backup"))
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	var messages uint64
	for _, row := range topology.Declared() {
		if !row.BackedUp {
			continue
		}
		info, err := js.StreamInfo(row.Name(), nats.Context(t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		want := row.Config()
		if info.Config.Replicas != replicas || info.Config.MaxBytes != -1 || !slices.Equal(info.Config.Subjects, want.Subjects) {
			t.Fatalf("backup helper found a store outside its declared configuration")
		}
		if row.Name() == topology.Stream {
			if info.Config.Metadata[topology.StreamIDMetadataKey] == "" {
				t.Fatal("notification stream has no identity")
			}
			messages = info.State.Msgs
		} else if info.State.Msgs != 0 {
			t.Fatal("another backed-up store is not empty")
		}
	}
	file, err := os.OpenFile(args[1], os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := fmt.Fprintf(file, "%d\n", messages)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(os.Stdout, "example-stdout", args[3], args[4])
	if len(args) > 5 && args[5] == "fail" {
		fmt.Fprint(os.Stderr, strings.Repeat("example-stderr", 1000))
		os.Exit(17)
	}
}

func TestWriteBackupUserUsesExactlyTheBackupGrant(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"-write-backup-user", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	seedPath, authPath := filepath.Join(dir, "backup.seed"), filepath.Join(dir, "auth.conf")
	stat, err := os.Stat(seedPath)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Mode().Perm() != 0o600 {
		t.Fatalf("seed mode %o, want 600", stat.Mode().Perm())
	}
	seed, err := os.ReadFile(seedPath)
	if err != nil {
		t.Fatal(err)
	}
	key, err := nkeys.FromSeed(bytes.TrimSpace(seed))
	if err != nil {
		t.Fatal("generated seed is not an NKey")
	}
	defer key.Wipe()
	public, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	auth, err := os.ReadFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(auth, bytes.TrimSpace(seed)) || stdout.Len() != 0 {
		t.Fatal("seed or credential output escaped")
	}
	options, err := natsserver.ProcessConfigFile(authPath)
	if err != nil {
		t.Fatal(err)
	}
	grant := natsgrant.Backup()
	found := false
	for _, user := range options.Nkeys {
		if user.Nkey != public {
			continue
		}
		found = true
		if user.Permissions == nil || user.Permissions.Publish == nil || user.Permissions.Subscribe == nil ||
			!slices.Equal(user.Permissions.Publish.Allow, grant.Publish) || !slices.Equal(user.Permissions.Subscribe.Allow, grant.Subscribe) ||
			len(user.Permissions.Publish.Deny) != 0 || len(user.Permissions.Subscribe.Deny) != 0 {
			t.Fatalf("generated backup user does not hold exactly natsgrant.Backup()")
		}
	}
	if !found {
		t.Fatal("authorization has no generated backup user")
	}
	_, url := testnats.StartConfig(t, "jetstream {}\n"+string(auth), []string{"-js"}, true)
	admin := testnats.Connect(t, url)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range topology.Declared() {
		if !row.BackedUp {
			continue
		}
		config := row.Config()
		config.MaxBytes, config.Replicas = -1, 1
		if _, err := js.AddStream(&config, nats.Context(t.Context())); err != nil {
			t.Fatal(err)
		}
	}
	option, err := nats.NkeyOptionFromSeed(seedPath)
	if err != nil {
		t.Fatal(err)
	}
	refusals := make(chan error, 4)
	backup := testnats.Connect(t, url, option, nats.CustomInboxPrefix(natsgrant.BackupInbox),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { refusals <- err }))
	backupJS, err := backup.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backupJS.AccountInfo(nats.Context(t.Context())); err != nil {
		t.Fatal(err)
	}
	for _, row := range topology.Declared() {
		if row.BackedUp {
			if _, err := backupJS.StreamInfo(row.Name(), nats.Context(t.Context())); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Prove the snapshot permission on a real empty stream, using only the backup inbox.
	chunks, err := backup.SubscribeSync(natsgrant.BackupInbox + ".chunks")
	if err != nil {
		t.Fatal(err)
	}
	request, err := json.Marshal(map[string]any{"deliver_subject": chunks.Subject, "no_consumers": true})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := backup.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.SNAPSHOT."+topology.Stream, request)
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Error != nil {
		t.Fatalf("snapshot refused: %s (%v)", reply.Data, err)
	}
	for {
		chunk, err := chunks.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		if len(chunk.Data) == 0 {
			break
		}
		if chunk.Reply != "" {
			if err := backup.Publish(chunk.Reply, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := backup.Publish("not.a.backup.subject", nil); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "backup publish refusal", refusals); !errors.Is(err, nats.ErrPermissionViolation) {
		t.Fatalf("non-backup publish: %v", err)
	}
	if _, err := backup.SubscribeSync("not.a.backup.subject"); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "backup subscription refusal", refusals); !errors.Is(err, nats.ErrPermissionViolation) {
		t.Fatalf("non-backup subscribe: %v", err)
	}
}

func TestReadParsesTheRealHeapMemStatsTrailer(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.Handle("/debug/pprof/heap", pprof.Handler("heap"))
	mux.HandleFunc("/varz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"mem":123}`) })
	server := httptest.NewServer(mux)
	defer server.Close()
	r := &rig{heap: true, client: server.Client(), cfg: Config{Servers: []ServerConfig{{MonitorURL: server.URL, ProfileURL: server.URL}}}}
	readings, err := r.read(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	got := readings[0]
	if got.NumGC == 0 || got.TotalAlloc == 0 || got.HeapAlloc == 0 || got.NextGC == 0 || got.VarzMem != 123 {
		t.Fatalf("missing real runtime counters: %+v", got)
	}
	for _, text := range []string{"no trailer", "# runtime.MemStats\n# NumGC = 0\n", "# runtime.MemStats\n# NumGC = broken\n"} {
		if err := parseMemStats([]byte(text), &Reading{}); err == nil {
			t.Fatalf("accepted incomplete trailer %q", text)
		}
	}
	if !staleProfile(Reading{Heap: 1024, NumGC: 2, TotalAlloc: 100}, Reading{NumGC: 2, TotalAlloc: 356}) ||
		staleProfile(Reading{Heap: 1024, NumGC: 2, TotalAlloc: 100}, Reading{NumGC: 3, TotalAlloc: 356}) ||
		staleProfile(Reading{Heap: 1024, NumGC: 2, TotalAlloc: 100}, Reading{NumGC: 2, TotalAlloc: 355}) {
		t.Fatal("stale-profile detection did not apply the 25% and unchanged-NumGC conditions")
	}
}

// testHeap writes a real protobuf profile with one live-heap sample and an optional Raft frame.
func testHeap(w io.Writer, heap, raft int64) error {
	p := &profile.Profile{
		SampleType: []*profile.ValueType{{Type: "inuse_space", Unit: "bytes"}},
		PeriodType: &profile.ValueType{Type: "space", Unit: "bytes"}, Period: 1,
	}
	if heap > raft {
		p.Sample = append(p.Sample, &profile.Sample{Value: []int64{heap - raft}})
	}
	if raft > 0 {
		fn := &profile.Function{ID: 1, Name: holderFrames[raftHolder] + ".run"}
		loc := &profile.Location{ID: 1, Line: []profile.Line{{Function: fn}}}
		p.Function, p.Location = []*profile.Function{fn}, []*profile.Location{loc}
		p.Sample = append(p.Sample, &profile.Sample{Value: []int64{raft}, Location: []*profile.Location{loc}})
	}
	return p.Write(w)
}

func TestStalePeakAutomaticallyRunsForcedGCSampling(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	nc := testnats.Connect(t, url)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "PEAK", Subjects: []string{"peak"}})
	if err != nil {
		t.Fatal(err)
	}
	info, err := stream.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	serverName := "measured"
	if info.Cluster != nil && info.Cluster.Leader != "" {
		serverName = info.Cluster.Leader
	}
	var mu sync.Mutex
	active, numGC := 0, uint64(1)
	sampled := []chan struct{}{make(chan struct{}), make(chan struct{})}
	var once [2]sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch req.URL.Path {
		case "/varz":
			mem := 1000
			if active == 1 {
				mem = 1100
			}
			if active == 2 {
				mem = 9000
			}
			fmt.Fprintf(w, `{"server_name":%q,"version":"test","mem":%d}`, serverName, mem)
		case "/jsz":
			fmt.Fprint(w, `{"streams":1,"account_details":[{"stream_detail":[{"name":"PEAK"}]}]}`)
		case "/debug/pprof/heap":
			heap := int64(1024)
			if active == 2 {
				heap = 4096
			}
			if req.URL.Query().Get("gc") == "1" {
				numGC++
			}
			if req.URL.Query().Get("debug") == "1" {
				total, allocated := 1000+active*4096, 1024+active*5000
				fmt.Fprintf(w, "# runtime.MemStats\n# NumGC = %d\n# TotalAlloc = %d\n# HeapAlloc = %d\n# NextGC = 65536\n", numGC, total, allocated)
				if active > 0 {
					once[active-1].Do(func() { close(sampled[active-1]) })
				}
			} else if err := testHeap(w, heap, 0); err != nil {
				t.Error(err)
			}
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()
	r := &rig{
		cfg:   Config{Servers: []ServerConfig{{MonitorURL: server.URL, ProfileURL: server.URL}}, Replicas: 1, SampleEvery: time.Millisecond, ForcedSampleEvery: 2 * time.Millisecond, Settle: time.Millisecond, QuiesceTimeout: time.Second, EpsilonBytes: 1, ResidualBytes: 1, RaftToleranceBytes: 1},
		names: []string{serverName}, heap: true, client: server.Client(), nc: nc, js: js, made: map[string]bool{"PEAK": true},
	}
	calls := 0
	peak, err := r.peakDuring(testwait.Context(t), "PEAK", "backup", func(*jetstream.StreamInfo) error {
		mu.Lock()
		calls++
		active = calls
		mu.Unlock()
		testwait.Receive(t, "a sample during the operation", sampled[calls-1])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || !peak.ProfileStale || !peak.ForcedGCUsed || peak.PrimaryBasis != "leader_forced_gc_heap" || len(peak.Runs) != 2 {
		t.Fatalf("stale profile did not trigger the auditable second run: %+v", peak)
	}
	if peak.Bytes != 3072 || peak.VarzMemBytes != 100 || peak.HeapAllocBytes != 5000 {
		t.Fatalf("peak mixed the two runs: bytes %d, unforced RSS %d, unforced HeapAlloc %d", peak.Bytes, peak.VarzMemBytes, peak.HeapAllocBytes)
	}
	if !peak.Runs[0].ProfileStale || peak.Runs[0].ForcedGC || !peak.Runs[1].ForcedGC || peak.Runs[1].Samples < 2 {
		t.Fatalf("wrong sampling summaries: %+v", peak.Runs)
	}
}

func TestQuiescenceRefusesResidualStreamsGroupsAndHeap(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"stream", "consumer", "raft", "heap", "draining"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			heapReads := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch req.URL.Path {
				case "/varz":
					fmt.Fprint(w, `{"mem":1024}`)
				case "/jsz":
					switch kind {
					case "stream":
						fmt.Fprint(w, `{"streams":1,"account_details":[{"stream_detail":[{"name":"residual"}]}]}`)
					case "consumer":
						fmt.Fprint(w, `{"streams":1,"account_details":[{"stream_detail":[{"name":"EXPECTED","consumer_raft_groups":[{"raft_group":"leftover"}]}]}]}`)
					default:
						fmt.Fprint(w, `{"streams":0}`)
					}
				case "/debug/pprof/heap":
					if req.URL.Query().Get("debug") == "1" {
						fmt.Fprint(w, "# runtime.MemStats\n# NumGC = 1\n# TotalAlloc = 4096\n# HeapAlloc = 1024\n# NextGC = 8192\n")
						return
					}
					if req.URL.Query().Get("gc") != "1" {
						t.Error("quiescence sampled without gc=1")
					}
					heapReads++
					heap, raft := int64(1024), int64(0)
					switch kind {
					case "heap":
						heap = 2048
					case "raft":
						raft = 512
					case "draining":
						heap += int64(10000 - heapReads*10)
					}
					if err := testHeap(w, heap, raft); err != nil {
						t.Error(err)
					}
				}
			}))
			defer server.Close()
			r := &rig{
				cfg:   Config{Servers: []ServerConfig{{MonitorURL: server.URL, ProfileURL: server.URL}}, Replicas: 1, Settle: time.Millisecond, QuiesceTimeout: 50 * time.Millisecond, EpsilonBytes: 1, ResidualBytes: 16, RaftToleranceBytes: 16},
				names: []string{"measured"}, heap: true, client: server.Client(), idleRead: []Reading{{Heap: 1024}},
			}
			var expected []string
			if kind == "consumer" {
				expected = []string{"EXPECTED"}
			}
			_, err := r.quiesce(t.Context(), expected, nil)
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "last") {
				t.Fatalf("accepted %s or lost last readings: %v", kind, err)
			}
		})
	}
}

func TestQuiescencePassesOnlyAfterTheCensusAndFramesClear(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	dirty := true
	observed := make(chan struct{})
	var once sync.Once
	var forcedAt []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch req.URL.Path {
		case "/varz":
			fmt.Fprint(w, `{"mem":1024}`)
		case "/jsz":
			if dirty {
				once.Do(func() { close(observed) })
				fmt.Fprint(w, `{"streams":1,"account_details":[{"stream_detail":[{"name":"residual","consumer_raft_groups":[{"raft_group":"old-consumer"}]}]}]}`)
			} else {
				fmt.Fprint(w, `{"streams":0}`)
			}
		case "/debug/pprof/heap":
			if req.URL.Query().Get("debug") == "1" {
				fmt.Fprint(w, "# runtime.MemStats\n# NumGC = 1\n# TotalAlloc = 4096\n# HeapAlloc = 1024\n# NextGC = 8192\n")
				return
			}
			if req.URL.Query().Get("gc") != "1" {
				t.Error("quiescence did not force GC")
			}
			forcedAt = append(forcedAt, time.Now())
			heap, raft := int64(1024), int64(0)
			if dirty {
				heap, raft = 4096, 512
			}
			if err := testHeap(w, heap, raft); err != nil {
				t.Error(err)
			}
		}
	}))
	defer server.Close()
	r := &rig{
		cfg:   Config{Servers: []ServerConfig{{MonitorURL: server.URL, ProfileURL: server.URL}}, Replicas: 1, Settle: 5 * time.Millisecond, QuiesceTimeout: time.Second, EpsilonBytes: 1, ResidualBytes: 16, RaftToleranceBytes: 16},
		names: []string{"measured"}, heap: true, client: server.Client(), idleRead: []Reading{{Heap: 1024}},
	}
	done := make(chan error, 1)
	go func() { _, err := r.quiesce(t.Context(), nil, nil); done <- err }()
	testwait.Receive(t, "the dirty census", observed)
	select {
	case err := <-done:
		t.Fatalf("gate finished with residual stores: %v", err)
	default:
	}
	mu.Lock()
	dirty = false
	mu.Unlock()
	if err := testwait.Receive(t, "the cleared quiescence gate", done); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(forcedAt) < 2 || forcedAt[len(forcedAt)-1].Sub(forcedAt[len(forcedAt)-2]) < r.cfg.Settle {
		t.Fatalf("quiet reads were not at least settle apart: %v", forcedAt)
	}
}

func TestBackupPreflightFailsWithoutAResultOrLongFill(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	url := cluster.URL()
	var monitors, profiles []string
	for _, server := range cluster.Servers {
		mux := http.NewServeMux()
		mux.Handle("/debug/pprof/heap", pprof.Handler("heap"))
		profile := httptest.NewServer(mux)
		t.Cleanup(profile.Close)
		monitors = append(monitors, server.MonitorURL())
		profiles = append(profiles, profile.URL)
	}
	receipt := filepath.Join(t.TempDir(), "backup-calls")
	var stdout, stderr bytes.Buffer
	code := run(testwait.Context(t), []string{
		"-nats", url, "-monitor", strings.Join(monitors, ","), "-profile", strings.Join(profiles, ","), "-replicas", "3",
		"-per-id-count", "1", "-message-bytes", "128", "-raft-rate", "1",
		"-consumers", "1", "-buckets", "1", "-subject-counts", "1",
		"-settle", "1ms", "-quiesce-timeout", "5s", "-epsilon-bytes", "134217728",
		"--", os.Args[0], "-test.run=^TestNatsmemHelperBackup$", "--", url, receipt, "3", "example-bucket", "example-prefix", "fail",
	}, &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "exit code 17") || stderr.Len() > 5000 {
		t.Fatalf("failed command leaked a result or lost bounded diagnostics: exit %d, stdout %d bytes, stderr %s", code, stdout.Len(), &stderr)
	}
	calls, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if string(calls) != "0\n" {
		t.Fatalf("backup did not fail before the long fill: %q", calls)
	}
	js, err := testnats.Connect(t, url).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for name := range js.StreamNames(nats.Context(testwait.Context(t))) {
		t.Errorf("failed run left stream %s", name)
	}
}

func TestPublishAllCancellationStopsPendingAndRetryAcknowledgements(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"pending", "retry"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			js, err := jetstream.New(testnats.Connect(t, url), testnats.RequestTimeout(t))
			if err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
				Name: "PUBLISH", Subjects: []string{"write"}, NoAck: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			relay := testnats.StartUnansweredRelayOn(t, url, "write")
			redirected := 0
			if stage == "retry" {
				// Exhaust nats.go's no-responder retries so the rig retries synchronously.
				redirected = jetstream.DefaultPubRetryAttempts + 1
				relay.Misdirect(0, redirected, "unbound")
			}
			r := &rig{cfg: Config{PublishWindow: 1}, nc: testnats.Connect(t, relay.URL()), js: js}
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- r.publishAll(runCtx, 1, func(int) (*nats.Msg, []jetstream.PublishOpt) {
					return &nats.Msg{
						Subject: "write",
						Data:    payloadBytes(128, 0),
						Header:  nats.Header{jetstream.MsgIDHeader: []string{messageID(1, 36)}},
					}, nil
				})
			}()
			// This is a real stored publish whose ACK will never arrive, not a slow server.
			// In the retry row, only the rig's synchronous retry can reach this stream.
			testwait.Until(t, "the publish stored without an acknowledgement", func() (uint64, bool) {
				info, err := stream.Info(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return info.State.Msgs, info.State.Msgs == 1
			})
			cancel()
			if err := testwait.Receive(t, "the cancelled fill's shutdown", done); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled fill returned %v, want cancellation rather than a successful fill", err)
			}
			if got := relay.Sent(); got != redirected+1 {
				t.Errorf("sent %d publishes, want %d before cancellation", got, redirected+1)
			}
			if err := r.expectStored(ctx, "PUBLISH", 1, 1); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPublishAllTransientRetryKeepsStoreRefusals(t *testing.T) {
	t.Parallel()
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("full=%t", full), func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			js, err := jetstream.New(testnats.Connect(t, url), testnats.RequestTimeout(t))
			if err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
				Name: "PUBLISH", Subjects: []string{"write"}, MaxMsgs: 1, Discard: jetstream.DiscardNew,
			})
			if err != nil {
				t.Fatal(err)
			}
			want := payloadBytes(128, 1)
			if full {
				want = payloadBytes(128, 0)
				if _, err := js.Publish(ctx, "write", want); err != nil {
					t.Fatal(err)
				}
			}
			relay := testnats.StartUnansweredRelayOn(t, url, "write")
			redirected := jetstream.DefaultPubRetryAttempts + 1
			relay.Misdirect(0, redirected, "unbound")
			r := &rig{cfg: Config{PublishWindow: 1}, nc: testnats.Connect(t, relay.URL()), js: js}
			err = r.publishAll(ctx, 1, func(int) (*nats.Msg, []jetstream.PublishOpt) {
				return &nats.Msg{
					Subject: "write",
					Data:    payloadBytes(128, 1),
					Header:  nats.Header{jetstream.MsgIDHeader: []string{messageID(1, 36)}},
				}, nil
			})
			if full {
				var refusal *jetstream.APIError
				if !errors.As(err, &refusal) || !strings.Contains(refusal.Description, "maximum messages exceeded") {
					t.Fatalf("full stream returned %v, want its store refusal", err)
				}
			} else if err != nil {
				t.Fatalf("transient publish failure was not retried: %v", err)
			}
			if got := relay.Sent(); got != redirected+1 {
				t.Errorf("sent %d publishes, want %d: a store refusal must end the retry", got, redirected+1)
			}
			if err := r.expectStored(ctx, "PUBLISH", 1, 1); err != nil {
				t.Fatal(err)
			}
			stored, err := stream.GetMsg(ctx, 1)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(stored.Data, want) {
				t.Fatal("the fill replaced the stored message or failed to store its successful retry")
			}
		})
	}
}

func TestPaceWindowEndDrainsIssuedPublishes(t *testing.T) {
	t.Parallel()
	for _, full := range []bool{false, true} {
		t.Run(fmt.Sprintf("full=%t", full), func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			js, err := jetstream.New(testnats.Connect(t, url), testnats.RequestTimeout(t))
			if err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			config := jetstream.StreamConfig{Name: "PACE", Subjects: []string{"pace"}}
			if full {
				config.MaxMsgs, config.Discard = 1, jetstream.DiscardNew
			}
			if _, err := js.CreateStream(ctx, config); err != nil {
				t.Fatal(err)
			}
			if full {
				if _, err := js.Publish(ctx, "pace", payloadBytes(128, 0)); err != nil {
					t.Fatal(err)
				}
			}
			relay := testnats.StartUnansweredRelayOn(t, url, "pace")
			release := make(chan struct{})
			unhold := sync.OnceFunc(func() { close(release) })
			t.Cleanup(unhold)
			relay.HoldNext(release)
			r := &rig{
				cfg: Config{PublishWindow: 1, Raft: RaftConfig{Rate: 100}},
				nc:  testnats.Connect(t, relay.URL()),
			}
			writing, stop := context.WithCancel(ctx)
			defer stop()
			done := make(chan error, 1)
			go func() { done <- r.pace(ctx, writing, "pace", 128) }()
			testwait.Until(t, "the pacing publish held before its ACK", func() (int, bool) {
				sent := relay.Sent()
				return sent, sent > 0
			})
			stop()
			unhold()
			err = testwait.Receive(t, "the pacing window's drain", done)
			if full {
				var refusal *jetstream.APIError
				if !errors.As(err, &refusal) || !strings.Contains(refusal.Description, "maximum messages exceeded") {
					t.Fatalf("window end hid its issued publish's store refusal: %v", err)
				}
			} else if err != nil {
				t.Fatalf("ordinary pacing window end failed: %v", err)
			}
		})
	}
}

func TestPayloadsAreDeterministicAndIncompressible(t *testing.T) {
	t.Parallel()
	if !bytes.Equal(payloadBytes(4096, 7), payloadBytes(4096, 7)) || bytes.Equal(payloadBytes(4096, 7), payloadBytes(4096, 8)) {
		t.Fatal("payloads are not deterministic and distinct")
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	for i := range 32 {
		if _, err := writer.Write(payloadBytes(4096, i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if compressed.Len() < 32*4096*9/10 {
		t.Fatalf("payload compressed to %d of %d bytes", compressed.Len(), 32*4096)
	}
}

func TestNullWindowRefusesSamplerNoise(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	reads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch req.URL.Path {
		case "/jsz":
			fmt.Fprint(w, `{"streams":0}`)
		case "/varz":
			reads++
			mem := 1000
			if reads >= 4 {
				mem = 2000
			}
			fmt.Fprintf(w, `{"mem":%d}`, mem)
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()
	r := &rig{
		cfg:   Config{Servers: []ServerConfig{{MonitorURL: server.URL}}, Replicas: 1, SampleEvery: time.Millisecond, ForcedSampleEvery: time.Millisecond, Settle: time.Millisecond, QuiesceTimeout: time.Second, EpsilonBytes: 1, ResidualBytes: 1, RaftToleranceBytes: 1, NullFor: 5 * time.Millisecond},
		names: []string{"measured"}, client: server.Client(), idleRead: []Reading{{VarzMem: 1000}},
	}
	var result Result
	if err := r.nullWindow(t.Context(), &result); err == nil || !strings.Contains(err.Error(), "sampler noise") {
		t.Fatalf("accepted noisy null window: %v", err)
	}
}

func TestQuiescenceAllowsOnlyTheExpectedStreamsOwnGroup(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	raft := int64(80)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch req.URL.Path {
		case "/jsz":
			fmt.Fprint(w, `{"streams":1,"meta_cluster":{},"account_details":[{"stream_detail":[{"name":"EXPECTED","stream_raft_group":"stream-group"}]}]}`)
		case "/varz":
			fmt.Fprint(w, `{"mem":1024}`)
		case "/debug/pprof/heap":
			if req.URL.Query().Get("debug") == "1" {
				fmt.Fprint(w, "# runtime.MemStats\n# NumGC = 1\n# TotalAlloc = 4096\n# HeapAlloc = 1024\n# NextGC = 8192\n")
			} else if err := testHeap(w, 1024, raft); err != nil {
				t.Error(err)
			}
		}
	}))
	defer server.Close()
	r := &rig{
		cfg:   Config{Servers: []ServerConfig{{MonitorURL: server.URL, ProfileURL: server.URL}}, Replicas: 3, Settle: time.Millisecond, QuiesceTimeout: time.Second, EpsilonBytes: 1, ResidualBytes: 16, RaftToleranceBytes: 1},
		names: []string{"measured"}, heap: true, client: server.Client(), idleRead: []Reading{{Heap: 1024, Raft: 16}}, idleGroups: 1, groupBytes: []int64{64},
	}
	if _, err := r.quiesce(t.Context(), []string{"EXPECTED"}, nil); err != nil {
		t.Fatal(err)
	}
	r.cfg.QuiesceTimeout = 50 * time.Millisecond
	mu.Lock()
	raft = 160
	mu.Unlock()
	if _, err := r.quiesce(t.Context(), []string{"EXPECTED"}, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("accepted more than the new stream's group: %v", err)
	}
}

func TestFlagsRequireARealBackupCommand(t *testing.T) {
	t.Parallel()
	args := []string{
		"-nats", "nats://n1.internal.example:4222,nats://n2.internal.example:4222,nats://n3.internal.example:4222",
		"-monitor", "http://n1.internal.example:8222,http://n2.internal.example:8222,http://n3.internal.example:8222",
		"-profile", "http://n1.internal.example:6060,http://n2.internal.example:6060,http://n3.internal.example:6060",
		"-per-id-count", "1", "-message-bytes", "128", "-raft-rate", "1", "-subject-counts", "1",
	}
	cfg, _, err := parseFlags(args, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg.defaults()
	if err := cfg.validate(); err == nil || !strings.Contains(err.Error(), "backup command") {
		t.Fatalf("accepted no real backup command: %v", err)
	}
	argv := []string{"envoy-infra", "store", "backup", "--dest", "example-bucket", "--prefix", "example-prefix"}
	cfg, _, err = parseFlags(append(args, append([]string{"--"}, argv...)...), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg.defaults()
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.BackupCmd, argv) || cfg.ForcedSampleEvery != 10*time.Second || cfg.QuiesceTimeout != 5*time.Minute {
		t.Fatalf("backup argv or default controls were not preserved")
	}
}

// With -reset-file, the retention a delete leaves above idle is recorded rather than refused: the
// rig closes its connection, requests fresh servers, waits for each acknowledgement and for a meta
// leader, connects again, identifies the servers again and requires idle before the next step.
// Without it the same retention fails the negative control. No result names the reset file.
func TestResetFileRestartsBetweenStepsAndVerifiesIdle(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	var mu sync.Mutex
	retained, leaderless := true, false
	var events []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch req.URL.Path {
		case "/varz":
			events = append(events, "varz")
			fmt.Fprint(w, `{"server_name":"measured","version":"2.15.3","mem":1024}`)
		case "/jsz":
			switch {
			case req.URL.RawQuery != "":
				events = append(events, "census")
			case leaderless:
				leaderless = false
				events = append(events, "leaderless")
				fmt.Fprint(w, `{"streams":0,"meta_cluster":{}}`)
				return
			default:
				events = append(events, "ready")
			}
			fmt.Fprint(w, `{"streams":0,"meta_cluster":{"leader":"measured"}}`)
		case "/debug/pprof/heap":
			if req.URL.Query().Get("debug") == "1" {
				fmt.Fprint(w, "# runtime.MemStats\n# NumGC = 1\n# TotalAlloc = 4096\n# HeapAlloc = 1024\n# NextGC = 8192\n")
				return
			}
			heap, raft := int64(1024), int64(0)
			if retained {
				heap, raft = 4096, 512
			} else {
				events = append(events, "fresh-gc")
			}
			if err := testHeap(w, heap, raft); err != nil {
				t.Error(err)
			}
		default:
			http.NotFound(w, req)
		}
	}))
	defer server.Close()
	resetFile := filepath.Join(t.TempDir(), "reset")
	servers := []ServerConfig{{MonitorURL: server.URL, ProfileURL: server.URL}}
	r := &rig{
		cfg:   Config{NATSURL: url, Servers: servers, Replicas: 1, Concurrency: 1, Settle: time.Millisecond, QuiesceTimeout: 30 * time.Second, EpsilonBytes: 1, ResidualBytes: 16, RaftToleranceBytes: 16, ResetFile: resetFile},
		names: []string{"measured"}, version: requiredServerVersion, heap: true, client: server.Client(), made: map[string]bool{},
		idleRead: []Reading{{Heap: 1024}}, idleGroups: 1,
	}
	if err := r.connect(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.nc.Close() })
	ctx := testwait.Context(t)
	if err := r.createStream(ctx, jetstream.StreamConfig{Name: "RESET", Subjects: []string{"reset"}}); err != nil {
		t.Fatal(err)
	}

	// The responder stands in for the process that runs the servers: on each new request it
	// restarts them, which here brings the readings back to idle with no meta leader at first,
	// and acknowledges the request's number for server 0.
	conns := make(chan *nats.Conn, 1)
	responded := make(chan string, 2)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		handled := ""
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			data, err := os.ReadFile(resetFile + ".req")
			seq := strings.TrimSpace(string(data))
			if err != nil || seq == handled {
				continue
			}
			handled = seq
			var old *nats.Conn
			select {
			case old = <-conns:
			case <-stop:
				return
			}
			mu.Lock()
			retained, leaderless = false, true
			events = append(events, "ack "+seq)
			mu.Unlock()
			if err := writeAtomic(resetFile+".ack.0", []byte(seq+"\n")); err != nil {
				t.Error(err)
			}
			responded <- fmt.Sprintf("%s closed=%t", seq, old.IsClosed())
		}
	}()

	var costs []Cost
	for step := 1; step <= 2; step++ {
		seq := strconv.Itoa(step)
		mu.Lock()
		retained = true
		mu.Unlock()
		old := r.nc
		conns <- old
		var streams []string
		if step == 1 {
			streams = []string{"RESET"}
		}
		var cost Cost
		if err := r.deleteAndQuiesce(ctx, streams, &cost); err != nil {
			t.Fatalf("step %d: %v", step, err)
		}
		if got := testwait.Receive(t, "reset "+seq+"'s acknowledgement", responded); got != seq+" closed=true" {
			t.Fatalf("reset %s: the responder saw %q, want the rig's connection closed before its request", seq, got)
		}
		if !old.IsClosed() || r.nc == old || !r.nc.IsConnected() {
			t.Fatalf("reset %s did not replace the closed connection with a connected one", seq)
		}
		if request, err := os.ReadFile(resetFile + ".req"); err != nil || string(request) != seq+"\n" {
			t.Fatalf("reset request %q (%v), want %q", request, err, seq+"\n")
		}
		retention, fresh := cost.Baseline.AfterDelete, cost.Baseline.AfterReset
		if len(retention) != 1 || retention[0].Bytes != 3072 || retention[0].RaftBytes != 512 ||
			len(fresh) != 1 || fresh[0].Bytes != 0 || fresh[0].RaftBytes != 0 {
			t.Fatalf("reset %s: retention %+v and fresh reading %+v, want 3072 B and 512 B retained, then idle", seq, retention, fresh)
		}
		mu.Lock()
		at := slices.Index(events, "ack "+seq)
		var after []string
		if at >= 0 {
			after = slices.Clone(events[at+1:])
		}
		mu.Unlock()
		// After the acknowledgement: the wait past a leaderless /jsz, the identification of the
		// reconnected servers, then quiesce's census and at least two forced-GC reads at idle.
		if len(after) < 4 || !slices.Equal(after[:4], []string{"leaderless", "ready", "varz", "census"}) {
			t.Fatalf("reset %s: reads after the acknowledgement %v, want leaderless, ready, varz, census first", seq, after)
		}
		if reads := len(slices.DeleteFunc(after, func(e string) bool { return e != "fresh-gc" })); reads < 2 {
			t.Fatalf("reset %s: %d forced-GC reads of the fresh servers, want at least 2", seq, reads)
		}
		costs = append(costs, cost)
	}
	if _, err := r.js.Stream(ctx, "RESET"); !errors.Is(err, jetstream.ErrStreamNotFound) || len(r.madeStreams()) != 0 {
		t.Fatalf("the stream was not deleted before the reset: %v", err)
	}

	data, err := json.Marshal(Result{Controls: r.controls(), Buckets: Buckets{Replicas: 1, Cost: costs[0]}, Consumers: []Consumers{{Replicas: 1, Cost: costs[1]}}})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(resetFile)) || bytes.Contains(data, []byte(filepath.Dir(resetFile))) {
		t.Fatal("the result names the reset file")
	}
	if !bytes.Contains(data, []byte(`"fresh_servers":true`)) || !bytes.Contains(data, []byte(`"after_reset"`)) {
		t.Fatalf("the result does not say its servers were replaced: %s", data)
	}

	strict := &rig{
		cfg:   Config{Servers: servers, Replicas: 1, Concurrency: 1, Settle: time.Millisecond, QuiesceTimeout: 50 * time.Millisecond, EpsilonBytes: 1, ResidualBytes: 16, RaftToleranceBytes: 16},
		names: []string{"measured"}, heap: true, client: server.Client(), made: map[string]bool{},
		idleRead: []Reading{{Heap: 1024}}, idleGroups: 1,
	}
	mu.Lock()
	retained = true
	mu.Unlock()
	if err := strict.deleteAndQuiesce(t.Context(), nil, &Cost{}); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "post-delete negative control") {
		t.Fatalf("without a reset file the retention passed the negative control: %v", err)
	}

	staleFile := filepath.Join(t.TempDir(), "stale")
	if err := os.WriteFile(staleFile+".ack.0", []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := &rig{cfg: Config{Servers: servers, ResetFile: staleFile}}
	if _, err := stale.resetServers(t.Context()); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("accepted an acknowledgement written before the request: %v", err)
	}
	if _, err := os.Stat(staleFile + ".req"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("requested a reset past a stale acknowledgement: %v", err)
	}
}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
