//go:build intake_memory_proof && unix

package processor_test

//ci:reads packages/envoy/scripts/fixtures/github/** memoryProofSmallest reads the mapped fixture corpus outside the measured process

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/intake/admin"
	"github.com/sjawhar/envoy/internal/intake/admission"
	"github.com/sjawhar/envoy/internal/intake/cilane"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/selective"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// This test is deliberately not part of ordinary CI. NATS, corpus selection,
// payload construction and listing verification belong to the driver, never
// the measured child. The test-binary RSS is report-only; the compiled-program
// cgroup peak and working set remain the separate harness's measurements.
const (
	memoryProofBucketBytes = 2500 << 20
	memoryProofLimit       = uint64(1503238553) // floor(0.70 * 2 GiB)
	memoryProofCIState     = 360 << 20          // the specification's 877,000-head cache bound
)

var memoryProofAccess held.ProofBridge

func init() { memoryProofHelper = memoryProofRunHelper }

type memoryProofShape struct {
	Name, Event, Path, Kind string
	Route                   delivery.Route
	Size                    int
}

type memoryProofCommand struct {
	Op, Point string
	Count     int
	Shape     memoryProofShape
}

type memoryProofTerm struct {
	Name              string
	Derived, Measured uint64
	Kind              string
}

type memoryProofReading struct {
	Operation, Error                   string
	PID                                int
	Count, Decodes                     int
	Baseline, Retained                 int64
	Layout                             held.IndexMemoryLayout
	Terms                              []memoryProofTerm
	RefreshPeak, RefreshBound          uint64
	RefreshExcess                      int64
	Encoded, Materialized              uint64
	SnapshotBytes                      uint64
	Shape                              memoryProofShape
	Decode                             map[string]uint64
	Heap, Stack, Runtime, NonHeap, RSS uint64
	Admin                              string
	Reads, Mapped, Network, Waiting    map[string]int
	OrderErrors                        []string
	FirstKeys                          [2]string
	Processed                          map[string]int64
	Churn                              []memoryProofChurn
}

type memoryProofChurn struct {
	Round, Live, Changes, Indexed int
	Retained                      int64
	Bound                         uint64
}

type memoryProofChild struct {
	cmd *exec.Cmd
	in  *json.Encoder
	out *json.Decoder
	w   io.WriteCloser
	err bytes.Buffer
}

func memoryProofStart(t *testing.T, rig *proctest.Rig, generator string) *memoryProofChild {
	t.Helper()
	c := &memoryProofChild{}
	c.cmd = exec.CommandContext(t.Context(), memoryProofCopy(t))
	c.cmd.Env = append(os.Environ(), memoryProofRole+"=measure", "ENVOY_MEMORY_PROOF_URL="+rig.URL, "ENVOY_MEMORY_PROOF_GENERATOR="+generator)
	var err error
	c.w, err = c.cmd.StdinPipe()
	require.NoError(t, err)
	out, err := c.cmd.StdoutPipe()
	require.NoError(t, err)
	c.cmd.Stderr = &c.err
	c.in, c.out = json.NewEncoder(c.w), json.NewDecoder(out)
	require.NoError(t, c.cmd.Start())
	t.Cleanup(func() {
		_ = c.w.Close()
		if err := c.cmd.Wait(); err != nil {
			t.Errorf("memory proof child: %v; stderr:\n%s", err, c.err.String())
		}
	})
	return c
}

func (c *memoryProofChild) ask(t *testing.T, command memoryProofCommand) memoryProofReading {
	t.Helper()
	require.NoError(t, c.in.Encode(command))
	var read memoryProofReading
	require.NoError(t, c.out.Decode(&read), "child stderr: %s", c.err.String())
	if read.Error != "" {
		t.Errorf("helper operation %s: %s", command.Op, read.Error)
	}
	require.NotEqual(t, os.Getpid(), read.PID, "NATS/generator must be outside the measured heap")
	return read
}

func TestHeldMemoryDerivationAndDecodeOccupancy(t *testing.T) {
	var fills []memoryProofReading
	decodeMax := map[string]uint64{}
	var maximum memoryProofReading
	for _, shape := range []string{"smallest corpus", "512 KiB inline"} {
		t.Run(shape, func(t *testing.T) {
			// Two occupancy phases each retain about 550 MiB of acknowledged
			// deliveries until age; their stores stay outside the measured child.
			rig := proctest.NewRig(t, intaketest.HeldLimit(memoryProofBucketBytes), intaketest.BodiesLimit(1024<<20), intaketest.PendingBodiesLimit(512<<20), intaketest.DeliveriesLimit(2048<<20), func(s *stores.Store) {
				if s.Name == bus.IntakeCIPendingStream {
					s.Stream.MaxBytes = 1024 << 20
				}
			})
			generator := memoryProofGenerator(t)
			count := memoryProofFill(t, rig, shape)
			child := memoryProofStart(t, rig, generator.URL)
			read := child.ask(t, memoryProofCommand{Op: "calibrate", Count: count})
			fills = append(fills, read)
			memoryProofCheckCalibration(t, read)
			fault := child.ask(t, memoryProofCommand{Op: "omitted-snapshot", Count: count})
			require.GreaterOrEqual(t, fault.SnapshotBytes, uint64(96*count))
			if memoryProofDistance(fault.Retained, int64(fault.Layout.Retained())) <= int64(32*count) {
				t.Errorf("omitted sorted snapshot escaped aggregate comparison: %+v", fault)
			}
			// Both fills are also checked below as a pair: a planted omission
			// must fail the growth check, not just a named-term assertion.
			fills = append(fills, fault)
			for _, term := range read.Terms {
				t.Logf("layout term: %s", memoryProofJSON(term))
			}
			t.Logf("calibration: %s", memoryProofJSON(read))
			if shape == "smallest corpus" {
				for _, row := range memoryProofShapes() {
					peak := child.ask(t, memoryProofCommand{Op: "decode", Shape: row})
					for point, bytes := range peak.Decode {
						decodeMax[point] = max(decodeMax[point], bytes)
					}
					t.Logf("decode: %s", memoryProofJSON(peak))
				}
			}
			// Listing is complete and field-exact while no retry can change it.
			t.Run("streamed admin listing", func(t *testing.T) {
				started := child.ask(t, memoryProofCommand{Op: "boot"})
				memoryProofVerifyListing(t, rig, started.Admin, count)
			})
			maximum = memoryProofLarger(maximum, child.ask(t, memoryProofCommand{Op: "status"}))
			child.ask(t, memoryProofCommand{Op: "stop"})
			t.Run("simultaneous occupancy", func(t *testing.T) { memoryProofOccupancy(t, rig, child, count) })
			maximum = memoryProofLarger(maximum, child.ask(t, memoryProofCommand{Op: "status"}))
			child.ask(t, memoryProofCommand{Op: "stop"})
			t.Run("refused retries remain durable", func(t *testing.T) { memoryProofRefusedRetries(t, rig, child) })
			child.ask(t, memoryProofCommand{Op: "stop"})
			t.Run("all due together", func(t *testing.T) { memoryProofAllDue(t, rig, child) })
			maximum = memoryProofLarger(maximum, child.ask(t, memoryProofCommand{Op: "status"}))
			child.ask(t, memoryProofCommand{Op: "stop"})
			t.Run("failed-scan churn", func(t *testing.T) {
				churn := memoryProofFailedScanChurn(t, rig, child)
				t.Logf("failed-scan churn: %s", memoryProofJSON(churn))
			})
		})
	}
	if len(fills) == 4 {
		a, omittedA, b, omittedB := fills[0], fills[1], fills[2], fills[3]
		allowance := int64(32) * memoryProofDistance(int64(a.Count), int64(b.Count))
		growth := (b.Retained - a.Retained) - (int64(b.Layout.Retained()) - int64(a.Layout.Retained()))
		if memoryProofDistance(growth, 0) > allowance {
			t.Errorf("layout growth residual=%d B exceeds %d B for count change %d", growth, allowance, b.Count-a.Count)
		}
		faultGrowth := (omittedB.Retained - omittedA.Retained) - (int64(omittedB.Layout.Retained()) - int64(omittedA.Layout.Retained()))
		if memoryProofDistance(faultGrowth, 0) <= allowance {
			t.Errorf("omitted sorted snapshot escaped growth comparison: residual=%d allowance=%d", faultGrowth, allowance)
		}
	}
	memoryProofAccount(t, fills, decodeMax, maximum)
	// This dependency is deliberately a failure, not a skipped row or a
	// zero-byte cache. Every available measurement above must still run.
	t.Errorf("waits on INFRA-8376: envoy_ci_evidence 877,000-head resident workload and evidence-cache term are not on this branch yet")
}

func memoryProofJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("JSON encoding failed: %v", err)
	}
	return string(data)
}

