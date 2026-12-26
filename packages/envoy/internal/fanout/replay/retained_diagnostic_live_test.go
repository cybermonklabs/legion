//go:build natslive

package replay_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/topology"
)

type retainedRouterTrace struct {
	index  int
	name   string
	sha256 string
}

func retainedRouterInput(t *testing.T, module string) retainedRouterTrace {
	t.Helper()
	switch module {
	case "restoreStreamsDirectRegisteredK2Row":
		return retainedRouterTrace{1, "trace_1.itf.json", "b122ef79ba4fc245d0fb0aaf598be0f40ec2df1267302dd5cb173827eb108115"}
	case "forcedRestartTrace":
		return retainedRouterTrace{0, "trace_0.itf.json", "1fa7edf0e38c11fa06fd3cdc8154dd75d04c84198a9b12a9c5893b0ff2cf845e"}
	case "restoreFanoutRow":
		return retainedRouterTrace{1, "trace_1.itf.json", "2d0f380b91cc39d684076499fdbb39f8e6bf665c2705d77b57beaeab0ea7e503"}
	default:
		t.Fatalf("retained router diagnostic refuses module %s", module)
		return retainedRouterTrace{}
	}
}

func retainedDiagnosticTraces(t *testing.T, module, directory string) []modelreplay.Trace {
	t.Helper()
	input := retainedRouterInput(t, module)
	path := filepath.Join(directory, input.name)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	got := hex.EncodeToString(digest[:])
	if got != input.sha256 {
		t.Fatalf("retained router input %s has SHA256 %s, want %s", path, got, input.sha256)
	}
	trace, err := modelreplay.ReadITF(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("read retained router input %s: %v", path, err)
	}
	trace.Name = input.name
	t.Logf("RETAINED_ROUTER_INPUT module=%s index=%d name=%s path=%s sha256=%s bytes=%d", module, input.index, input.name, path, got, len(raw))
	return []modelreplay.Trace{trace}
}

func TestARoutedRebuildKeepsEachIntermediateMailbox(t *testing.T) {
	for _, tc := range []struct {
		module  string
		through int
	}{
		{module: "restoreStreamsDirectRegisteredK2Row", through: 15},
		{module: "restoreFanoutRow", through: 11},
	} {
		t.Run(tc.module, func(t *testing.T) {
			all := traces(t, tc.module)
			i := slices.IndexFunc(all, func(trace modelreplay.Trace) bool { return trace.Name == "trace_1.itf.json" })
			if i < 0 {
				t.Fatal("the module supplied no trace_1.itf.json")
			}
			trace := all[i]
			states := traceStates(t, trace)
			if len(states) <= tc.through {
				t.Fatalf("%s has %d states, need state %d", trace.Name, len(states), tc.through)
			}
			rigs := newRigs(t, durableOf("router"))
			t.Run("1_"+trace.Name, func(t *testing.T) {
				replayStatesObserved(t, "router", trace.Name, states, tc.through, rigs.take(t), nil, func(r *replay, st modelState) {
					want := r.modelView(st)
					for _, c := range modelContexts {
						var entries []entry
						mailbox := r.w.mailbox(c)
						for _, m := range mailbox {
							if !r.baseline[m.seq] && m.kind != native.MarkerTerm {
								entries = append(entries, r.entryOf(st, c, m))
							}
						}
						got := weigh(entries)
						if !slices.Equal(want.mailboxes[c], got) {
							t.Errorf("%s state %d (%s): mailbox of %s: model %v, native %v; native messages %+v",
								trace.Name, st.index, st.action, c, want.mailboxes[c], got, mailbox)
						}
						for _, diff := range termMarkerDiffs(mailbox) {
							t.Errorf("%s state %d (%s): term markers of %s: %s", trace.Name, st.index, st.action, c, diff)
						}
					}
				})
			})
		})
	}
}

type retainedRouteAnswers struct {
	streamID string
	term     uint64
	target   uint64
	contains string
	answers  *testnats.RecordedAnswers
}

type retainedRouterConnection struct {
	id      int
	term    int
	conn    *natsgo.Conn
	proxy   *testnats.Proxy
	acks    *testnats.RecordedPublishes
	commits *testnats.RecordedAnswers
	copies  *testnats.RecordedAnswers
	targets []retainedRouteAnswers
}

