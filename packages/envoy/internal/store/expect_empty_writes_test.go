package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	claimStreamInfo = "STREAM.INFO"
	claimMessageGet = "STREAM.MSG.GET"
	claimToServer   = ""
)

const claimNoMessage = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`

func withSubjectGuardRequests(requests roleGuardRequests) OpenOption {
	return func(o *openOpts) { o.guardRequests = requests }
}

type claimGuardFixture struct {
	stream, subject string

	mu      sync.Mutex
	conn    *natsgo.Conn
	answers map[string][]string
	asked   []string
}

func (f *claimGuardFixture) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	var request struct {
		SubjectsFilter string `json:"subjects_filter"`
		LastBySubject  string `json:"last_by_subj"`
	}
	if err := json.Unmarshal(data, &request); err != nil {
		return nil, fmt.Errorf("decode the guard's request to %s: %w", subject, err)
	}
	var kind string
	switch {
	case subject == "$JS.API."+claimStreamInfo+"."+f.stream && request.SubjectsFilter == f.subject:
		kind = claimStreamInfo
	case subject == "$JS.API."+claimMessageGet+"."+f.stream && request.LastBySubject == f.subject:
		kind = claimMessageGet
	default:
		return nil, fmt.Errorf("the fixture answers stream %s's filtered info and last message of %s, not %s %s", f.stream, f.subject, subject, data)
	}
	f.mu.Lock()
	f.asked = append(f.asked, kind)
	answer := claimToServer
	if answers := f.answers[kind]; len(answers) > 0 {
		answer = answers[0]
		if len(answers) > 1 {
			f.answers[kind] = answers[1:]
		}
	}
	conn := f.conn
	f.mu.Unlock()
	if answer == claimToServer {
		return conn.RequestWithContext(ctx, subject, data)
	}
	return &natsgo.Msg{Subject: subject, Data: []byte(answer)}, nil
}

func (f *claimGuardFixture) askedFor(kind string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	asked := 0
	for _, each := range f.asked {
		if each == kind {
			asked++
		}
	}
	return asked
}

func claimSubject(role string) (stream, subject string) {
	return "KV_" + bus.RoleClaimBucket, "$KV." + bus.RoleClaimBucket + "." + role
}

func claimLeaderInfo(t *testing.T, stream, subject string) string {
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

func claimSeries(t *testing.T, registry *metrics.Registry, stream, writer string) (int64, bool) {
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
	t.Parallel()
	t.Run("A4", func(t *testing.T) {
		t.Parallel()
		const role, claimant = "guarded-claim", "ses_guarded_claimant"
		stream, subject := claimSubject(role)
		fixture := &claimGuardFixture{stream: stream, subject: subject, answers: map[string][]string{
			claimStreamInfo: {claimLeaderInfo(t, stream, subject)},
			claimMessageGet: {claimNoMessage},
		}}
		conn, cleanup := connectNATS(t)
		t.Cleanup(cleanup)
		registry := metrics.New()
		reg := openRegistry(t, conn, WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry)), withSubjectGuardRequests(fixture))
		if count, exported := claimSeries(t, registry, stream, "role_claim"); !exported || count != 0 {
			t.Fatalf("before any claim the series of the role claim's writer reads %d, exported %t; want it exported at 0", count, exported)
		}

		_, _, err := reg.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{SessionID: claimant, MachineID: "example-host", ClientInstanceID: roleClaimInstance, Role: role})
		if !errors.Is(err, bus.ErrUnreadableSubject) || bus.IsCASConflict(err) {
			t.Fatalf("a claim over a subject the leader lists and cannot read answered %v, want ErrUnreadableSubject and no conflict", err)
		}
		newest, err := reg.roles().ReadFromLeader(testwait.Context(t), role)
		if err != nil {
			t.Fatalf("read role %s's newest entry: %v", role, err)
		}
		if newest.Kind != bus.LeaderAbsent {
			t.Fatalf("role %s's newest entry is of kind %d at revision %d, want none: the claim was written over an unreadable subject", role, newest.Kind, newest.Revision)
		}
		if count, _ := claimSeries(t, registry, stream, "role_claim"); count != 1 {
			t.Fatalf("the series of the role claim's writer reads %d, want 1", count)
		}
	})
}