func memoryProofDistance(a, b int64) int64 {
	if a < b {
		return b - a
	}
	return a - b
}

func memoryProofLarger(a, b memoryProofReading) memoryProofReading {
	a.Heap, a.Stack, a.Runtime, a.NonHeap, a.RSS = max(a.Heap, b.Heap), max(a.Stack, b.Stack), max(a.Runtime, b.Runtime), max(a.NonHeap, b.NonHeap), max(a.RSS, b.RSS)
	return a
}

func memoryProofCheckCalibration(t *testing.T, read memoryProofReading) {
	t.Helper()
	derived := int64(read.Layout.Retained())
	if memoryProofDistance(read.Retained, derived) > int64(32*read.Count) {
		t.Errorf("retained=%d derived=%d residual=%d allowance=%d at N=%d", read.Retained, derived, read.Retained-derived, 32*read.Count, read.Count)
	}
	for _, term := range read.Terms {
		if term.Measured > term.Derived {
			t.Errorf("%s: measured allocation=%d exceeds derived=%d", term.Name, term.Measured, term.Derived)
		}
	}
	if read.RefreshExcess > 0 {
		t.Errorf("in-place refresh exceeded its actual-layout bound by %d B: peak=%d bound=%d", read.RefreshExcess, read.RefreshPeak, read.RefreshBound)
	}
}

// Select the smallest existing mapped corpus member, rather than call an empty
// JSON object a valid delivery. Corpus construction remains outside the child.
func memoryProofSmallest(t *testing.T) (string, []byte) {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	root := testcheckout.Runfile(filepath.Join(filepath.Dir(here), "..", "..", "..", "scripts", "fixtures", "github"))
	var smallest []byte
	var selected, selectedFile string
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".json") {
			return nil
		}
		name := strings.TrimPrefix(entry.Name(), "e2e-")
		var event string
		for _, prefix := range []string{"pull-request-review-comment", "pull-request-review", "pull-request", "check-suite", "check-run", "workflow-run", "issue-comment", "sub-issues", "merge-group", "issues", "push", "pull_request_review_comment", "pull_request_review", "pull_request", "check_suite", "check_run", "workflow_run", "issue_comment", "sub_issues", "merge_group"} {
			if strings.HasPrefix(name, prefix+"-") || name == prefix+".json" {
				event = strings.ReplaceAll(prefix, "-", "_")
				break
			}
		}
		if event == "" {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		payload, err := selective.Decode(body, string(delivery.GitHub), event)
		if err != nil {
			return err
		}
		mapped := len(contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Body: payload}, "@legion")) != 0 || len(contracts.GithubCIObservations(event, payload, "")) != 0
		if mapped && (smallest == nil || len(body) < len(smallest)) {
			selected, selectedFile, smallest = event, entry.Name(), body
		}
		return nil
	}))
	require.NotEmpty(t, smallest, "the pinned corpus must contain a mapped delivery")
	t.Logf("smallest mapped corpus member=%s event=%s bytes=%d", selectedFile, selected, len(smallest))
	return selected, smallest
}

func memoryProofID(round, i int) string { return fmt.Sprintf("%08x-0000-4000-8000-%012x", round, i) }

func memoryProofEncode(t *testing.T, r held.Record) []byte {
	t.Helper()
	var out bytes.Buffer
	require.NoError(t, gob.NewEncoder(&out).Encode(r))
	return out.Bytes()
}

func memoryProofRecord(route delivery.Route, id, event string, body []byte, due time.Time) held.Record {
	d := intaketest.Delivery(route, id, body)
	d.Event, d.Hook, d.Attempt = event, intaketest.FirstAppHookID, "a"
	d.Received = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if d.Object != "" {
		identity, err := delivery.NewIdentity(d.Route, d.SenderID, d.Digest)
		if err != nil {
			panic(err)
		}
		d.Object = delivery.ObjectName(identity, d.Attempt)
		d.Body = nil
	}
	return held.Record{Delivery: d, Reason: held.ReasonRefused, NextTry: due}
}

func memoryProofFill(t *testing.T, rig *proctest.Rig, shape string) int {
	t.Helper()
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	event, body := memoryProofSmallest(t)
	if shape == "512 KiB inline" {
		// An unread padding member keeps every 512 KiB record a valid mapped
		// delivery without making each published envelope 512 KiB.
		body = memoryProofSized(delivery.InlineLimit, `{"action":"opened","repository":{"full_name":"a/b","name":"b","owner":{"login":"a"}},"issue":{"number":1,"title":"t"},"intake_test_padding":"`, "x", `"}`)
		event = "issues"
	}
	due := time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC)
	count := 0
	for {
		r := memoryProofRecord(delivery.GitHub, memoryProofID(0, count), event, body, due)
		_, err := kv.Put(held.Key(intaketest.Identity(t, r.Delivery.Route, r.Delivery.SenderID, r.Delivery.Digest)), memoryProofEncode(t, r))
		if err != nil {
			info, readErr := rig.JS.StreamInfo("KV_" + bus.IntakeHeldBucket)
			require.NoError(t, readErr)
			encoded := len(memoryProofEncode(t, r)) + 512
			require.Greater(t, info.State.Bytes+uint64(encoded), uint64(memoryProofBucketBytes), "fill stopped short: %v", err)
			require.EqualValues(t, count, info.State.Msgs)
			t.Logf("held fill %s count=%d stored_bytes=%d max_bytes=%d refusal=%v", shape, count, info.State.Bytes, info.Config.MaxBytes, err)
			break
		}
		count++
	}
	return count
}

func memoryProofGenerator(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var shape memoryProofShape
		if err := json.NewDecoder(r.Body).Decode(&shape); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		body, err := memoryProofBody(shape)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	return server
}

// Complete tokens plus trailing JSON whitespace give an exact admitted size.
func memoryProofSized(size int, prefix, element, suffix string) []byte {
	out := make([]byte, size)
	at := copy(out, prefix)
	for at+len(element)+len(suffix) <= size {
		at += copy(out[at:], element)
	}
	at += copy(out[at:], suffix)
	for at < len(out) {
		out[at] = ' '
		at++
	}
	return out
}

func memoryProofBody(s memoryProofShape) ([]byte, error) {
	switch s.Kind {
	case "unused":
		return memoryProofSized(s.Size, `{"unused":[`, `{"":0},`, `{}]}`), nil
	case "PR array":
		return memoryProofSized(s.Size, `{"action":"completed","repository":{"full_name":"a/b","owner":{"login":"a"},"name":"b"},"`+s.Event+`":{"path":".github/workflows/ci-results.yaml","name":"ci","id":7,"head_sha":"abc","pull_requests":[`, `{"number":0},`, `{}]}}`), nil
	case "recursive":
		return memoryProofSized(s.Size, `{"type":"event_callback","event_id":"ev","event":{"type":"message","`+s.Path+`":[`+strings.Repeat("[", 9990), `{"a":{"text":"雪 <&>\\\""}},`, `{}`+strings.Repeat("]", 9990)+`]}}`), nil
	case "labels":
		return memoryProofSized(s.Size, `{"action":"queued","repository":{"id":1,"full_name":"a/b"},"workflow_job":{"id":1,"run_id":2,"labels":[`, `"雪<&>\\\"",`, `null]}}`), nil
	case "tree-string":
		container, field, ok := strings.Cut(s.Path, ".")
		if !ok {
			return nil, errors.New("missing Slack display path")
		}
		return memoryProofSized(s.Size, `{"type":"event_callback","event_id":"ev","event":{"type":"message","`+container+`":[{"`+field+`":"`, `雪\u003c\u0026\"`, `"}]}}`), nil
	case "string":
		root := map[string]any{"action": "completed", "repository": map[string]any{"id": 1, "full_name": "a/b", "owner": map[string]any{"login": "a"}, "name": "b", "default_branch": "main"}, "ref": "refs/heads/main"}
		if s.Route == delivery.Slack {
			root["type"], root["event_id"], root["event"] = "event_callback", "ev", map[string]any{"type": "message", "subtype": "message_changed", "channel": "C1", "text": "text", "message": map[string]any{"text": "edited"}}
		} else {
			root[s.Event] = map[string]any{"id": 7, "number": 42, "path": ".github/workflows/ci-results.yaml", "name": "ci", "head_sha": "abc", "pull_requests": []any{map[string]any{"number": 42}}}
		}
		current := root
		parts := strings.Split(s.Path, ".")
		for _, part := range parts[:len(parts)-1] {
			next, ok := current[part].(map[string]any)
			if !ok {
				next = map[string]any{}
				current[part] = next
			}
			current = next
		}
		const marker = "memory-proof-string-marker"
		current[parts[len(parts)-1]] = marker
		template, err := json.Marshal(root)
		if err != nil {
			return nil, err
		}
		prefix, suffix, found := bytes.Cut(template, []byte(marker))
		if !found {
			return nil, errors.New("maximal string marker missing")
		}
		return memoryProofSized(s.Size, string(prefix), `雪\u003c\u0026\"`, string(suffix)), nil
	default:
		return nil, fmt.Errorf("unknown workload kind %q", s.Kind)
	}
}