type retainedRouterDiagnostic struct {
	t           *testing.T
	state       modelState
	phase       string
	sequence    uint64
	connections []*retainedRouterConnection
}

func newRetainedRouterDiagnostic(r *replay) *retainedRouterDiagnostic {
	return &retainedRouterDiagnostic{t: r.t, state: r.trace[0], phase: "setup"}
}

func (d *retainedRouterDiagnostic) write(kind string, value any) {
	d.t.Helper()
	d.sequence++
	data, err := json.Marshal(map[string]any{
		"event": d.sequence, "test": d.t.Name(), "state": d.state.index, "action": d.state.action,
		"phase": d.phase, "kind": kind, "value": value,
	})
	if err != nil {
		d.t.Logf("RETAINED_ROUTER_DIAGNOSTIC_ERROR kind=%s error=%q", kind, err)
		return
	}
	d.t.Logf("RETAINED_ROUTER_DIAGNOSTIC %s", data)
}

func (d *retainedRouterDiagnostic) observeConnection(term int, conn *natsgo.Conn, proxy *testnats.Proxy) {
	d.connections = append(d.connections, &retainedRouterConnection{
		id: len(d.connections) + 1, term: term, conn: conn, proxy: proxy,
		acks:    proxy.RecordPublishes("$JS.ACK."),
		commits: proxy.RecordAnswers(router.RouteSubject(0), `"step":"commit"`),
		copies:  proxy.RecordAnswers(router.RouteSubject(0), `"step":"copy"`),
	})
}

func (d *retainedRouterDiagnostic) connectionID(conn *natsgo.Conn) int {
	for _, observed := range d.connections {
		if observed.conn == conn {
			return observed.id
		}
	}
	return 0
}

func retainedRouterBoundary(before, after modelState) bool {
	switch after.action {
	case "restore", "restartOwner", "commitStep":
		return true
	case "rebuildStep":
		return before.fanout.rebuildTo > 0 && after.fanout.rebuildTo == 0
	default:
		return false
	}
}

func (d *retainedRouterDiagnostic) captureTurn(a *routerArm, term int) {
	value := map[string]any{"model_term": term, "arm_term": a.armTerm(term), "run_started": a.stops[term] != nil}
	if owner := a.owners[term]; owner != nil {
		value["owner_error"] = retainedDiagnosticError(owner.Err())
	}
	_, passing := a.passes[term]
	value["pass_in_flight"] = passing
	if clk := a.clocks[term]; clk != nil {
		now, armed := clk.Now(), clk.Armed()
		value["clock_now"], value["armed"] = now, armed
		value["next_turn_armed"] = slices.ContainsFunc(armed, now.Add(retryEvery).Equal)
	}
	d.write("existing_owner_turn_wait_returned", value)
}