func memoryProofShapes() []memoryProofShape {
	var out []memoryProofShape
	add := func(route delivery.Route, event, kind, path string) {
		size := 25 << 20
		if route == delivery.Slack {
			size = 1 << 20
		}
		out = append(out, memoryProofShape{Name: string(route) + "/" + event + "/" + kind + "/" + path, Route: route, Event: event, Kind: kind, Path: path, Size: size})
	}
	add(delivery.GitHub, "unknown", "unused", "")
	for _, event := range []string{"workflow_run", "check_run", "check_suite"} {
		add(delivery.GitHub, event, "PR array", "")
	}
	for _, path := range []string{"blocks", "attachments", "files"} {
		add(delivery.Slack, "", "recursive", path)
	}
	add(delivery.GitHub, "workflow_job", "labels", "")
	for _, container := range []string{"blocks", "attachments"} {
		for _, field := range strings.Fields("pretext author_name author_subname title text alt_text value footer type fallback") {
			add(delivery.Slack, "", "tree-string", container+"."+field)
		}
	}
	for _, field := range []string{"name", "title", "filetype"} {
		add(delivery.Slack, "", "tree-string", "files."+field)
	}
	// Keep this matrix explicit: every fully read scalar/complete-value field
	// in selective/tables.go gets its own maximal, escaping-expanded string.
	fields := map[string]string{
		"unknown":                     "action repository.owner.login repository.name repository.full_name",
		"issue_comment":               "issue.number issue.title comment.body comment.user.login comment.html_url",
		"pull_request_review_comment": "pull_request.number pull_request.title pull_request.head.sha comment.body comment.user.login comment.html_url comment.path comment.line comment.original_line",
		"pull_request_review":         "pull_request.number pull_request.title pull_request.head.sha review.body review.user.login review.html_url review.state review.id review.submitted_at review.commit_id",
		"pull_request":                "before sender.login pull_request.number pull_request.title pull_request.user.login pull_request.html_url pull_request.head.sha pull_request.head.ref pull_request.head.repo.full_name pull_request.base.ref pull_request.state pull_request.draft pull_request.merged pull_request.merge_commit_sha pull_request.merged_at pull_request.merged_by.login pull_request.updated_at pull_request.body pull_request.stack.number pull_request.stack.base.ref pull_request.stack.position pull_request.stack.size",
		"issues":                      "issue.number issue.title issue.user.login issue.html_url issue.body",
		"sub_issues":                  "parent_issue.number parent_issue.title parent_issue.html_url sub_issue.number sub_issue.title sub_issue.html_url parent_issue_repo.full_name sub_issue_repo.full_name sender.login",
		"push":                        "ref after before pusher.name sender.login head_commit.message compare",
		"workflow_run":                "repository.default_branch workflow_run.name workflow_run.path workflow_run.head_branch workflow_run.status workflow_run.conclusion workflow_run.event workflow_run.id workflow_run.run_attempt workflow_run.head_sha workflow_run.run_started_at workflow_run.updated_at workflow_run.html_url workflow_run.head_repository.full_name",
		"check_run":                   "repository.default_branch check_run.app.id check_run.app.slug check_run.check_suite.head_branch check_run.details_url check_run.head_sha check_run.status check_run.conclusion check_run.id check_run.name check_run.html_url check_run.completed_at check_run.started_at",
		"check_suite":                 "check_suite.head_branch check_suite.head_sha check_suite.app.id check_suite.status check_suite.conclusion check_suite.id check_suite.updated_at",
		"merge_group":                 "merge_group.head_sha merge_group.head_ref merge_group.base_sha merge_group.base_ref reason",
		"workflow_job":                "action repository.full_name workflow_job.check_run_url workflow_job.status workflow_job.conclusion workflow_job.created_at workflow_job.started_at workflow_job.completed_at workflow_job.runner_name workflow_job.runner_group_name",
	}
	events := make([]string, 0, len(fields))
	for event := range fields {
		events = append(events, event)
	}
	slices.Sort(events)
	for _, event := range events {
		for _, path := range strings.Fields(fields[event]) {
			add(delivery.GitHub, event, "string", path)
		}
	}
	for _, path := range strings.Fields("type event_id team_id event.type event.subtype event.event_ts event.username event.bot_profile.name event.deleted_ts event.root.ts event.channel event.channel_type event.user event.bot_id event.ts event.thread_ts event.text event.edited.user event.message.channel event.message.channel_type event.message.user event.message.bot_id event.message.ts event.message.thread_ts event.message.text event.message.edited.user") {
		add(delivery.Slack, "", "string", path)
	}
	return out
}

func memoryProofHeap() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

func memoryProofMemory(read *memoryProofReading) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	read.PID = os.Getpid()
	read.Heap, read.Stack = max(read.Heap, m.HeapAlloc), max(read.Stack, m.StackSys)
	read.Runtime = max(read.Runtime, m.MSpanSys+m.MCacheSys+m.GCSys+m.OtherSys)
	read.NonHeap = max(read.NonHeap, m.Sys-m.HeapSys)
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) == nil {
		read.RSS = uint64(usage.Maxrss)
		if runtime.GOOS != "darwin" {
			read.RSS *= 1024
		}
	}
}

type memoryProofComponent struct {
	client                 *bus.Client
	clock                  *clocktest.Fake
	p                      *processor.Processor
	stop                   context.CancelFunc
	done                   chan error
	admin                  *admin.Server
	reads, mapped, network map[string]*memoryProofBarrier
	orderMu                sync.Mutex
	first                  [2]string
	registry               *metrics.Registry
	peak                   memoryProofReading
}

type memoryProofBarrier struct {
	mu      sync.Mutex
	inside  int
	open    bool
	release chan struct{}
}

func memoryProofNewBarrier() *memoryProofBarrier {
	return &memoryProofBarrier{release: make(chan struct{})}
}
func (b *memoryProofBarrier) pass(ctx context.Context) {
	b.mu.Lock()
	b.inside++
	b.mu.Unlock()
	defer func() { b.mu.Lock(); b.inside--; b.mu.Unlock() }()
	select {
	case <-ctx.Done():
	case <-b.release:
	}
}
func (b *memoryProofBarrier) count() int { b.mu.Lock(); defer b.mu.Unlock(); return b.inside }
func (b *memoryProofBarrier) unblock() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.open {
		b.open = true
		close(b.release)
	}
}

func memoryProofPoint(route delivery.Route, stage admission.Stage) string {
	if stage == admission.Incoming {
		return string(route) + "/incoming"
	}
	return string(route) + "/held"
}

type memoryProofPublisher struct {
	component *memoryProofComponent
	under     processor.Publisher
}

func (p memoryProofPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
	if strings.HasPrefix(item.SourceEventID, "00000002-") {
		if gate := p.component.network[item.Source]; gate != nil {
			gate.pass(ctx)
		}
	}
	return p.under.PublishEachWithin(ctx, item, published)
}

func memoryProofRunHelper(role string) error {
	if role != "measure" {
		return fmt.Errorf("unknown role %q", role)
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	client, err := bus.Connect([]string{os.Getenv("ENVOY_MEMORY_PROOF_URL")}, bus.WithName("isolated memory proof"), bus.WithStreamMessageReads(), bus.WithLogger(logger), bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	if err != nil {
		return err
	}
	defer client.Close()
	c := &memoryProofComponent{client: client}
	defer c.shutdown()
	decoder, encoder := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var cmd memoryProofCommand
		if err := decoder.Decode(&cmd); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		read := memoryProofReading{Operation: cmd.Op}
		var err error
		switch cmd.Op {
		case "calibrate", "omitted-snapshot":
			read, err = c.calibrate(context.Background(), cmd.Count, cmd.Op == "omitted-snapshot")
		case "decode":
			read, err = c.decode(context.Background(), cmd.Shape)
		case "boot":
			err = c.boot(context.Background())
			if err == nil {
				read.Admin = "http://" + c.admin.Addr().String()
			}
		case "status":
			read = c.status()
		case "open-read", "open-mapped", "open-network":
			gates := c.reads
			if cmd.Op == "open-mapped" {
				gates = c.mapped
			}
			if cmd.Op == "open-network" {
				gates = c.network
			}
			if cmd.Point == "" {
				for _, gate := range gates {
					gate.unblock()
				}
			} else if gate := gates[cmd.Point]; gate != nil {
				gate.unblock()
			} else {
				err = fmt.Errorf("no barrier %q", cmd.Point)
			}
		case "resume":
			for _, route := range delivery.Routes() {
				processor.MaterializationAdmissionForTest(c.p).Gate(route, admission.Held).Resume()
			}
		case "advance":
			c.clock.Set(c.clock.Now().Add(time.Duration(cmd.Count) * time.Second))
		case "stop":
			err = c.shutdown()
		case "churn":
			read, err = c.churn(context.Background(), cmd.Count, cmd.Point)
		case "all-due":
			read, err = c.allDue(context.Background(), cmd.Count)
		default:
			err = fmt.Errorf("unknown command %q", cmd.Op)
		}
		if err != nil {
			read.Error = err.Error()
		}
		memoryProofMemory(&read)
		c.peak = memoryProofLarger(c.peak, read)
		read = memoryProofLarger(read, c.peak)
		if err := encoder.Encode(read); err != nil {
			return err
		}
	}
}

func (c *memoryProofComponent) calibrate(ctx context.Context, count int, omitted bool) (memoryProofReading, error) {
	read := memoryProofReading{Count: count}
	kv, err := bus.OpenKeyValue(ctx, c.client.Connection(), c.client.JS(), bus.IntakeHeldBucket)
	if err != nil {
		return read, err
	}
	state, err := bus.OpenKeyValue(ctx, c.client.Connection(), c.client.JS(), bus.IntakeStateBucket)
	if err != nil {
		return read, err
	}
	clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	l, err := lease.New(lease.Config{State: state.Legacy(), Name: held.LeaseName, Holder: "memory-proof-calibration", Term: held.LeaseTerm, Clock: clk})
	if err != nil {
		return read, err
	}
	registry := metrics.New()
	for range 2 {
		if err := memoryProofAccess.Warm(ctx, kv); err != nil {
			return read, err
		}
	}
	read.Baseline = memoryProofHeap()
	store, err := held.Open(kv, clk)
	if err != nil {
		return read, err
	}
	timer, err := held.NewTimer(held.TimerConfig{Store: store, Lease: l, Clock: clk, Metrics: registry, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Publish: func(context.Context, delivery.Delivery) error { return bus.ErrRefused }})
	if err != nil {
		return read, err
	}
	var readMu sync.Mutex
	// Sampling at capacity/page boundaries pauses inside real decoding. It
	// avoids millions of forced GCs, while retaining each observed maximum.
	memoryProofAccess.AfterDecode(store, func(encoded, materialized uint64) {
		readMu.Lock()
		defer readMu.Unlock()
		read.Decodes++
		read.Encoded, read.Materialized = max(read.Encoded, encoded), max(read.Materialized, materialized)
		n := read.Decodes
		if n&(n-1) != 0 && n%100000 != 0 && n != count {
			return
		}
		layout := memoryProofAccess.Layout(store, timer)
		live := memoryProofHeap() - read.Baseline
		memoryProofMemory(&read)
		bound := layout.RefreshBound(count, encoded, materialized)
		read.RefreshPeak = max(read.RefreshPeak, uint64(max(0, live)))
		read.RefreshBound = max(read.RefreshBound, bound)
		read.RefreshExcess = max(read.RefreshExcess, live-int64(bound))
	})
	running, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- timer.Run(running) }()
	for len(clk.Armed()) < 6 {
		select {
		case err := <-done:
			stop()
			return read, fmt.Errorf("timer ended before both pools and refreshers armed: %v", err)
		case <-ctx.Done():
			stop()
			<-done
			return read, ctx.Err()
		default:
			runtime.Gosched()
		}
	}
	if err := memoryProofAccess.Refresh(ctx, store); err != nil {
		stop()
		<-done
		return read, err
	}
	memoryProofAccess.AfterDecode(store, nil)
	read.Layout = memoryProofAccess.Layout(store, timer)
	// The fault has no layout term. Sorting forces its >=96N bytes live;
	// aggregate heap and cross-population slope must detect it unaided.
	var snapshot [][96]byte
	if omitted {
		snapshot = make([][96]byte, count)
		for i := range snapshot {
			snapshot[i][0] = byte(i)
			snapshot[i][95] = byte(i >> 8)
		}
		sort.Slice(snapshot, func(i, j int) bool { return bytes.Compare(snapshot[i][:], snapshot[j][:]) < 0 })
		read.SnapshotBytes = uint64(len(snapshot)) * 96
	}
	read.Retained = memoryProofHeap() - read.Baseline
	runtime.KeepAlive(snapshot)
	runtime.KeepAlive(store)
	runtime.KeepAlive(timer)
	runtime.KeepAlive(registry)
	stop()
	if err := <-done; err != nil {
		return read, err
	}
	measured := memoryProofAccess.AllocationMeasurements(store)
	for _, term := range read.Layout.Terms {
		kind := "conservative fixed upper bound"
		if _, ok := measured[term.Name]; ok {
			kind = "measured actual-type allocation at observed capacity"
		}
		if term.Bytes == 0 {
			kind = "absent by layout; aggregate measurement checks omissions"
		}
		read.Terms = append(read.Terms, memoryProofTerm{Name: term.Name, Derived: term.Bytes, Measured: measured[term.Name], Kind: kind})
	}
	return read, nil
}