func retainedDiagnosticError(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (d *retainedRouterDiagnostic) capture(r *replay, phase string) {
	d.phase = phase
	a := r.arm.(*routerArm)
	d.write("model_boundary", map[string]any{
		"owner_term": d.state.fanout.ownerTerm, "checkpoint": d.state.fanout.cpSeq, "acked": d.state.fanout.acked,
		"rebuild_at": d.state.fanout.rebuildAt, "rebuild_to": d.state.fanout.rebuildTo, "absorbed": r.absorbed,
	})
	identities := map[string]string{}
	for _, stream := range []string{bus.Stream, native.MailboxStream, stateStream} {
		s, err := r.w.ops.JetStream(stream).Stream(testnats.Context(r.t), stream)
		if err != nil {
			d.write("read_error", map[string]any{"stream": stream, "operation": "stream_info", "error": err.Error()})
			continue
		}
		info := s.CachedInfo()
		identities[stream] = info.Config.Metadata[bus.StreamIDMetadataKey]
		d.write("stream", map[string]any{"name": stream, "identity": identities[stream], "state": info.State, "created": info.Created})
		if stream == bus.Stream && phase == "before_action" && d.state.action == "commitStep" {
			d.observeCommitTargets(a, identities[stream], info.State.LastSeq)
			d.write("commit_target_observers", map[string]any{
				"stream_id": identities[stream], "router_term": a.router.Term(), "first_target": 0, "last_target": info.State.LastSeq,
			})
		}
	}
	d.write("identities", identities)
	for i, record := range r.records {
		value := map[string]any{"model": i + 1, "stream_id": record.identity, "source_seq": record.seq}
		if i < len(d.state.stream) {
			source := d.state.stream[i]
			value["kind"], value["context"], value["topic"], value["lost"] = source.kind, source.ctx, source.topic, source.lost
		}
		d.write("model_source", value)
	}
	for _, partition := range []uint32{0, listenerwire.RouterSlot} {
		key := listenerwire.CheckpointKey(partition)
		subject := "$KV." + topology.FanoutStateBucket + "." + key
		message, err := r.w.ops.Leader(stateStream).LastBySubject(testnats.Context(r.t), stateStream, subject)
		value := map[string]any{"key": key, "state_stream_id": identities[stateStream], "found": err == nil}
		if err != nil {
			if !errors.Is(err, bus.ErrNoMessage) {
				value["error"] = err.Error()
			}
		} else {
			value["revision"], value["message"], value["body"] = message.Sequence, message, string(message.Data)
			checkpoint, decodeErr := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](message.Data)
			value["decode_error"] = retainedDiagnosticError(decodeErr)
			if decodeErr == nil {
				value["source_stream_id"], value["source_seq"], value["open_rebuild"] = checkpoint.SourceStreamID, checkpoint.SourceSeq, checkpoint.OpenRebuild
			}
		}
		d.write("checkpoint", value)
	}
	consumer, err := r.w.ops.JetStream(bus.Stream).Consumer(testnats.Context(r.t), bus.Stream, r.w.durable.Durable)
	if err != nil {
		d.write("read_error", map[string]any{"durable": r.w.durable.Durable, "operation": "consumer", "error": err.Error()})
	} else if info, err := consumer.Info(testnats.Context(r.t)); err != nil {
		d.write("read_error", map[string]any{"durable": r.w.durable.Durable, "operation": "consumer_info", "error": err.Error()})
	} else {
		d.write("consumer", map[string]any{
			"stream_id": identities[bus.Stream], "stream": info.Stream, "durable": info.Name, "created": info.Created,
			"delivered": info.Delivered, "ack_floor": info.AckFloor, "num_ack_pending": info.NumAckPending,
			"num_redelivered": info.NumRedelivered, "num_pending": info.NumPending,
		})
	}
	d.write("router_arm_frontier", map[string]any{
		"stream_id": identities[bus.Stream], "routed": a.routed, "committed": a.committed, "held": a.held,
		"window": a.window, "counts": a.router.Counts(), "router_term": a.router.Term(),
		"frontier_scope": "replay bookkeeping; not router private copied, confirmedLast, or current window",
	})
	for _, c := range modelContexts {
		var markers []map[string]any
		for next := uint64(0); ; {
			message, err := r.w.ops.Leader(native.MailboxStream).NextBySubject(testnats.Context(r.t), native.MailboxStream, mailboxOf(r.t, c), next)
			if errors.Is(err, bus.ErrNoMessage) {
				break
			}
			if err != nil {
				d.write("read_error", map[string]any{"context": c, "operation": "mailbox_markers", "error": err.Error()})
				break
			}
			if kind := natsgo.Header(message.Header).Get(native.HeaderMarker); kind != "" {
				markers = append(markers, map[string]any{
					"kind": kind, "gap_kind": natsgo.Header(message.Header).Get(native.HeaderGapKind),
					"message": message, "body": string(message.Data),
				})
			}
			next = message.Sequence + 1
		}
		d.write("mailbox_markers", map[string]any{"context": c, "mailbox_stream_id": identities[native.MailboxStream], "markers": markers})
	}
	for _, term := range slices.Sorted(maps.Keys(a.owners)) {
		d.captureTurnSnapshot(a, term)
	}
	for _, observed := range d.connections {
		d.captureConnection(r, a, observed, identities[bus.Stream])
	}
	d.write("observation_boundary", map[string]string{
		"ack_payloads":             "unobservable: RecordPublishes exposes Subject and Header, not Data; subjects do not distinguish ACK from NAK",
		"router_private_frontiers": "unobservable: no read-only copied, confirmedLast, or current-window accessor; no probe route is sent",
		"commit_request_after":     "unobservable: RecordAnswers filters request bodies but exposes only answer Header and Data",
	})
	d.write("captured", phase)
}