func (c *memoryProofComponent) boot(ctx context.Context) error {
	if c.p != nil {
		return errors.New("processor already running")
	}
	c.clock = clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	c.reads, c.mapped, c.network = map[string]*memoryProofBarrier{}, map[string]*memoryProofBarrier{}, map[string]*memoryProofBarrier{}
	c.first = [2]string{}
	for point := range materializationLimits() {
		key := memoryProofPoint(point.route, point.stage)
		c.reads[key], c.mapped[key] = memoryProofNewBarrier(), memoryProofNewBarrier()
	}
	for _, route := range delivery.Routes() {
		c.network[string(route)] = memoryProofNewBarrier()
	}
	logger := logging.NewWithWriter("memory-proof", io.Discard)
	c.registry = metrics.New()
	var err error
	c.p, err = processor.New(processor.Config{Bus: c.client, Publisher: memoryProofPublisher{c, ghrename.Publishing(c.client, ghrename.Renames{}, logger)}, Hooks: proctest.HookList(), Holder: "memory-proof", Clock: c.clock, Logger: logger, Metrics: c.registry})
	if err != nil {
		return err
	}
	for lane, route := range delivery.Routes() {
		gate := processor.MaterializationAdmissionForTest(c.p).Gate(route, admission.Held)
		gate.Pause()
		gate.SetObservers(nil, func(key string, _ int) {
			c.orderMu.Lock()
			defer c.orderMu.Unlock()
			if c.first[lane] == "" {
				c.first[lane] = key
			}
		})
	}
	processor.SetMaterializationHooksForTest(c.p, func(ctx context.Context, stage admission.Stage, d delivery.Delivery) {
		c.reads[memoryProofPoint(d.Route, stage)].pass(ctx)
	}, func(ctx context.Context, stage admission.Stage, d delivery.Delivery) {
		c.mapped[memoryProofPoint(d.Route, stage)].pass(ctx)
	})
	c.admin = admin.NewServer("127.0.0.1:0", c.p)
	if err := c.admin.Open(); err != nil {
		return err
	}
	running, stop := context.WithCancel(ctx)
	c.stop, c.done = stop, make(chan error, 1)
	go func() { c.done <- c.p.Run(running) }()
	select {
	case <-c.p.Started():
		return nil
	case err := <-c.done:
		c.stop = nil
		return fmt.Errorf("processor before start: %v", err)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *memoryProofComponent) shutdown() error {
	if c.stop == nil {
		return nil
	}
	c.stop()
	err := <-c.done
	c.stop = nil
	if c.admin != nil {
		err = errors.Join(err, c.admin.Stop(context.Background()))
	}
	c.p, c.admin = nil, nil
	return err
}

func (c *memoryProofComponent) status() memoryProofReading {
	r := memoryProofReading{Reads: map[string]int{}, Mapped: map[string]int{}, Network: map[string]int{}, Waiting: map[string]int{}, Processed: map[string]int64{}}
	for key, gate := range c.reads {
		r.Reads[key] = gate.count()
	}
	for key, gate := range c.mapped {
		r.Mapped[key] = gate.count()
	}
	for key, gate := range c.network {
		r.Network[key] = gate.count()
	}
	if c.p != nil {
		r.Count = memoryProofAccess.Entries(processor.HeldStoreForTest(c.p))
		r.Layout = memoryProofAccess.Layout(processor.HeldStoreForTest(c.p), processor.HeldTimerForTest(c.p))
		for point := range materializationLimits() {
			r.Waiting[memoryProofPoint(point.route, point.stage)] = processor.MaterializationAdmissionForTest(c.p).Gate(point.route, point.stage).Waiting()
		}
	}
	c.orderMu.Lock()
	r.FirstKeys = c.first
	c.orderMu.Unlock()
	if c.registry != nil {
		for _, route := range delivery.Routes() {
			r.Processed[string(route)] = intaketest.Count(c.registry, processor.ProcessedMetric, map[string]string{"route": string(route), "outcome": processor.Processed})
		}
	}
	memoryProofMemory(&r)
	return r
}

type memoryProofCheckpointKey struct{}

func (c *memoryProofComponent) decode(ctx context.Context, shape memoryProofShape) (memoryProofReading, error) {
	read := memoryProofReading{Shape: shape, Decode: map[string]uint64{}}
	logger := logging.NewWithWriter("decode-memory-proof", io.Discard)
	p, err := processor.New(processor.Config{Bus: c.client, Publisher: ghrename.Publishing(c.client, ghrename.Renames{}, logger), Hooks: proctest.HookList(), Holder: "decode-memory-proof", Logger: logger, Metrics: metrics.New()})
	if err != nil {
		return read, err
	}
	processor.SetMaterializationHooksForTest(p, nil, func(ctx context.Context, _ admission.Stage, _ delivery.Delivery) {
		ctx.Value(memoryProofCheckpointKey{}).(func())()
	})
	limiter := processor.MaterializationAdmissionForTest(p)
	type stage struct {
		name    string
		gate    *admission.Gate
		code    admission.Stage
		pending bool
	}
	stages := []stage{
		{memoryProofPoint(shape.Route, admission.Incoming), limiter.Gate(shape.Route, admission.Incoming), admission.Incoming, false},
		{memoryProofPoint(shape.Route, admission.Held), limiter.Gate(shape.Route, admission.Held), admission.Held, false},
	}
	if shape.Route == delivery.GitHub && cilane.IsKind(shape.Event) {
		stages = append(stages, stage{"github/pending-ci", admission.NewGate(1), admission.Incoming, true})
	}
	for _, stage := range stages {
		// Fetch separate inputs before the no-GC interval, then charge their
		// complete retained backing arrays, including page rounding.
		raw := make([][]byte, stage.gate.Limit())
		rawBytes := uint64(0)
		for i := range raw {
			data, err := json.Marshal(shape)
			if err != nil {
				return read, err
			}
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, os.Getenv("ENVOY_MEMORY_PROOF_GENERATOR"), bytes.NewReader(data))
			if err != nil {
				return read, err
			}
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				return read, err
			}
			raw[i], err = io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				return read, err
			}
			if response.StatusCode != http.StatusOK || len(raw[i]) != shape.Size {
				return read, fmt.Errorf("generator status=%d length=%d want=%d", response.StatusCode, len(raw[i]), shape.Size)
			}
			rawBytes += (uint64(cap(raw[i])) + 8191) &^ 8191
		}
		memoryProofHeap()
		oldGC := debug.SetGCPercent(-1)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		mapped, mapRelease := make(chan struct{}, len(raw)), make(chan struct{})
		finished, release := make(chan error, len(raw)), make(chan struct{})
		var workers sync.WaitGroup
		for i := range raw {
			workers.Go(func() {
				free, err := stage.gate.Acquire(ctx, time.Time{}, strconv.Itoa(i))
				if err != nil {
					mapped <- struct{}{}
					finished <- err
					return
				}
				defer free()
				processing, cancel := context.WithCancel(ctx)
				defer cancel()
				arrived := false
				checkpoint := func() {
					if arrived {
						return
					}
					arrived = true
					mapped <- struct{}{}
					<-mapRelease
					cancel() // stop real publication, never fake its acknowledgement
				}
				processing = context.WithValue(processing, memoryProofCheckpointKey{}, checkpoint)
				body := raw[i]
				var projected contracts.Envelope
				if stage.pending {
					projected, err = cilane.Envelope(shape.Event, memoryProofID(3, i), body)
					if errors.Is(err, cilane.ErrUnprojectable) {
						err = nil
					}
				} else {
					d := intaketest.Delivery(shape.Route, memoryProofID(3, i), body)
					d.Event = shape.Event
					visited := 0
					joined, mapErr := processor.MapForMemoryProof(processing, p, d, stage.code, free, func(o contracts.CIObservation) error {
						visited++
						runtime.KeepAlive(o)
						return nil
					})
					// Once the actual mapping hook was reached, cancellation
					// deliberately prevents publication/validation succeeding.
					// A decoder failure before that hook remains a test error.
					if !arrived {
						err = mapErr
					}
					if shape.Kind == "PR array" {
						expected := bytes.Count(body, []byte(`{"number":0}`))
						if shape.Event == "workflow_run" && joined != 2*expected-1 {
							err = fmt.Errorf("joined %d bytes for %d workflow PR entries", joined, expected)
						}
						if shape.Event != "workflow_run" && visited != expected {
							err = fmt.Errorf("visited %d of %d required PR entries", visited, expected)
						}
					}
				}
				checkpoint() // a legitimate early mapper gate still retains decoded input
				finished <- err
				<-release
				runtime.KeepAlive(body)
				runtime.KeepAlive(projected)
			})
		}
		for range raw {
			<-mapped
		}
		active := stage.gate.Active()
		memoryProofMemory(&read)
		close(mapRelease)
		var decodeErr error
		for range raw {
			decodeErr = errors.Join(decodeErr, <-finished)
		}
		runtime.ReadMemStats(&after)
		memoryProofMemory(&read)
		close(release)
		workers.Wait()
		debug.SetGCPercent(oldGC)
		if active != stage.gate.Limit() {
			return read, fmt.Errorf("%s actual mapping-hook occupancy=%d want=%d", stage.name, active, stage.gate.Limit())
		}
		peak := rawBytes + after.TotalAlloc - before.TotalAlloc
		read.Decode[stage.name] = peak
		if shape.Kind == "unused" {
			bound := uint64(len(raw)) * (4*uint64(shape.Size) + (1 << 20))
			if peak > bound {
				return read, fmt.Errorf("unused-container raw+decode/map=%d exceeds 4B+1MiB per admitted slot=%d", peak, bound)
			}
		}
		if decodeErr != nil {
			return read, decodeErr
		}
	}
	return read, nil
}

func memoryProofVerifyListing(t *testing.T, rig *proctest.Rig, base string, want int) {
	t.Helper()
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/admin/held", nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	decoder := json.NewDecoder(response.Body)
	token, err := decoder.Token()
	require.NoError(t, err)
	require.Equal(t, json.Delim('['), token)
	count := 0
	for decoder.More() {
		var got held.Record
		require.NoError(t, decoder.Decode(&got))
		key := held.Key(intaketest.Identity(t, got.Delivery.Route, got.Delivery.SenderID, got.Delivery.Digest))
		entry, err := kv.Get(key)
		require.NoError(t, err)
		var stored held.Record
		require.NoError(t, gob.NewDecoder(bytes.NewReader(entry.Value())).Decode(&stored))
		require.Equal(t, stored.Reason, got.Reason, "reason at %s", key)
		require.Equal(t, stored.Tries, got.Tries, "tries at %s", key)
		require.True(t, stored.NextTry.Equal(got.NextTry), "next_try at %s", key)
		storedDelivery, listedDelivery := stored.Delivery, got.Delivery
		require.True(t, storedDelivery.Received.Equal(listedDelivery.Received), "received at %s", key)
		storedDelivery.Received, listedDelivery.Received = time.Time{}, time.Time{}
		require.True(t, reflect.DeepEqual(storedDelivery, listedDelivery), "every delivery field at %s: stored=%+v listed=%+v", key, storedDelivery, listedDelivery)
		count++
	}
	token, err = decoder.Token()
	require.NoError(t, err)
	require.Equal(t, json.Delim(']'), token)
	require.ErrorIs(t, decoder.Decode(new(any)), io.EOF)
	require.Equal(t, want, count, "complete streamed listing")
}

func memoryProofStoredCount(t *testing.T, rig *proctest.Rig) int {
	t.Helper()
	// STREAM state can include delete markers; independent live enumeration
	// uses the production streaming walker, never an in-process slice.
	count := 0
	client, err := bus.Connect([]string{rig.URL}, bus.WithName("memory proof driver count"), bus.WithStreamMessageReads())
	require.NoError(t, err)
	defer client.Close()
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
	require.NoError(t, err)
	state, err := kv.ReadStreamState(t.Context())
	require.NoError(t, err)
	for _, route := range delivery.Routes() {
		require.NoError(t, kv.VisitStoredKeys(t.Context(), string(route)+".>", state.LastSeq, func(key string) error {
			_, err := kv.GetFromLeader(t.Context(), key)
			if errors.Is(err, nats.ErrKeyNotFound) {
				return nil
			}
			if err == nil {
				count++
			}
			return err
		}))
	}
	return count
}

func memoryProofPut(t *testing.T, rig *proctest.Rig, r held.Record, body []byte) {
	t.Helper()
	if r.Delivery.Object != "" {
		objects, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
		require.NoError(t, err)
		_, err = objects.PutBytes(r.Delivery.Object, body)
		require.NoError(t, err)
	}
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	_, err = kv.Put(held.Key(intaketest.Identity(t, r.Delivery.Route, r.Delivery.SenderID, r.Delivery.Digest)), memoryProofEncode(t, r))
	require.NoError(t, err)
}

// These are the processor's existing mapped workload bodies: GitHub maps to
// two envelopes and the CI lane, Slack to one envelope, each padded by a field
// no mapper reads. Every generated byte is built here in the driver.
func memoryProofWorkBody(t *testing.T, route delivery.Route, id string, size int) (string, []byte) {
	t.Helper()
	if route == delivery.Slack {
		return "event_callback", materializationBody(t, route, id, size)
	}
	return twoEnvelopesEvent, materializationBody(t, route, id, size)
}

func memoryProofSend(t *testing.T, rig *proctest.Rig, route delivery.Route, id string, size int) {
	t.Helper()
	event, body := memoryProofWorkBody(t, route, id, size)
	d := memoryProofRecord(route, id, event, body, time.Time{}).Delivery
	// Message validates the full body even for object-backed deliveries.
	d.Body = body
	if d.Object != "" {
		objects, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
		require.NoError(t, err)
		_, err = objects.PutBytes(d.Object, body)
		require.NoError(t, err)
	}
	msg, err := d.Message()
	require.NoError(t, err)
	_, err = rig.JS.PublishMsg(msg, nats.Context(t.Context()))
	require.NoError(t, err)
}

func memoryProofAwait(t *testing.T, child *memoryProofChild, what string, ok func(memoryProofReading) bool) memoryProofReading {
	t.Helper()
	return testwait.Until(t, what, func() (memoryProofReading, bool) {
		read := child.ask(t, memoryProofCommand{Op: "status"})
		return read, ok(read)
	})
}

func memoryProofOccupancy(t *testing.T, rig *proctest.Rig, child *memoryProofChild, population int) {
	t.Helper()
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	first, err := kv.Get("github." + bus.SenderToken(memoryProofID(0, 0)))
	require.NoError(t, err)
	// Both complete fills were calibrated first. Reserve sixteen MiB for
	// current work, using the actual encoded length rather than an N guess.
	remove := (16<<20)/len(first.Value()) + 1
	require.Less(t, remove, population)
	for i := population - remove; i < population; i++ {
		require.NoError(t, kv.Purge("github."+bus.SenderToken(memoryProofID(0, i))))
	}
	for phase, inline := range []bool{false, true} {
		oldest := map[delivery.Route]string{}
		for _, route := range delivery.Routes() {
			ids := make([]string, 500)
			for i := range ids {
				ids[i] = memoryProofID(2, int(route[0])*1000+i)
			}
			slices.SortFunc(ids, func(a, b string) int { return strings.Compare(bus.SenderToken(a), bus.SenderToken(b)) })
			oldest[route] = ids[0]
			for ordinal, id := range ids {
				size := 1024
				if ordinal < held.ConcurrentTriesPerRoute {
					size = 25 << 20
					if route == delivery.Slack {
						size = 1 << 20
					}
					if inline {
						size = delivery.InlineLimit
					}
				}
				event, body := memoryProofWorkBody(t, route, id, size)
				memoryProofPut(t, rig, memoryProofRecord(route, id, event, body, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)), body)
			}
		}
		child.ask(t, memoryProofCommand{Op: "boot"})
		for _, route := range delivery.Routes() {
			point := memoryProofPoint(route, admission.Held)
			memoryProofAwait(t, child, "all eight held workers queued on "+string(route), func(r memoryProofReading) bool { return r.Waiting[point] == held.ConcurrentTriesPerRoute })
		}
		child.ask(t, memoryProofCommand{Op: "resume"})
		repair := fillCIEvents(t, rig)
		for lane, route := range delivery.Routes() {
			bound := rig.Durable(t, route).Config.MaxAckPending
			for i := range bound + 1 {
				size := delivery.InlineLimit
				limit := admission.IncomingGitHubLimit
				if route == delivery.Slack {
					limit = admission.IncomingSlackLimit
				}
				if !inline && i < limit {
					size = 25 << 20
					if route == delivery.Slack {
						size = 1 << 20
					}
				}
				memoryProofSend(t, rig, route, memoryProofID(4+phase*10+lane, i), size)
			}
		}
		for point, limit := range materializationLimits() {
			key := memoryProofPoint(point.route, point.stage)
			memoryProofAwait(t, child, "body-read occupancy "+key, func(r memoryProofReading) bool { return r.Reads[key] == limit })
		}
		child.ask(t, memoryProofCommand{Op: "open-read"})
		for point, limit := range materializationLimits() {
			key := memoryProofPoint(point.route, point.stage)
			memoryProofAwait(t, child, "decode/map occupancy "+key, func(r memoryProofReading) bool { return r.Mapped[key] == limit })
		}
		for _, stage := range []admission.Stage{admission.Incoming, admission.Held} {
			child.ask(t, memoryProofCommand{Op: "open-mapped", Point: memoryProofPoint(delivery.Slack, stage)})
		}
		memoryProofAwait(t, child, "all eight maximum-size Slack held workers publishing", func(r memoryProofReading) bool {
			return r.Network[string(delivery.Slack)] == held.ConcurrentTriesPerRoute
		})
		child.ask(t, memoryProofCommand{Op: "open-network", Point: string(delivery.Slack)})
		slackTotal := int64(500 + rig.Durable(t, delivery.Slack).Config.MaxAckPending + 1)
		memoryProofAwait(t, child, "Slack initial work processed under saturated GitHub", func(r memoryProofReading) bool { return r.Processed["slack"] == slackTotal })
		start := time.Now()
		memoryProofSend(t, rig, delivery.Slack, memoryProofID(6+phase, 0), delivery.InlineLimit)
		progress := memoryProofAwait(t, child, "new Slack delivery progresses under saturated GitHub", func(r memoryProofReading) bool { return r.Processed["slack"] == slackTotal+1 })
		require.LessOrEqual(t, time.Since(start), 5*time.Second)
		require.Equal(t, admission.IncomingGitHubLimit, progress.Mapped["github/incoming"])
		require.Equal(t, admission.HeldGitHubLimit, progress.Mapped["github/held"])
		child.ask(t, memoryProofCommand{Op: "open-mapped", Point: "github/held"})
		memoryProofAwait(t, child, "all eight maximum-size GitHub held workers publishing", func(r memoryProofReading) bool {
			return r.Network[string(delivery.GitHub)] == held.ConcurrentTriesPerRoute
		})
		child.ask(t, memoryProofCommand{Op: "open-network", Point: string(delivery.GitHub)})
		child.ask(t, memoryProofCommand{Op: "open-mapped", Point: "github/incoming"})
		githubTotal := int64(500 + rig.Durable(t, delivery.GitHub).Config.MaxAckPending + 1)
		memoryProofAwait(t, child, "one thousand due records and durable-bounded incoming work processed", func(r memoryProofReading) bool {
			return r.Processed["github"] == githubTotal && r.Processed["slack"] == slackTotal+1
		})
		for _, route := range delivery.Routes() {
			for i := range 500 {
				_, err := kv.Get(string(route) + "." + bus.SenderToken(memoryProofID(2, int(route[0])*1000+i)))
				require.ErrorIs(t, err, nats.ErrKeyNotFound, "each maximum-size oldest-due record and every remaining retry must progress")
			}
		}
		testwait.Until(t, "pending-CI durable contains failed-lane copies", func() (int, bool) {
			info, err := rig.JS.ConsumerInfo(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable)
			require.NoError(t, err)
			n := info.NumAckPending + int(info.NumPending)
			return n, n > 0
		})
		repair()
		child.ask(t, memoryProofCommand{Op: "advance", Count: int(pending.ProbeInterval/time.Second) + 1})
		testwait.Until(t, "pending-CI recovers and drains without stopping either route", func() (int, bool) {
			info, err := rig.JS.ConsumerInfo(bus.IntakeCIPendingStream, bus.IntakeCIPendingDurable)
			require.NoError(t, err)
			n := info.NumAckPending + int(info.NumPending)
			return n, n == 0
		})
		read := child.ask(t, memoryProofCommand{Op: "status"})
		for lane, route := range delivery.Routes() {
			require.Equal(t, string(route)+"."+bus.SenderToken(oldest[route]), read.FirstKeys[lane], "the maximum-size oldest-due record must be admitted first")
		}
		t.Logf("simultaneous occupancy phase=%d: %s", phase, memoryProofJSON(read))
		child.ask(t, memoryProofCommand{Op: "stop"})
	}
}