func (d *retainedRouterDiagnostic) captureTurnSnapshot(a *routerArm, term int) {
	owner := a.owners[term]
	value := map[string]any{"model_term": term, "arm_term": a.armTerm(term), "owner_error": retainedDiagnosticError(owner.Err()), "run_started": a.stops[term] != nil}
	if clk := a.clocks[term]; clk != nil {
		now, armed := clk.Now(), clk.Armed()
		value["clock_now"], value["armed"] = now, armed
		value["next_turn_armed"] = slices.ContainsFunc(armed, now.Add(retryEvery).Equal)
	}
	d.write("owner_turn_snapshot", value)
}

func (d *retainedRouterDiagnostic) observeCommitTargets(a *routerArm, streamID string, tail uint64) {
	for _, observed := range d.connections {
		if observed.conn != a.rconn.conn {
			continue
		}
		for target := uint64(0); ; target++ {
			if !slices.ContainsFunc(observed.targets, func(record retainedRouteAnswers) bool {
				return record.streamID == streamID && record.term == a.router.Term() && record.target == target
			}) {
				body, err := json.Marshal(router.Route{Step: router.StepCommit, Term: a.router.Term(), StreamID: streamID, Seq: target})
				if err != nil {
					d.write("encode_error", map[string]any{"operation": "commit_target_filter", "error": err.Error()})
					return
				}
				prefix := strings.TrimSuffix(string(body), "}") + ","
				if target == 0 {
					prefix += `"after":`
				}
				for _, contains := range []string{string(body), prefix} {
					observed.targets = append(observed.targets, retainedRouteAnswers{
						streamID: streamID, term: a.router.Term(), target: target, contains: contains,
						answers: observed.proxy.RecordAnswers(router.RouteSubject(0), contains),
					})
				}
			}
			if target == tail {
				break
			}
		}
	}
}

func (d *retainedRouterDiagnostic) captureConnection(r *replay, a *routerArm, observed *retainedRouterConnection, sourceID string) {
	role := "owner"
	if observed.conn == a.rconn.conn {
		role = "router"
	}
	clientID, err := observed.conn.GetClientID()
	d.write("connection", map[string]any{
		"id": observed.id, "model_term_at_dial": observed.term, "role": role, "object": fmt.Sprintf("%p", observed.conn),
		"name": observed.conn.Opts.Name, "proxy": observed.proxy.URL(), "status": observed.conn.Status().String(),
		"client_id": clientID, "client_id_error": retainedDiagnosticError(err),
		"server_id": observed.conn.ConnectedServerId(), "server_url": observed.conn.ConnectedUrl(),
	})
	for i, publish := range observed.acks.Publishes() {
		seq, matches := acknowledgedSource(publish.Subject, r.w.durable.Durable)
		d.write("ack_publish", map[string]any{
			"connection": observed.id, "ordinal": i + 1, "subject": publish.Subject, "header": publish.Header,
			"source_stream_id_at_capture": sourceID, "durable": r.w.durable.Durable,
			"source_seq": seq, "selected_durable": matches, "payload_classification": "unobservable",
		})
	}
	for _, step := range []struct {
		name    string
		answers *testnats.RecordedAnswers
	}{{"commit", observed.commits}, {"copy", observed.copies}} {
		for i, answer := range step.answers.Answers() {
			d.write("route_answer", map[string]any{
				"connection": observed.id, "step": step.name, "ordinal": i + 1, "header": answer.Header, "body": string(answer.Data),
				"source_stream_id_at_capture": sourceID,
			})
		}
	}
	for _, target := range observed.targets {
		for i, answer := range target.answers.Answers() {
			d.write("commit_target_answer", map[string]any{
				"connection": observed.id, "stream_id": target.streamID, "router_term": target.term,
				"target": target.target, "request_contains": target.contains, "ordinal": i + 1,
				"header": answer.Header, "body": string(answer.Data),
			})
		}
	}
}