func memoryProofAllDue(t *testing.T, rig *proctest.Rig, child *memoryProofChild) {
	t.Helper()
	client, err := bus.Connect([]string{rig.URL}, bus.WithName("memory proof external all-due generator"), bus.WithStreamMessageReads())
	require.NoError(t, err)
	defer client.Close()
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
	require.NoError(t, err)
	state, err := kv.ReadStreamState(t.Context())
	require.NoError(t, err)
	count := 0
	due := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, route := range delivery.Routes() {
		require.NoError(t, kv.VisitStoredKeys(t.Context(), string(route)+".>", state.LastSeq, func(key string) error {
			entry, err := kv.GetFromLeader(t.Context(), key)
			if errors.Is(err, nats.ErrKeyNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			var record held.Record
			if err := gob.NewDecoder(bytes.NewReader(entry.Value())).Decode(&record); err != nil {
				return err
			}
			record.NextTry = due
			_, err = kv.Legacy().Update(key, memoryProofEncode(t, record), entry.Revision())
			if err == nil {
				count++
			}
			return err
		}))
	}
	require.Positive(t, count, "all-due case must cover the remaining full population")
	read := child.ask(t, memoryProofCommand{Op: "all-due", Count: count})
	require.Zero(t, read.Count, "complete all-records-due-together drain")
	require.EqualValues(t, count, read.Processed["github"]+read.Processed["slack"])
	require.Empty(t, read.OrderErrors, "all-due scheduling must preserve oldest-due order without a full due window")
	require.LessOrEqual(t, read.Layout.Retained(), held.IndexMemoryUpperBound(count))
	require.Zero(t, memoryProofStoredCount(t, rig), "every due record must make durable progress")
	t.Logf("all due together: initial=%d final=%s", count, memoryProofJSON(read))
}

func memoryProofFailedScanChurn(t *testing.T, rig *proctest.Rig, child *memoryProofChild) memoryProofReading {
	t.Helper()
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		round, err := strconv.Atoi(request.URL.Query().Get("round"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		switch request.URL.Query().Get("op") {
		case "record":
			i, err := strconv.Atoi(request.URL.Query().Get("i"))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			route := delivery.GitHub
			if i%2 != 0 {
				route = delivery.Slack
			}
			id := memoryProofID(100+round, i)
			event, body := "ping", memoryProofSized(1024, `{"churn":"`, "x", `"}`)
			r := memoryProofRecord(route, id, event, body, time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC))
			if err := gob.NewEncoder(w).Encode(r); err != nil {
				t.Errorf("encode external churn record: %v", err)
			}
		case "remove", "remove-last":
			start, end := 1, 1000
			if request.URL.Query().Get("op") == "remove-last" {
				start, end = 0, 1
			}
			for i := start; i < end; i++ {
				route := delivery.GitHub
				if i%2 != 0 {
					route = delivery.Slack
				}
				if err := kv.Purge(string(route) + "." + bus.SenderToken(memoryProofID(100+round, i))); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
			_, _ = io.WriteString(w, "ok")
		default:
			http.Error(w, "unknown churn operation", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	read := child.ask(t, memoryProofCommand{Op: "churn", Count: 20, Point: server.URL})
	for _, round := range read.Churn {
		require.Equal(t, 1000, round.Changes)
		require.Zero(t, round.Live)
		if round.Retained > int64(round.Bound) {
			t.Errorf("failed-scan round %d retained=%d exceeds live=%d plus current-round changes=%d bound=%d (not lifetime writes)", round.Round, round.Retained, round.Live, round.Changes, round.Bound)
		}
	}
	require.Len(t, read.Churn, 20)
	return read
}

func (c *memoryProofComponent) churn(ctx context.Context, rounds int, base string) (memoryProofReading, error) {
	read := memoryProofReading{}
	kv, err := bus.OpenKeyValue(ctx, c.client.Connection(), c.client.JS(), bus.IntakeHeldBucket)
	if err != nil {
		return read, err
	}
	if err := memoryProofAccess.Warm(ctx, kv); err != nil {
		return read, err
	}
	read.Baseline = memoryProofHeap()
	store, err := held.Open(kv, nil)
	if err != nil {
		return read, err
	}
	request := func(round int, op string, i int) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"?round="+strconv.Itoa(round)+"&op="+op+"&i="+strconv.Itoa(i), nil)
		if err != nil {
			return nil, err
		}
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		if response.StatusCode != http.StatusOK {
			_ = response.Body.Close()
			return nil, fmt.Errorf("external churn %s: HTTP %d", op, response.StatusCode)
		}
		return response, nil
	}
	remove := func(round int, op string) error {
		response, err := request(round, op, 0)
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, response.Body)
		return errors.Join(err, response.Body.Close())
	}
	for round := 1; round <= rounds; round++ {
		var survivor held.Record
		for i := range 1000 {
			response, err := request(round, "record", i)
			if err != nil {
				return read, err
			}
			var r held.Record
			err = gob.NewDecoder(response.Body).Decode(&r)
			err = errors.Join(err, response.Body.Close())
			if err != nil {
				return read, err
			}
			if i == 0 {
				survivor = r
			}
			created, err := store.Hold(ctx, r.Delivery, r.Reason)
			if err != nil || !created {
				return read, fmt.Errorf("round %d Hold %d: created=%t err=%v", round, i, created, err)
			}
		}
		scan, cancel := context.WithCancel(ctx)
		var removalErr error
		memoryProofAccess.AfterDecode(store, func(uint64, uint64) { removalErr = remove(round, "remove"); cancel() })
		err := memoryProofAccess.Refresh(scan, store)
		cancel()
		memoryProofAccess.AfterDecode(store, nil)
		if removalErr != nil {
			return read, removalErr
		}
		if !errors.Is(err, context.Canceled) {
			return read, fmt.Errorf("failed-scan round %d did not cancel: %v", round, err)
		}
		// Recover the one durable survivor, field for field, without a
		// successful scan that would prune a planted stale-entry fault.
		identity, err := delivery.NewIdentity(survivor.Delivery.Route, survivor.Delivery.SenderID, survivor.Delivery.Digest)
		if err != nil {
			return read, err
		}
		if err := store.SetNextTry(ctx, identity, survivor.NextTry); err != nil {
			return read, err
		}
		visited := 0
		if err := store.Visit(ctx, func(got held.Record) error {
			visited++
			if !reflect.DeepEqual(got.Delivery, survivor.Delivery) || got.Reason != survivor.Reason || got.Tries != 0 || !got.NextTry.Equal(survivor.NextTry) {
				return errors.New("failed scan lost complete durable survivor")
			}
			return nil
		}); err != nil {
			return read, err
		}
		if visited != 1 {
			return read, fmt.Errorf("round %d: live=%d want=1 before final removal", round, visited)
		}
		if err := remove(round, "remove-last"); err != nil {
			return read, err
		}
		live := 0
		if err := store.Visit(ctx, func(held.Record) error { live++; return nil }); err != nil {
			return read, err
		}
		retained := memoryProofHeap() - read.Baseline
		read.Churn = append(read.Churn, memoryProofChurn{Round: round, Live: live, Changes: 1000, Indexed: memoryProofAccess.Entries(store), Retained: retained, Bound: held.IndexMemoryUpperBound(live + 1000)})
	}
	runtime.KeepAlive(store)
	return read, nil
}

func memoryProofAccount(t *testing.T, fills []memoryProofReading, decode map[string]uint64, observed memoryProofReading) {
	t.Helper()
	inline, object := held.MinimumEncodedRecordBytes()
	storedInline, storedObject := held.MinimumStoredRecordBytes()
	population := held.MaximumHeldPopulation(memoryProofBucketBytes)
	if want := uint64(memoryProofBucketBytes) / min(storedInline, storedObject); population != want {
		t.Errorf("maximum population=%d want floor(bucket/stored-minimum)=%d", population, want)
	}
	var encoded, materialized uint64
	for _, read := range fills {
		encoded, materialized = max(encoded, read.Encoded), max(materialized, read.Materialized)
	}
	index := held.IndexMemoryUpperBound(int(population))
	// The shared one-sided bound already covers the index slots and heaps.
	// Refresh overhead adds only the two bounded key-page walks, decoded
	// records, and old storage during one shard growth per route (2/256).
	empty := held.DeriveIndexMemory(nil, [2]int{}, true)
	refresh := (empty.RefreshBound(100000, encoded, materialized) - empty.Retained()) + index/128
	decodeTotal := uint64(0)
	for _, point := range []string{"github/incoming", "github/held", "slack/incoming", "slack/held", "github/pending-ci"} {
		bytes, ok := decode[point]
		if !ok || bytes == 0 {
			t.Errorf("missing measured decode peak for production admission stage %s", point)
		}
		decodeTotal += bytes
	}
	type accountingTerm struct {
		Name, Kind string
		Bytes      uint64
	}
	terms := []accountingTerm{
		{"held index at conservative maximum population", "shared layout-derived upper bound", index},
		{"in-place refresh, page/record decode and old-array growth", "shared refresh derivation plus conservative full-index growth allowance", refresh},
		{"simultaneous raw bodies and worst-shape decode/map across all production gates", "sum of isolated no-GC measured stage maxima", decodeTotal},
		{"envoy_ci_state, 877,000 heads", "specification conservative cache bound, not a new measurement", memoryProofCIState},
		{"envoy_ci_evidence, 877,000 heads", "UNMEASURED (waits on INFRA-8376)", 0},
	}
	// Inline payloads can already be in unacknowledged NATS messages before
	// materialization admission. Waiting work is NOT zero-byte work.
	durableBuffers := uint64(1000+100) * (delivery.InlineLimit + 4096)
	terms = append(terms, accountingTerm{"incoming durable messages, sender metadata and progress contexts", "existing 1,000 GitHub + 100 Slack durable bounds, worst inline body plus 4 KiB per delivery", durableBuffers})
	clientBuffers := uint64(2*(8<<20) + (32 << 20))
	terms = append(terms, accountingTerm{"NATS client read/write/reconnect and subscription framing buffers", "conservative 48 MiB reservation, durable payloads charged separately", clientBuffers})
	stacks := max(uint64(64<<20), 2*observed.Stack+uint64(admission.IncomingGitHubLimit+admission.HeldGitHubLimit+admission.IncomingSlackLimit+admission.HeldSlackLimit+1)*(8<<20))
	terms = append(terms, accountingTerm{"runtime stacks, including overlapping recursive decoding", "twice observed stack system bytes plus 8 MiB per materializing worker; at least 64 MiB", stacks})
	runtimeBytes := max(uint64(64<<20), 2*observed.Runtime)
	terms = append(terms, accountingTerm{"runtime spans, caches, GC metadata and other runtime allocations", "twice measured runtime system allocations, at least 64 MiB", runtimeBytes})
	nonHeap := max(uint64(64<<20), 2*observed.NonHeap)
	terms = append(terms, accountingTerm{"non-heap OS/runtime and code reserve", "twice observed non-heap runtime bytes, at least 64 MiB; overlaps stack/runtime terms conservatively", nonHeap})
	heap := index + refresh + decodeTotal + memoryProofCIState + durableBuffers + clientBuffers
	gc := heap
	terms = append(terms, accountingTerm{"GC headroom and allocator span slack (GOGC=100)", "100% of conservative live-heap subtotal, independent of GOMEMLIMIT", gc})
	total := uint64(0)
	for _, term := range terms {
		total += term.Bytes
	}
	report := struct {
		MinimumInline, MinimumObject             uint64
		MinimumStoredInline, MinimumStoredObject uint64
		MaximumPopulation                        uint64
		Terms                                    []accountingTerm
		DecodePeaks                              map[string]uint64
		MeasuredProcess                          memoryProofReading
		KnownConservativeTotal, Limit, Shortfall uint64
		Complete                                 bool
	}{inline, object, storedInline, storedObject, population, terms, decode, observed, total, memoryProofLimit, 0, false}
	if total > memoryProofLimit {
		report.Shortfall = total - memoryProofLimit
	}
	t.Logf("memory accounting (bytes): %s", memoryProofJSON(report))
	for _, term := range terms {
		t.Logf("%-76s %15d B  %s", term.Name, term.Bytes, term.Kind)
	}
	t.Logf("combined known conservative bound=%d B; 70%% of 2 GiB=%d B; exact shortfall before unmeasured evidence=%d B; test-binary peak RSS=%d B (report-only, not compiled-processor cgroup evidence)", total, memoryProofLimit, report.Shortfall, observed.RSS)
	if total > memoryProofLimit {
		t.Errorf("conservative combined bound=%d B exceeds 70%% of 2 GiB=%d B by exactly %d B, before the unmeasured evidence-cache term", total, memoryProofLimit, total-memoryProofLimit)
	}
}

func memoryProofRefusedRetries(t *testing.T, rig *proctest.Rig, child *memoryProofChild) {
	t.Helper()
	kv, err := rig.JS.KeyValue(bus.IntakeHeldBucket)
	require.NoError(t, err)
	want := make(map[string]held.Record)
	for _, route := range delivery.Routes() {
		for i := range held.ConcurrentTriesPerRoute {
			id := memoryProofID(8, int(route[0])*1000+i)
			event, body := memoryProofWorkBody(t, route, id, delivery.InlineLimit)
			r := memoryProofRecord(route, id, event, body, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
			want[held.Key(intaketest.Identity(t, r.Delivery.Route, r.Delivery.SenderID, r.Delivery.Digest))] = r
			memoryProofPut(t, rig, r, body)
		}
	}
	info, err := rig.JS.StreamInfo(bus.Stream)
	require.NoError(t, err)
	config := info.Config
	config.MaxMsgs = int64(info.State.Msgs)
	require.Positive(t, config.MaxMsgs)
	_, err = rig.JS.UpdateStream(&config)
	require.NoError(t, err)
	defer func() { config.MaxMsgs = -1; _, err := rig.JS.UpdateStream(&config); require.NoError(t, err) }()
	child.ask(t, memoryProofCommand{Op: "boot"})
	child.ask(t, memoryProofCommand{Op: "open-read"})
	child.ask(t, memoryProofCommand{Op: "open-mapped"})
	child.ask(t, memoryProofCommand{Op: "open-network"})
	child.ask(t, memoryProofCommand{Op: "resume"})
	for key, original := range want {
		testwait.Until(t, "refused retry durably updated "+key, func() (int, bool) {
			entry, err := kv.Get(key)
			require.NoError(t, err)
			var got held.Record
			require.NoError(t, gob.NewDecoder(bytes.NewReader(entry.Value())).Decode(&got))
			require.True(t, reflect.DeepEqual(original.Delivery, got.Delivery), "refusal must keep every delivery field")
			require.Equal(t, original.Reason, got.Reason)
			return got.Tries, got.Tries > 0
		})
	}
	child.ask(t, memoryProofCommand{Op: "stop"})
}

// The fold's CI-state cache is an accounting term of its own. Counting each
// observation keeps 2,500 MiB of identical-head CI writes out of this case.
type memoryProofCI struct{ observed atomic.Int64 }

func (c *memoryProofCI) Record(context.Context, contracts.CIObservation) error {
	c.observed.Add(1)
	return nil
}
func (c *memoryProofCI) RecordSuite(context.Context, contracts.CIObservation) error {
	c.observed.Add(1)
	return nil
}

func (c *memoryProofComponent) allDue(ctx context.Context, count int) (memoryProofReading, error) {
	read := memoryProofReading{Processed: map[string]int64{}}
	logger := logging.NewWithWriter("all-due-memory-proof", io.Discard)
	registry := metrics.New()
	p, err := processor.New(processor.Config{Bus: c.client, Publisher: ghrename.Publishing(c.client, ghrename.Renames{}, logger), CI: &memoryProofCI{}, Hooks: proctest.HookList(), Holder: "all-due-memory-proof", Clock: clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)), Logger: logger, Metrics: registry})
	if err != nil {
		return read, err
	}
	var mu sync.Mutex
	var previous [2]string
	visited := 0
	processor.SetMaterializationHooksForTest(p, func(_ context.Context, _ admission.Stage, d delivery.Delivery) {
		identity, err := delivery.NewIdentity(d.Route, d.SenderID, d.Digest)
		if err != nil {
			panic(err)
		}
		key := held.Key(identity)
		lane := 0
		if d.Route == delivery.Slack {
			lane = 1
		}
		mu.Lock()
		defer mu.Unlock()
		if previous[lane] != "" && key < previous[lane] && len(read.OrderErrors) < 16 {
			read.OrderErrors = append(read.OrderErrors, fmt.Sprintf("%s read %s after %s", d.Route, key, previous[lane]))
		}
		previous[lane] = key
		visited++
		if visited%10000 == 0 {
			memoryProofMemory(&read)
		}
	}, nil)
	// Pass has one serial production dispatcher per route. It proves the
	// complete oldest-due order, retaining only a previous key per route;
	// the separate Run case proves all eight workers and admission overlap.
	report, err := processor.HeldTimerForTest(p).Pass(ctx)
	read.Count = memoryProofAccess.Entries(processor.HeldStoreForTest(p))
	read.Layout = memoryProofAccess.Layout(processor.HeldStoreForTest(p), processor.HeldTimerForTest(p))
	for _, route := range delivery.Routes() {
		read.Processed[string(route)] = intaketest.Count(registry, processor.ProcessedMetric, map[string]string{"route": string(route), "outcome": processor.Processed})
	}
	if err == nil && (!report.Leased || report.Tried != count || report.Published != count) {
		err = fmt.Errorf("all-due report=%+v want %d tried and published", report, count)
	}
	memoryProofMemory(&read)
	return read, err
}
