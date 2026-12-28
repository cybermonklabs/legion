package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"gopkg.in/yaml.v3"
)

const (
	judgeTestStoreKey    = "test_store"
	judgeTestRunFilesKey = "test_run_files"
)

type madeCase struct {
	*madeRecord
	store                  judgeTestStore
	events, faults, drives jobj
	replay                 any
}

func made[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func madeJSON[T any](value any) T {
	var out T
	if err := json.Unmarshal(workloadRaw(value), &out); err != nil {
		panic(err)
	}
	return out
}

func madeFrom(file string) *madeCase {
	return &madeCase{madeRecord: made(newMadeRecord(committedRunFiles, file, testHarnessCommit, judgeTestRun)), store: judgeTestStore{}, events: jobj{}, faults: jobj{}, drives: jobj{}}
}

func once(build func() *madeCase) func() jobj {
	whole := sync.OnceValues(func() (jobj, []byte) {
		m := build().jobj()
		return m, judgeRecordJSON(m)
	})
	return func() jobj {
		m, data := whole()
		again := madeJSON[jobj](json.RawMessage(data))
		keepExact(again, m)
		again[judgeTestStoreKey] = maps.Clone(m[judgeTestStoreKey].(judgeTestStore))
		return again
	}
}

func keepExact(to, from jobj) {
	for i, step := range from["steps"].([]any) {
		for j, server := range step.(jobj)["servers"].([]any) {
			if stats, read := server.(jobj)["memstats"].(jobj); read {
				again := to["steps"].([]any)[i].(jobj)["servers"].([]any)[j].(jobj)["memstats"].(jobj)
				again["last_gc"], again["pause_end"] = stats["last_gc"], stats["pause_end"]
			}
		}
	}
}

func (c *madeCase) jobj() jobj {
	record := made(c.finish())
	record.Events, record.Faults, record.Drives, record.Replay = workloadRaw(c.events), workloadRaw(c.faults), workloadRaw(c.drives), workloadRaw(c.replay)
	m := madeJSON[jobj](record)
	for i, step := range c.steps {
		for j, server := range step.Servers {
			if server.MemStats != nil {
				stats := m["steps"].([]any)[i].(jobj)["servers"].([]any)[j].(jobj)["memstats"].(jobj)
				stats["last_gc"], stats["pause_end"] = server.MemStats.LastGC, server.MemStats.PauseEnd
			}
		}
	}
	m[judgeTestStoreKey] = c.store
	return m
}

func (c *madeCase) part(lines ...workloadEventLine) string {
	var data bytes.Buffer
	for _, line := range lines {
		data.Write(workloadRaw(line))
		data.WriteByte('\n')
	}
	name := fmt.Sprintf("events-%d.jsonl", len(c.record.EventParts))
	c.store[name] = data.Bytes()
	c.record.EventParts = append(c.record.EventParts, ObjectRef{Object: name, Bytes: uint64(data.Len()), SHA256: sha256Hex(data.Bytes()), ObjectGeneration: madeGeneration})
	return name
}

func (c *madeCase) answer(p *PhaseRecord, kind string, id uint64, started time.Time) workloadAnswer {
	return workloadAnswer{RequestID: id, StartedAt: started, At: started.Add(time.Millisecond), Kind: kind, Status: "200", MS: 1, Phase: &p.Name, Step: p.Step, Window: "steady"}
}

func (c *madeCase) answers(p *PhaseRecord) {
	var lines []workloadEventLine
	for i, summary := range []struct {
		kind string
		to   *AnswerSummary
	}{{"send_direct", &p.Answers.SendDirect}, {"send_role", &p.Answers.SendRole}, {"publish", &p.Answers.Publish}, {"webhook", &p.Answers.Webhook}} {
		answer := c.answer(p, summary.kind, uint64(i+1), p.RampEndAt.Add(time.Minute))
		lines = append(lines, workloadEventLine{answer.At, "request_answer", answer})
		*summary.to = AnswerSummary{LatencySummary: latencySummary([]float64{1}), ByStatus: map[string]int{"200": 1}}
	}
	p.RequestAnswers = &ObservationParts{Parts: []string{c.part(lines...)}, Count: len(lines)}
}

func (c *madeCase) event(p *PhaseRecord, started time.Time, fields jobj) []any {
	e := jobj{"phase": p.Name, "at_s": started.Sub(p.StartedAt).Seconds(), "started_at": started, "ended_at": started.Add(10 * time.Second),
		"params": jobj{}, "outcome": "made", "not_run_route": nil, "error": nil, "evidence": []any{}}
	maps.Copy(e, fields)
	return []any{e}
}

func (c *madeCase) register(p *PhaseRecord, session int, listener string, at time.Time) RegistrationTranscript {
	r := RegistrationTranscript{SessionID: madeSession(session), ListenerInstance: listener, ListenerAddr: "http://127.0.0.1", At: at, SentAt: at, Topics: []string{"notifications.team." + madeSession(session)}, Status: 200}
	p.Registrations = append(p.Registrations, r)
	return r
}

func (c *madeCase) receive(p *PhaseRecord, session int, listener, subject string, at time.Time) FrameTranscript {
	frame := p.Frames[len(p.Frames)-1]
	frame.SessionID, frame.ListenerInstance, frame.Subject, frame.StreamSeq = madeSession(session), listener, subject, frame.StreamSeq+1
	frame.StoredAt, frame.ReceivedAt, frame.AnsweredAt = at, at.Add(time.Millisecond), at.Add(time.Millisecond)
	frame.ReceiptAt = &frame.AnsweredAt
	p.Frames = append(p.Frames, frame)
	return frame
}

func madeEvents() *madeCase {
	c := madeFrom("runs/h-v-events.yaml")
	p := &c.phases[0]
	c.answers(p)
	at := func(minutes int) time.Time { return p.RampEndAt.Add(time.Duration(minutes) * time.Minute) }

	reconnect := at(5)
	var again []workloadEventLine
	for n := range madeSessions {
		listener := c.listeners()[n%2]
		r := c.register(p, n, listener, reconnect.Add(2*time.Second))
		again = append(again, workloadEventLine{reconnect.Add(10 * time.Second), "current_again", SessionTiming{SessionID: r.SessionID, ListenerInstance: listener, EventStartedAt: reconnect,
			Phase: &p.Name, Step: p.Step, OriginAt: new(reconnect.Add(time.Second)), RegisteredAt: &r.At, ObservedAt: &r.At, ThroughAt: reconnect.Add(10 * time.Second), MS: new(1000.0)}})
	}
	c.events["reconnect_all"] = c.event(p, reconnect, jobj{"step": *p.Step, "sessions": madeSessions, "reconnect_at": reconnect.Add(time.Second), "most_registrations_in_flight": madeSessions, "not_current": 0,
		"registered_again": latencySummary([]float64{1000, 1000, 1000, 1000}), "current_again": latencySummary([]float64{1000, 1000, 1000, 1000}), "timing_observations": ObservationParts{Parts: []string{c.part(again...)}, Count: madeSessions}})

	const slow, absent = 0, 1
	var slowed []MovedMessage
	for i := range 3 {
		frame := c.receive(p, slow, "machine-0-a", "notifications.team."+madeSession(slow), at(8))
		p.Frames[len(p.Frames)-1].ReceiptAt = new(frame.ReceivedAt.Add(time.Duration(i) * SlowRecipientInterval))
		slowed = append(slowed, madeStored(frame))
	}
	c.events["slow_recipients"] = c.event(p, at(8), jobj{"share": 0.1, "sessions": 1, "sessions_left_out": 0, "receipt_waits": latencySummary([]float64{10_000, 20_000}), "evidence": []EventEvidence{madeShown("messages_stored", at(8), slowed)}})
	c.events["absent_recipients"] = c.event(p, at(11), jobj{"share": 0.05, "sessions": 1, "sessions_left_out": 0, "evidence": []EventEvidence{madeShown("messages_stored", at(11),
		[]MovedMessage{{SessionID: madeSession(absent), Stored: StoredMessage{StreamSeq: 5000, Subject: "notifications.team." + madeSession(absent), StoredAt: at(11)}}})}})
	c.events["kill_nats_server"] = c.event(p, at(14), jobj{"server": "nats-2", "killed_at": at(14), "restarted_at": at(15), "stream_accepts_again_ms": 850.0, "server_serves_again_ms": 61500.0,
		"evidence": []EventEvidence{madeShown("nats_down", at(14), jobj{"server_id": "NFIRST"}), madeShown("nats_back", at(15), jobj{"server_id": "NSECOND"})}})

	const revoked = madeSessions
	c.register(p, revoked, "machine-0-a", at(16))
	last := map[string]time.Time{}
	for i, path := range []struct{ name, subject string }{
		{"direct", contracts.LegacyAgentSubject(madeSession(revoked))}, {"role", contracts.LegacyAgentSubject(madeSession(revoked))}, {"topic", "notifications.team." + madeSession(revoked)},
	} {
		last[path.name] = c.receive(p, revoked, "machine-0-a", path.subject, at(17).Add(time.Duration(i+1)*time.Second)).ReceivedAt
	}
	c.events["revoke_credential"] = c.event(p, at(17), jobj{"step": *p.Step, "sessions_left_out": 0, "sessions": []any{jobj{"session_id": madeSession(revoked), "revoked_at": at(17), "last_message_by_path": last}}, "evidence": []EventEvidence{
		madeShown("admitted_before", at(17), jobj{"session_id": madeSession(revoked), "servers": jobServers}), madeShown("admitted_after", at(17), jobj{"session_id": madeSession(revoked), "servers": []string{}})}})

	c.events["rolling_restart"] = c.event(p, at(20), jobj{"machine_id": "machine-0", "old_instance_id": "machine-0-a", "new_instance_id": "machine-0-b", "new_ready_at": at(20), "sigterm_at": at(20),
		"moved_sessions": 3, "most_registrations_in_flight": 3, "messages_after_move": 200, "unanswered_within_bound": 0})
	for _, session := range []int{0, 2, revoked} {
		c.register(p, session, "machine-0-b", at(20).Add(time.Second))
	}
	moved := c.receive(p, 2, "machine-0-b", "notifications.team."+madeSession(2), at(20).Add(3*time.Second))
	first(c.events["rolling_restart"])["evidence"] = []EventEvidence{madeShown("process_wait", at(20).Add(2*time.Second), jobj{}), madeShown("stored_after_old_process_ended", moved.StoredAt, []MovedMessage{madeStored(moved)})}

	kill := at(25)
	killed := kill.Add(time.Second)
	var ms []float64
	var next []workloadEventLine
	for i, session := range []int{1, 3} {
		c.register(p, session, "machine-0-b", kill.Add(2*time.Second))
		frame := c.receive(p, session, "machine-0-b", "notifications.team."+madeSession(session), kill.Add(time.Duration(3+i)*time.Second))
		ms = append(ms, float64(frame.ReceivedAt.Sub(killed))/float64(time.Millisecond))
		next = append(next, workloadEventLine{p.EndedAt, "next_delivery", SessionTiming{SessionID: frame.SessionID, ListenerInstance: frame.ListenerInstance, EventStartedAt: kill, Phase: &p.Name, Step: p.Step,
			OriginAt: &killed, ObservedAt: new(frame.ReceivedAt), ThroughAt: p.EndedAt, MS: new(ms[i]), StreamSeq: new(frame.StreamSeq), StoredAt: new(frame.StoredAt)}})
	}
	c.events["kill_delivering_replica"] = c.event(p, kill, jobj{"step": *p.Step, "machine_id": "machine-1", "instance_id": "machine-1-a", "killed_at": killed, "moved_sessions": 2, "most_registrations_in_flight": 2,
		"messages_after_move": 200, "next_delivery": latencySummary(slices.Clone(ms)), "no_delivery": 0, "timing_observed_through_at": p.EndedAt,
		"timing_observations": ObservationParts{Count: len(next), Parts: []string{c.part(next...)}}})

	p.count(len(p.Frames)+1, len(p.Frames)+1)
	return c
}

func (c *madeCase) drive(p *PhaseRecord, name string, reads, extra jobj) {
	build := testHarnessCommit
	if starts := driveStarts[name]; len(starts) > 0 {
		own, _ := buildFor(c.run.Builds, starts[0], name)
		build = own.revision()
	}
	at := p.RampEndAt.Add(time.Minute)
	var recorded []any
	for _, read := range slices.Sorted(maps.Keys(reads)) {
		recorded = append(recorded, jobj{"name": read, "at": at, "value": reads[read], "object": nil})
	}
	d := c.event(p, at, jobj{"build": build, "reads": recorded})[0].(jobj)
	for i, e := range c.run.Run.Phases[0].Events {
		if e.Event == name {
			d["params"] = nonNilMap(c.run.Run.Phases[0].Events[i].Params)
		}
	}
	maps.Copy(d, extra)
	c.drives[name] = []any{d}
}

func madeDriveLog(drive string) DriveLogMatch {
	return made(ParseDriveLog(drive, made(os.ReadFile(filepath.Join("testdata", "captured", "drive-logs", drive+".txt")))))
}

func madeLaneLine(msg, text string, at time.Duration) DriveLogLine {
	attrs := map[string]string{"error": text}
	if msg != asyncErrorLine {
		attrs["time"] = judgeT0.Add(at).Format(time.RFC3339Nano)
	}
	return DriveLogLine{Line: int(at / time.Second), Level: "WARN", Msg: msg, Attrs: attrs}
}

func madeDrives(file string) *madeCase {
	c := madeFrom(file)
	p := &c.phases[0]
	params := map[string]any{}
	for _, e := range c.run.Run.Phases[0].Events {
		if e.Event == "interest_registration" {
			params = e.Params
		}
	}
	topics, bytes := made(eventCount(params, "topics", 302)), made(eventCount(params, "total_bytes", 1048000))
	lanes := []DriveLogLine{
		madeLaneLine(asyncErrorLine, laneRevokedText, 11*time.Second), madeLaneLine(probeFailedLine, roleLaneInactive, 15*time.Second), madeLaneLine(recoveredLine, "", 45*time.Second),
		madeLaneLine(asyncErrorLine, laneRevokedText, 51*time.Second), madeLaneLine(asyncErrorLine, laneRefusedText, 79*time.Second),
		madeLaneLine(probeFailedLine, roleLaneInactive, 80*time.Second), madeLaneLine(probeFailedLine, roleLaneInactive, 109*time.Second), madeLaneLine(recoveredLine, "", 139*time.Second),
	}
	laneLog := made(judgeDriveLog("role_lane_refused_revoked", lanes))
	all := map[string]func(){
		"interest_registration": func() {
			c.drive(p, "interest_registration", jobj{
				"answers":                        []any{jobj{"request": "register", "status": 200, "at": jt(0)}, jobj{"request": "heartbeat", "status": 200, "at": jt(0)}, jobj{"request": "remove_interest", "status": 200, "at": jt(0)}},
				"interest_record":                InterestRecordRead{Topics: topics, TopicsBytes: bytes, RecordBytes: bytes + 300, Generation: "G", Chunks: 2},
				"interest_keys_after_register":   jlist("=chunk.G.0", "=chunk.G.1", "load-drive-interest"),
				"interest_keys_after_heartbeat":  jlist("=chunk.H.0", "=chunk.H.1", "load-drive-interest"),
				"interest_keys_after_deregister": []any{},
				"claim_revisions":                jobj{"before_heartbeat": 4, "after_heartbeat": 5},
				"second_listener":                jobj{"listener": "machine-1-a", "topics": topics, "missing": 0},
				"log":                            madeDriveLog("interest_registration"),
			}, nil)
		},
		mentionDrive: func() {
			var programs []any
			for _, name := range driveStarts[mentionDrive] {
				build, _ := buildFor(c.run.Builds, name, mentionDrive)
				instance := map[string]string{programDispatch: "dispatch-a", programListener: "machine-0-a"}[name]
				if build.Drive != "" {
					instance = "own-" + name
				}
				programs = append(programs, jobj{"program": name, "instance_id": instance, "build": build.revision(), "own": build.Drive != ""})
			}
			c.drive(p, "held_first_delivery_mention", jobj{
				"order": []any{
					jobj{"step": "event_stored", "at": jt(1 * time.Second)}, jobj{"step": "event_delivery_held", "at": jt(2 * time.Second)},
					jobj{"step": "mention_stored", "at": jt(3 * time.Second)}, jobj{"step": "mention_waiting", "at": jt(78 * time.Second)},
					jobj{"step": "event_delivery_released", "at": jt(79 * time.Second)}, jobj{"step": "event_received", "at": jt(120 * time.Second)},
					jobj{"step": "mention_received", "at": jt(121 * time.Second)},
				},
				"programs":       programs,
				"held_delivery":  []any{jobj{"event_id": "dispatch-41", "at": jt(120 * time.Second)}},
				"stored_mention": []any{jobj{"event_id": "m1", "path": mentionSend, "sender": first(programs)["instance_id"], "at": jt(121 * time.Second)}},
				"log":            madeDriveLog("held_first_delivery_mention"),
			}, nil)
		},
		"role_holder_kill": func() {
			c.drive(p, "role_holder_kill", jobj{"deliveries_to_next_holder": jobj{"role": "load-role-0", "former_holder": "former", "next_holder": "next", "owed": jlist("e1"),
				"received": []any{jobj{"event_id": "e1", "receiver": "next", "at": jt(time.Minute)}}}, "log": madeDriveLog("role_holder_kill")}, nil)
		},
		handbackDrive: func() {
			reads := handbackTestReads()
			c.drive(p, handbackDrive, reads, reads)
			maps.Copy(first(c.drives[handbackDrive]), jobj{"handback_proxy": "stalling", "bytes_held_in_client_send_queue": true})
		},
		"role_lane_refused_revoked": func() {
			c.drive(p, "role_lane_refused_revoked", jobj{
				"grant_changes": []any{jobj{"change": laneGrantRevoked, "at": jt(10 * time.Second)}, jobj{"change": laneGrantRestored, "at": jt(20 * time.Second)},
					jobj{"change": laneGrantRefused, "at": jt(50 * time.Second)}, jobj{"change": laneGrantRestored, "at": jt(110 * time.Second)}},
				"lane_revoked": laneLog.Lines[laneRevokedRead], "lane_refused": laneLog.Lines[laneRefusedRead], "self_health_probe": laneLog.Lines[laneProbeRead], "rebind": laneLog.Lines[laneRebindRead],
				"log": laneLog,
			}, nil)
		},
		failedRequestsDrive: func() {
			c.drive(p, failedRequestsDrive, jobj{"requests": failedTestRequests()}, jobj{"requests": failedTestRequests()})
		},
		"resend_in_process": func() {
			c.drive(p, "resend_in_process", jobj{"answers": []any{
				jobj{"request": "team_publish", "status": 200, "event_id": "e1", "stored": true, "sent_at": jt(0), "at": jt(3 * time.Second)},
				jobj{"request": "captured_publish", "status": 503, "code": "maybe_stored", "retry_after": "1", "sent_at": jt(0), "at": jt(3 * time.Second)},
				jobj{"request": "team_publish_resend", "status": 200, "event_id": "e1", "duplicate": true, "stored": true, "sent_at": jt(time.Second), "at": jt(3 * time.Second)},
				jobj{"request": "captured_publish_resend", "status": 503, "code": "maybe_stored", "retry_after": "1", "sent_at": jt(time.Second), "at": jt(4 * time.Second)},
			}, "in_process": []any{
				jobj{"request": "team_publish", "message_id": "m1", "seen_at": jt(100 * time.Millisecond), "refused_at": jt(1100 * time.Millisecond)},
				jobj{"request": "captured_publish", "message_id": "m2", "seen_at": jt(100 * time.Millisecond), "refused_at": jt(1100 * time.Millisecond)},
			}}, nil)
		},
		"webhook_replay_in_process": func() {
			log := madeDriveLog("webhook_replay_in_process")
			c.drive(p, "webhook_replay_in_process", jobj{"answers": []any{
				jobj{"request": "webhook_delivery", "status": 200, "sent_at": jt(0), "at": jt(3 * time.Second)},
				jobj{"request": "webhook_replay", "status": 503, "sent_at": jt(500 * time.Millisecond), "at": jt(501 * time.Millisecond)},
				jobj{"request": "delivery_exception", "stored": true, "at": jt(0)},
			}, "in_process_lines": log.Lines["in_process_lines"], "log": log}, nil)
		},
		"undecodable_role_envelope": func() {
			c.drive(p, "undecodable_role_envelope", jobj{"stored_frames": jobj{"original": 5, "kept": []any{6}, "forwarded": []any{7}}, "session_copies": []any{},
				"kept_lane_copy": []any{jobj{"event_id": "e1", "receiver": "holder", "path": "forwarded", "stream_seq": 7, "at": jt(time.Minute)}}, "log": madeDriveLog("undecodable_role_envelope")}, nil)
		},
		"unreadable_role_frame_kept": func() {
			log := madeDriveLog("unreadable_role_frame_kept")
			c.drive(p, "unreadable_role_frame_kept", jobj{"kept_lane_error_line": log.Lines["kept_lane_error_line"], "log": log}, nil)
		},
	}
	for _, e := range c.run.Run.Phases[0].Events {
		if make, known := all[e.Event]; known {
			make()
		}
	}
	return c
}

func driveRecord(m jobj, drive string) jobj { return first(m["drives"].(jobj)[drive]) }

func driveReadOf(m jobj, drive, name string) jobj {
	for _, read := range driveRecord(m, drive)["reads"].([]any) {
		if read.(jobj)["name"] == name {
			return read.(jobj)
		}
	}
	panic("no read " + name + " of " + drive)
}

func madeBoundaries(p *PhaseRecord) faultBoundaries {
	return faultBoundaries{ArmedAt: &p.StartedAt, MeasuredFrom: &p.RampEndAt, WorkloadStoppedAt: &p.EndedAt, SettledAt: p.SettledAt, ComparisonCutAt: &p.ComparisonCutAt, RemovedAt: new(p.ComparisonCutAt.Add(time.Second))}
}

func madeShown(kind string, at time.Time, value any) EventEvidence {
	return EventEvidence{Kind: kind, At: at, Detail: string(workloadRaw(value))}
}

func madeStored(frame FrameTranscript) MovedMessage {
	return MovedMessage{SessionID: frame.SessionID, Stored: StoredMessage{StreamSeq: frame.StreamSeq, Subject: frame.Subject, StoredAt: frame.StoredAt}}
}

func madeDrop(deliveries, dropped int) *madeCase {
	c := madeFrom("runs/h-v-events-drop.yaml")
	p := &c.phases[0]
	c.answers(p)
	template := p.Frames[0]
	p.Frames = nil
	cut := faultCut{StreamID: template.StreamID, MeasuredFrom: p.RampEndAt, WorkloadStoppedAt: p.EndedAt, SettledAt: *p.SettledAt, ComparisonCutAt: p.ComparisonCutAt}
	discards := []StoredDiscard{}
	for i := range deliveries {
		frame := template
		session := i % 2
		frame.SessionID, frame.ListenerInstance, frame.Subject = madeSession(session), fmt.Sprintf("machine-%d-a", session), "notifications.team."+madeSession(session)
		frame.StreamSeq, frame.StoredAt = uint64(i+1), p.RampEndAt.Add(time.Duration(i)*time.Millisecond)
		frame.ReceivedAt, frame.AnsweredAt = frame.StoredAt.Add(time.Millisecond), frame.StoredAt.Add(time.Millisecond)
		frame.ReceiptAt = &frame.AnsweredAt
		owed := LostDelivery{SessionID: frame.SessionID, StreamSeq: frame.StreamSeq, Subject: frame.Subject, StoredAt: frame.StoredAt}
		cut.Stored = append(cut.Stored, StoredMessage{StreamSeq: owed.StreamSeq, Subject: owed.Subject, StoredAt: owed.StoredAt})
		cut.Eligible = append(cut.Eligible, owed)
		if i >= dropped {
			p.Frames = append(p.Frames, frame)
			continue
		}
		p.LostDeliveries = append(p.LostDeliveries, owed)
		discards = append(discards, StoredDiscard{InstanceID: frame.ListenerInstance, At: frame.ReceivedAt, MachineID: fmt.Sprintf("machine-%d", session), ProcessID: fmt.Sprint(41 + session), SessionID: frame.SessionID,
			StreamID: frame.StreamID, StreamSeq: frame.StreamSeq, Subject: frame.Subject, StoredAt: frame.StoredAt, Delivered: 1, AckSent: true})
	}
	p.count(deliveries, deliveries)
	cut.Frames, cut.Lost, cut.Counts = p.Frames, p.LostDeliveries, *p.Counts
	reconciliation := made(reconcileStoredDiscards(cut, discards))
	c.faults["drop_after_storage"] = c.event(p, p.StartedAt, jobj{"every": 100, "dropped": dropped, "discarded_attempts": dropped, "matched_lost": dropped, "discard_records": discards, "reconciliation": reconciliation,
		"lost": dropped, "lost_share": float64(dropped) / float64(deliveries), "fault_seen": true, "boundaries": madeBoundaries(p),
		"evidence": []EventEvidence{madeShown("stream_id", p.ComparisonCutAt, cut.StreamID), madeShown("stored_messages", p.ComparisonCutAt, cut.Stored), madeShown("eligible_deliveries", p.ComparisonCutAt, cut.Eligible)}})
	return c
}

func madeCountAtSend(excess int64) *madeCase {
	c := madeFrom("runs/h-v-events-count-at-send.yaml")
	p := &c.phases[0]
	c.answers(p)
	p.count(madeMessages+1, madeMessages+1)
	reads := map[string][]ListenerMetricsRead{}
	snapshots := []ObjectRef{}
	receipts := int64(len(p.Frames))
	for i, listener := range c.listeners() {
		counted := receipts / 2
		if i == 0 {
			counted += excess
		}
		for _, read := range []struct {
			name  string
			at    time.Time
			count int64
		}{{metricsStart, p.RampEndAt, 5}, {metricsAfter, p.EndedAt, 5 + counted}} {
			body := faultTestMetrics(read.count)
			ref := ObjectRef{Object: "metrics/" + listener + "-" + read.name + ".prom", Bytes: uint64(len(body)), SHA256: sha256Hex(body), ObjectGeneration: madeGeneration}
			c.store[ref.Object] = body
			snapshots = append(snapshots, ref)
			reads[read.name] = append(reads[read.name], ListenerMetricsRead{InstanceID: listener, AskedAt: read.at, At: read.at, Object: ref})
		}
	}
	c.faults["count_at_send"] = c.event(p, p.StartedAt, jobj{"absent_share": 0.1, "delivered_counter": jobj{"before": 10, "after": 10 + receipts + excess, "delta": receipts + excess}, "distinct_receipts": receipts, "excess": excess,
		"fault_seen": true, "snapshots": snapshots, "boundaries": madeBoundaries(p),
		"evidence": []EventEvidence{madeShown("metrics_"+metricsStart, p.RampEndAt, reads[metricsStart]), madeShown("metrics_"+metricsAfter, p.EndedAt, reads[metricsAfter])}})
	return c
}

func madeStoreFaults() *madeCase {
	c := madeFrom("runs/h-v-events-faults.yaml")
	const former, next, role = 0, 2, "load-role-0"
	for i := range c.phases {
		p := &c.phases[i]
		c.answers(p)
		at := p.RampEndAt.Add(5 * time.Minute)
		subject := "notifications.team." + madeSession(former)
		act := StoreFaultAct{Marker: "made", ActedAt: at, Target: madeSession(former), Sends: []FaultSend{{Session: madeSession(3), To: subject, Outcome: "accepted", Status: http.StatusOK, At: at}}}
		committed := StoreFaultCommitted{At: p.ComparisonCutAt}
		seq := p.Frames[len(p.Frames)-1].StreamSeq + 1
		told := func(seq uint64, subject string) FaultMessage {
			return FaultMessage{Send: new(0), StreamSeq: seq, Subject: subject, EventID: "event-0", SenderSession: madeSession(3), StoredAt: at}
		}
		received := func(session int, subject string) {
			c.receive(p, session, "machine-0-a", subject, at)
			p.Frames[len(p.Frames)-1].EventID = "event-0"
		}
		switch name := *p.Fault; name {
		case "lost_publish_answer":
			act.Sends[0].Outcome, act.Sends[0].Status = "unknown", 0
			act.ListenerStatus = &HopAnswer{Method: http.MethodPost, Path: publishRoute, ForwardedAt: at, Status: http.StatusOK, AnswerBytes: 40, AnsweredAt: &at, CutAt: at}
			act.Stored = []FaultMessage{told(seq, subject)}
			received(former, subject)
		case "paused_former_holder", "role_transfer_unread_mail":
			act.Role = role
			act.HoldersBefore, act.HoldersAfter = &RoleClaimRead{Role: role, Found: true, Holder: madeSession(former), At: at}, &RoleClaimRead{Role: role, Found: true, Holder: madeSession(next), At: at}
			act.Claim = &FaultClaim{Session: madeSession(next), Role: role, At: at, FormerHolderDisconnected: name == "paused_former_holder"}
			act.Unread = &SessionConsumerRead{Session: madeSession(former), Unread: 1, At: at}
			direct, kept, forward := contracts.LegacyAgentSubject(madeSession(former)), bus.KeptRoleSubject(role), contracts.LegacyAgentSubject(madeSession(next))
			act.Stored = []FaultMessage{told(seq, direct), told(seq+1, kept)}
			committed.Copies = []FaultMessage{told(seq+2, forward)}
			received(next, forward)
			p.Frames[len(p.Frames)-1].StreamSeq = seq + 2
		case "expired_or_restored_stream":
			lowered := at.Add(time.Second)
			act.Stored = []FaultMessage{told(seq, subject)}
			act.Resume = &FaultResume{StreamID: "made-stream", Seq: seq - 1}
			act.Expiry = &StreamExpiryRead{FirstSeqBefore: 1, FirstSeqAfter: seq + 1, Gone: []uint64{seq}, Remaining: []uint64{}, LoweredAt: lowered, ReadAt: lowered.Add(time.Second)}
			c.register(p, former, "machine-0-a", lowered.Add(30*time.Second))
			answer := &p.Registrations[len(p.Registrations)-1]
			answer.GapAnswer, answer.ResumePresent, answer.ResumeSeq, answer.ResumeStreamID = true, true, act.Resume.Seq, act.Resume.StreamID
		}
		for _, message := range act.Stored {
			committed.Messages = append(committed.Messages, FaultCommittedRead{StreamSeq: message.StreamSeq, Found: *p.Fault != "expired_or_restored_stream", EventID: message.EventID})
		}
		p.count(len(p.Frames), len(p.Frames))
		side := jobj{"source": "made", "value": "made", "at": at}
		c.faults[*p.Fault] = c.event(p, p.StartedAt, jobj{"sender_status": side, "recipient_transcript": side, "committed_effect": side, "sends": []any{}, "misreceived": []any{}, "agree": true, "detected": true, "fault_seen": true,
			"boundaries": madeBoundaries(p), "evidence": []EventEvidence{madeShown("fault_act", at, act), madeShown("committed_read", p.ComparisonCutAt, committed)}})
	}
	return c
}

func editEvidence[T any](record jobj, kind string, edit func(value *T)) {
	for _, evidence := range record["evidence"].([]any) {
		if entry := evidence.(jobj); entry["kind"] == kind {
			value := madeJSON[T](json.RawMessage(entry["detail"].(string)))
			edit(&value)
			entry["detail"] = string(workloadRaw(value))
			return
		}
	}
	panic("no evidence " + kind)
}

func madeDroppedSeries() *madeCase {
	c := madeFrom("runs/controls/h-v-job-drop-listener-series.yaml")
	c.evaluator.Rules[0].Status, c.evaluator.Rules[0].MissingSeries = ruleNotServed, c.evaluator.Rules[0].Series
	return c
}

func madeMissingDigest() *madeCase {
	c := madeFrom("runs/controls/h-v-job-no-such-digest.yaml")
	c.record.Status, c.record.LoadOffered, c.phases, c.steps = StatusFailed, false, []PhaseRecord{}, []StepRecord{}
	for i := range c.record.Builds {
		build := &c.record.Builds[i]
		build.BinarySHA256, build.Error = nil, new("crane export "+*build.Digest+": MANIFEST_UNKNOWN: manifest unknown")
	}
	c.record.Failures = []FailureRecord{{Kind: "build", Detail: *c.record.Builds[0].Error}}
	return c
}

func madeStepped(file string) *madeCase {
	c := madeFrom(file)
	raw, stats := judgeHeapDebug1()
	for i := range c.steps {
		for j := range c.steps[i].Servers {
			server := &c.steps[i].Servers[j]
			name := server.HeapDebug1.Object.Object
			server.HeapDebug1.Object = &ObjectRef{Object: name, Bytes: uint64(len(raw)), SHA256: sha256Hex(raw), ObjectGeneration: madeGeneration}
			server.MemStats, server.MemStatsSumHolds = &stats, new(true)
			c.store[name] = raw
		}
	}
	return c
}

func madeAudit() *madeCase {
	c := madeFrom("runs/h-v-api-audit.yaml")
	accounts := clusterAccounts(c.run)
	audit := AuditRecord{StreamConsumerStartedAt: new(madeAt(150 * time.Second)), Holds: []AuditHoldRecord{}, Failures: []FailureRecord{}, Subjects: *madeObject(auditSubjectsObject)}
	const calls = 1000
	last := c.steps[len(c.steps)-1].EndedAt
	for _, server := range jobServers {
		audit.Connections = append(audit.Connections, AuditConnectionRecord{Server: server, ServerID: madeServerID(server), ConnectedAt: madeAt(0), Subscriptions: []string{">"},
			PendingLimits: AuditPendingLimitsRecord{Msgs: 1000000, Bytes: 1 << 30}})
		for _, account := range accounts {
			audit.Readiness = append(audit.Readiness, AuditReadinessRecord{Server: server, Account: account, Listed: true, Read: madeRead("audit/"+server+"/subsz-"+account+".json", madeAt(5*time.Second))})
		}
		audit.QuietPoint = append(audit.QuietPoint, AuditQuietRecord{Server: server, AuditVarzPoint: AuditVarzPoint{Now: madeAt(10 * time.Second)}})
		total := int64(calls * len(c.steps))
		audit.Drain = append(audit.Drain, AuditDrainRecord{Server: server, EqualReads: []AuditVarzPoint{{Now: last.Add(time.Minute), APITotal: total}, {Now: last.Add(70 * time.Second), APITotal: total}},
			SystemVarz: AuditSystemVarz{RequestedAt: last.Add(71 * time.Second), AnsweredAt: new(last.Add(72 * time.Second)), Now: new(last.Add(72 * time.Second)), APITotal: &total},
			Marker:     AuditMarkerRecord{PublishedAt: new(last.Add(73 * time.Second)), ReceivedAt: new(last.Add(74 * time.Second))}})
	}
	for i, step := range c.steps {
		s := AuditStepRecord{Phase: step.Phase, Index: step.Index, Advisories: 3 * calls, APITotalDelta: 3 * calls, Failures: []FailureRecord{}, Tally: AuditTally{
			ByOperation: map[string]int64{"STREAM.INFO": 3 * calls}, ByClient: map[string]int64{}, ByProgram: map[string]map[string]int64{}, ByServer: map[string]int64{}, ByAccount: map[string]int64{AccountENVOY: 3 * calls},
			NoJetStreamAccounts: map[string]int64{}, UnknownClients: []string{}, UnnamedOtherKinds: map[string]int64{}, UnknownSubjects: map[string]int64{}, Observers: map[string]int64{}}}
		for _, p := range c.programs {
			name := p["connection_names"].([]string)[0]
			s.Tally.ByClient[name] = calls
			s.Tally.ByProgram[p["instance_id"].(string)] = map[string]int64{name: calls}
		}
		for _, server := range jobServers {
			s.Tally.ByServer[server] = calls
			s.Servers = append(s.Servers, AuditStepServer{Server: server, APITotalDelta: calls, Advisories: calls, First: AuditVarzPoint{Now: step.StartedAt.Add(-9 * time.Minute), APITotal: int64(i * calls)},
				Second: AuditVarzPoint{Now: step.EndedAt, APITotal: int64((i + 1) * calls)}})
		}
		s.checkTotals()
		audit.Steps = append(audit.Steps, s)
	}
	total := int64(3 * calls * len(c.steps))
	audit.WholeRun = AuditWholeRun{Advisories: total, APITotalDelta: total, DifferenceRatio: new(0.0), WithinTolerance: true}
	c.audit = &audit
	return c
}

func madeReplay() *madeCase {
	c := madeFrom("runs/h-v-replay.yaml")
	p := &c.phases[0]
	rate := *c.run.Run.Phases[0].ReplayRatePerS
	sent := int(rate * p.EndedAt.Sub(p.RampEndAt).Seconds())
	lines := make([]workloadEventLine, 0, sent)
	ms, statuses := make([]float64, sent), map[string]int{"200": sent - 1, "401": 1}
	for i := range sent {
		started := p.RampEndAt.Add(time.Duration(float64(i) / rate * float64(time.Second)))
		status, outcome := 200, "accepted"
		if i == 0 {
			status, outcome = 401, "refused"
		}
		answer := c.answer(p, "webhook", uint64(i+1), started)
		answer.Status, ms[i] = fmt.Sprint(status), answer.MS
		row := struct {
			workloadAnswer
			Index         int    `json:"index"`
			Event         string `json:"event"`
			HTTPStatus    int    `json:"status"`
			Outcome       string `json:"outcome"`
			ForeignSecret bool   `json:"foreign_secret"`
		}{answer, i, "push", status, outcome, i == 0}
		lines = append(lines, workloadEventLine{started, "webhook_delivery", row})
	}
	p.RequestAnswers = &ObservationParts{Parts: []string{c.part(lines...)}, Count: sent}
	corpus := c.run.Run.Corpus
	c.replay = jobj{"corpus": jobj{"name": corpus.Name, "source": "fixtures", "manifest_object": "in/made/corpus/manifest.json", "manifest_sha256": corpus.ManifestSHA256, "manifest_object_generation": "1", "deliveries": 38, "files_verified": true},
		"rate_per_s": rate, "offered_per_s": rate, "sent": sent, "answers": AnswerSummary{LatencySummary: latencySummary(ms), ByStatus: statuses}, "foreign_secret": jobj{"sent": 1, "refused": 1}}
	return c
}

func editRunFile(m jobj, edit func(file jobj)) {
	run := m["run"].(jobj)
	name := committedRunPattern.FindStringSubmatch(run["file"].(string))[1]
	files, edited := m[judgeTestRunFilesKey].(fstest.MapFS)
	if !edited {
		files = fstest.MapFS{name: {Data: made(committedRunFiles.ReadFile(name))}, memoryRunFile: {Data: made(committedRunFiles.ReadFile(memoryRunFile))}}
	}
	var file jobj
	if err := yaml.Unmarshal(files[name].Data, &file); err != nil {
		panic(err)
	}
	edit(file)
	files = maps.Clone(files)
	files[name] = &fstest.MapFile{Data: workloadRaw(file)}
	committed := made(statedRun(files, RunMeta{File: name, Effective: map[string]any{"results_folder": "made"}}, m["harness"].(jobj)["commit"].(string)))
	m["run"], m[judgeTestRunFilesKey] = madeJSON[jobj](committed.meta), files
}

type evidenceRow struct {
	name   string
	clause string
	change func(m jobj)
}

func first(list any) jobj { return list.([]any)[0].(jobj) }

func setTo(m jobj, keep ...string) {
	for key := range m {
		if !slices.Contains(keep, key) {
			delete(m, key)
		}
	}
}

func rewriteParts(m jobj, edit func(line jobj) bool) {
	store := maps.Clone(m[judgeTestStoreKey].(judgeTestStore))
	for _, part := range m["event_parts"].([]any) {
		ref := part.(jobj)
		name := ref["object"].(string)
		data, stored := store[name]
		if !stored {
			continue
		}
		var out bytes.Buffer
		for line := range bytes.Lines(data) {
			row := madeJSON[jobj](json.RawMessage(line))
			if edit(row) {
				out.Write(workloadRaw(row))
				out.WriteByte('\n')
			}
		}
		store[name] = out.Bytes()
		ref["bytes"], ref["sha256"] = out.Len(), sha256Hex(out.Bytes())
	}
	m[judgeTestStoreKey] = store
}

func endPhase(m jobj, i int, after time.Duration) {
	p := phaseOf(m, i)
	p["ended_at"] = made(time.Parse(time.RFC3339Nano, p["ramp_end_at"].(string))).Add(after)
}

// Each check passes a complete record and fails each one that lacks a part of its evidence, by the
// clause that names that part. "record" is the refusal of a record that lacks a field of its schema,
// "schema" that of a value the schema does not allow, and "run" the failure of a record whose run is
// not the one its committed file states.
func TestEachCheckFailsARecordThatLacksItsEvidence(t *testing.T) {
	t.Parallel()
	for _, check := range []struct {
		name string
		make func() *madeCase
		opts JudgeOptions
		rows []evidenceRow
	}{
		{"h-v-job", func() *madeCase { return madeFrom("runs/h-v-job-head.yaml") }, JudgeOptions{}, []evidenceRow{
			{"one NATS server listed three times", "job.cluster", func(m jobj) {
				cluster := m["cluster"].(jobj)
				server := first(cluster["servers"])
				cluster["servers"] = []any{server, server, server}
			}},
			{"Dispatch's build identity deleted", "job.target-identity", func(m jobj) { m["builds"] = m["builds"].([]any)[:1] }},
			{"only stored and the latency left in counts, with no steps, no process output and no finalizers", "record", func(m jobj) {
				setTo(phaseOf(m, 0)["counts"].(jobj), "stored", "storage_to_receipt")
				m["steps"], m["process_output"], m["finalizers"] = []any{}, []any{}, []any{}
			}},
			{"two NATS servers with one id", "job.cluster", func(m jobj) {
				servers := m["cluster"].(jobj)["servers"].([]any)
				servers[1].(jobj)["server_id"] = servers[0].(jobj)["server_id"]
			}},
			{"a fourth NATS server", "job.cluster", func(m jobj) {
				cluster := m["cluster"].(jobj)
				cluster["servers"] = append(cluster["servers"].([]any), jobj{"name": "nats-3", "server_id": "NFOURTH", "client_port": 1, "monitor_port": 2, "prof_port": 3})
			}},
			{"a build that the run file does not state", "job.target-identity", func(m jobj) {
				extra := maps.Clone(first(m["builds"]))
				extra["program"] = "other"
				m["builds"] = append(m["builds"].([]any), extra)
			}},
			{"no output of one listener", "job.durable-results", func(m jobj) { m["process_output"] = m["process_output"].([]any)[1:] }},
			{"no output of the evaluator", "job.durable-results", func(m jobj) {
				m["process_output"] = m["process_output"].([]any)[:len(m["process_output"].([]any))-1]
			}},
			{"a phase that the run file does not state", "job.profile", func(m jobj) {
				extra := maps.Clone(phaseOf(m, 0))
				extra["name"] = "another"
				m["phases"] = append(m["phases"].([]any), extra)
			}},
			{"a phase of another name", "job.profile", func(m jobj) { phaseOf(m, 0)["name"] = "another" }},
			{"a phase at scale 10", "job.profile", func(m jobj) { phaseOf(m, 0)["profile"].(jobj)["scale"] = "10" }},
			{"a ramp of two minutes in place of one", "job.profile", func(m jobj) {
				phaseOf(m, 0)["started_at"] = made(time.Parse(time.RFC3339Nano, phaseOf(m, 0)["ramp_end_at"].(string))).Add(-2 * time.Minute)
			}},
			{"a workload that the head's build could not run", "job.not-served", func(m jobj) {
				m["not_run"] = []any{jobj{"name": "question_map", "build": programDispatch, "route": "GET /api/v2/references/questions", "before_counters": false}}
			}},
			{"no rule in a run that starts the probe", "job.not-served", func(m jobj) {
				editRunFile(m, func(file jobj) {
					file["builds"] = append(file["builds"].([]any), jobj{"program": programProbe, "commit": "head"})
					file["programs"] = append(file["programs"].([]any), jobj{"program": programProbe, "generations": []any{jobj{"instance_id": "probe-a", "address": "127.0.0.1:18100", "inbox_prefix": "_INBOX.probe-a", "nats_user": "probe-a"}}})
				})
				m["evaluator"].(jobj)["rules"] = []any{}
			}},
			{"no steps", "job.durable-results", func(m jobj) { m["steps"] = []any{} }},
			{"no process output", "job.durable-results", func(m jobj) { m["process_output"] = []any{} }},
			{"no finalizers", "job.durable-results", func(m jobj) { m["finalizers"] = []any{} }},
			{"a phase of one minute at scale 10", "job.profile", func(m jobj) {
				endPhase(m, 0, time.Minute)
				phaseOf(m, 0)["profile"].(jobj)["scale"] = "10"
			}},
			{"half of the GitHub load sent", "job.profile", func(m jobj) {
				family := phaseOf(m, 0)["load"].(jobj)["stored_by_family"].(jobj)["github"].(jobj)
				family["stored"] = family["stored"].(float64) / 2
			}},
			{"an effective run other than the committed one", "run", func(m jobj) {
				m["run"].(jobj)["effective"].(jobj)["seed"] = 7
			}},
			{"a rule that Prometheus never evaluated", "job.not-served", func(m jobj) {
				first(m["evaluator"].(jobj)["rules"])["transitions"] = []any{jobj{"state": "unknown", "at": nil, "read_at": madeAt(madeFirstPhase)}}
			}},
			{"a rule whose evaluation ended in an error", "job.not-served", func(m jobj) {
				rule := first(m["evaluator"].(jobj)["rules"])
				rule["health"], rule["last_error"] = "err", "query timed out"
			}},
		}},
		{"h-v-production", func() *madeCase { return madeFrom("runs/h-v-production.yaml") }, JudgeOptions{MergeCommit: testHarnessCommit}, []evidenceRow{
			{"a patched listener", "production.merge-build", func(m jobj) {
				first(m["builds"])["controls"] = []any{jobj{"path": "controls/h-v-job-drop-listener-series.patch", "sha256": jsha('c')}}
			}},
			{"five minutes in place of ten", "production.profile", func(m jobj) {
				endPhase(m, 0, 5*time.Minute)
			}},
		}},
		{"h-v-memory", func() *madeCase { return madeStepped("runs/h-v-memory.yaml") }, JudgeOptions{}, []evidenceRow{
			{"one server recorded three times at each step", "memory.complete", func(m jobj) {
				for _, step := range m["steps"].([]any) {
					server := first(step.(jobj)["servers"])
					step.(jobj)["servers"] = []any{server, server, server}
				}
			}},
			{"a step read at another load factor", "memory.points", func(m jobj) { m["steps"].([]any)[2].(jobj)["load_factor"] = 3 }},
			{"an account whose advisory subscribers no read shows", "memory.no-audit", func(m jobj) {
				server := first(first(m["steps"])["servers"])
				server["advisory_subscribers"] = server["advisory_subscribers"].([]any)[1:]
			}},
		}},
		{"h-v-api-audit", madeAudit, JudgeOptions{}, append(auditRows(), []evidenceRow{
			{"a whole run that compares 0 with 0", "audit.whole-total", func(m jobj) {
				whole := m["audit"].(jobj)["whole_run"].(jobj)
				whole["advisories"], whole["api_total_delta"] = 0, 0
			}},
			{"the last read of one server 5,000 calls higher", "audit.whole-total", func(m jobj) {
				varz := first(m["audit"].(jobj)["drain"])["system_varz"].(jobj)
				varz["api_total"] = varz["api_total"].(float64) + 5000
			}},
			{"a tally that names one call, of client nobody on server nowhere", "audit.dimensions", func(m jobj) {
				for _, step := range m["audit"].(jobj)["steps"].([]any) {
					tally := step.(jobj)["tally"].(jobj)
					tally["by_operation"], tally["by_client"], tally["by_server"], tally["by_account"] = jobj{"STREAM.INFO": 1}, jobj{"nobody": 1}, jobj{"nowhere": 1}, jobj{"ENVOY": 1}
				}
			}},
			{"calls of the client nobody", "audit.programs", func(m jobj) {
				by := first(m["audit"].(jobj)["steps"])["tally"].(jobj)["by_client"].(jobj)
				name := slices.Sorted(maps.Keys(by))[0]
				by["nobody"] = by[name]
				delete(by, name)
			}},
			{"another seed than the memory run", "audit.same-schedule", func(m jobj) {
				editRunFile(m, func(file jobj) { file["seed"] = 7 })
				for i := range m["phases"].([]any) {
					phaseOf(m, i)["profile"].(jobj)["seed"] = 7
				}
			}},
			{"another profile version than the memory run", "audit.same-schedule", func(m jobj) {
				phaseOf(m, 0)["profile"].(jobj)["version"] = "another-version"
			}},
			{"steps that hold no R4 read", "audit.cost-reads", func(m jobj) {
				for _, step := range m["steps"].([]any) {
					for _, server := range step.(jobj)["servers"].([]any) {
						for _, name := range []string{"heap_profile", "heap_debug1", "varz", "raftz", "memory_current", "memory_stat"} {
							read := server.(jobj)[name].(jobj)
							read["completed_at"], read["object"], read["error"] = nil, nil, "not read"
						}
					}
				}
			}},
			{"a scheduled nojs_requests that the record lost", "audit.same-schedule", func(m jobj) {
				editRunFile(m, func(file jobj) {
					file["audit"].(jobj)["nojs"] = true
					first(file["phases"])["events"] = []any{jobj{"event": "nojs_requests", "at": "2m", "share": 0.1}}
				})
			}},
			{"no run file of the memory check", "audit.same-schedule", func(m jobj) {
				editRunFile(m, func(jobj) {})
				delete(m[judgeTestRunFilesKey].(fstest.MapFS), memoryRunFile)
			}},
			{"steps that the memory run does not have", "audit.same-schedule", func(m jobj) {
				editRunFile(m, func(jobj) {})
				files := m[judgeTestRunFilesKey].(fstest.MapFS)
				var memory jobj
				if err := yaml.Unmarshal(files[memoryRunFile].Data, &memory); err != nil {
					panic(err)
				}
				first(memory["phases"])["steps"] = []any{1, 2, 4}
				files[memoryRunFile] = &fstest.MapFile{Data: workloadRaw(memory)}
			}},
		}...)},
		{"h-v-replay", madeReplay, JudgeOptions{}, []evidenceRow{
			{"a phase of no length", "replay.rate", func(m jobj) { phaseOf(m, 0)["ended_at"] = phaseOf(m, 0)["ramp_end_at"] }},
			{"no delivery rows", "replay.answers", func(m jobj) {
				rewriteParts(m, func(jobj) bool { return false })
			}},
			{"no delivery rows, and a replay that counts none", "replay.answers", func(m jobj) {
				rewriteParts(m, func(jobj) bool { return false })
				m["replay"].(jobj)["sent"], m["replay"].(jobj)["answers"] = 0, AnswerSummary{ByStatus: map[string]int{}}
			}},
			{"a delivery row of another form, which the replay does not count", "replay.answers", func(m jobj) {
				changed := false
				rewriteParts(m, func(line jobj) bool {
					if row := line["value"].(jobj); !changed && row["foreign_secret"] == false {
						changed, row["status"] = true, "accepted"
					}
					return true
				})
				answers := m["replay"].(jobj)["answers"].(jobj)
				by := answers["by_status"].(jobj)
				m["replay"].(jobj)["sent"], answers["count"], by["200"] = m["replay"].(jobj)["sent"].(float64)-1, answers["count"].(float64)-1, by["200"].(float64)-1
			}},
			{"a run file with no corpus", "replay.corpus", func(m jobj) {
				editRunFile(m, func(file jobj) {
					delete(file, "corpus")
					delete(first(file["phases"]), "replay_rate_per_s")
				})
			}},
			{"both rates 1 a second", "replay.rate", func(m jobj) {
				m["replay"].(jobj)["rate_per_s"], m["replay"].(jobj)["offered_per_s"] = 1, 1
			}},
			{"a corpus that the repository does not commit", "replay.public-input", func(m jobj) {
				name := "fixtures-" + strings.Repeat("a", 64)
				editRunFile(m, func(file jobj) { file["corpus"] = jobj{"name": name, "manifest_sha256": jsha('a')} })
				corpus := m["replay"].(jobj)["corpus"].(jobj)
				corpus["name"], corpus["manifest_sha256"] = name, jsha('a')
			}},
		}},
		{"h-v-profiles", func() *madeCase { return madeFrom("runs/h-v-profiles-axes.yaml") }, JudgeOptions{}, []evidenceRow{
			{"one phase with only a name and a version", "record", func(m jobj) {
				p := phaseOf(m, 0)
				setTo(p, "name", "profile")
				setTo(p["profile"].(jobj), "version")
				m["phases"] = []any{p}
			}},
			{"an axis multiplied by 1.5", "profiles.independent-offer", func(m jobj) {
				axes := phaseOf(m, 0)["profile"].(jobj)["axes"].(jobj)
				for axis := range axes {
					axes[axis] = 1.5
				}
			}},
			{"a phase of one minute", "profiles.independent-offer", func(m jobj) {
				endPhase(m, 0, time.Minute)
			}},
		}},
		{"h-v-drive-events", func() *madeCase { return madeDrives("runs/h-v-drive-events.yaml") }, JudgeOptions{}, append(driveLogRows(), []evidenceRow{
			{"the killed holder as the receiver of each message owed to the next one", "drives.role-kill", func(m jobj) {
				value := driveReadOf(m, "role_holder_kill", "deliveries_to_next_holder")["value"].(jobj)
				for _, received := range value["received"].([]any) {
					received.(jobj)["receiver"] = value["former_holder"]
				}
			}},
			{"resends with no send time that are no duplicates and have other event ids", "drives.resends", func(m jobj) {
				for i, answer := range driveReadOf(m, "resend_in_process", "answers")["value"].([]any)[2:] {
					delete(answer.(jobj), "sent_at")
					delete(answer.(jobj), "duplicate")
					answer.(jobj)["event_id"] = fmt.Sprintf("other-%d", i)
				}
			}},
			{"a webhook replay with no original delivery", "drives.replay-inflight", func(m jobj) {
				answers := driveReadOf(m, "webhook_replay_in_process", "answers")
				answers["value"] = answers["value"].([]any)[1:]
			}},
			{"a replay sent once its original was answered", "drives.replay-inflight", func(m jobj) {
				driveReadOf(m, "webhook_replay_in_process", "answers")["value"].([]any)[1].(jobj)["sent_at"] = jt(4 * time.Second)
			}},
			{"a log line that a pass must not have", "drives.registration", func(m jobj) {
				lines := driveReadOf(m, "interest_registration", "log")["value"].(jobj)["lines"].(jobj)
				lines["other"] = []any{jobj{"line": 1 << 20, "level": "ERROR", "msg": "a pass", "attrs": jobj{reaperChunksAttr: "0", "error": "no bucket"}}}
			}},
			{"a mention that another Dispatch than the drive's build held", "drives.first-delivery", func(m jobj) {
				driveRecord(m, mentionDrive)["build"] = jsha('7')[:40]
			}},
			{"two copies of the frame on the kept lane", "drives.bad-envelope", func(m jobj) {
				driveReadOf(m, "undecodable_role_envelope", "stored_frames")["value"].(jobj)["kept"] = []any{6, 8}
			}},
			{"session_copies null", "drives.bad-envelope", func(m jobj) { driveReadOf(m, "undecodable_role_envelope", "session_copies")["value"] = nil }},
			{"kept_lane_copy the text x", "drives.bad-envelope", func(m jobj) { driveReadOf(m, "undecodable_role_envelope", "kept_lane_copy")["value"] = "x" }},
			{"no key list after the deregistration", "drives.registration", func(m jobj) {
				driveReadOf(m, "interest_registration", "interest_keys_after_deregister")["value"] = nil
			}},
			{"rebind of invented text", "drives.revoked-role", func(m jobj) { driveReadOf(m, "role_lane_refused_revoked", "rebind")["value"] = jlist("r1", "r2") }},
			{"self_health_probe of invented text", "drives.refused-role", func(m jobj) {
				driveReadOf(m, "role_lane_refused_revoked", "self_health_probe")["value"] = jlist("p1", "p2", "p3")
			}},
			{"an empty held delivery", "drives.first-delivery", func(m jobj) { driveReadOf(m, "held_first_delivery_mention", "held_delivery")["value"] = []any{} }},
			{"an answer whose subject is a list", "schema", func(m jobj) {
				first(driveReadOf(m, "resend_in_process", "answers")["value"])["subject"] = jlist("a")
			}},
			{"an interest record of -1 chunks", "schema", func(m jobj) {
				driveReadOf(m, "interest_registration", "interest_record")["value"].(jobj)["chunks"] = -1
			}},
			{"an interest record of very many chunks", "schema", func(m jobj) {
				driveReadOf(m, "interest_registration", "interest_record")["value"].(jobj)["chunks"] = 1 << 40
			}},
		}...)},
		{"h-v-event-faults", madeEvents, JudgeOptions{}, []evidenceRow{
			{"one consumer read", "events.consumer-reads", func(m jobj) { m["consumer_reads"].(jobj)["reads"] = 1 }},
			{"one bucket", "events.kv-rate", func(m jobj) {
				phaseOf(m, 0)["kv_writes_per_s"] = jobj{"envoy_sessions": 1}
			}},
			{"three processes", "events.resources", func(m jobj) { m["processes"] = m["processes"].([]any)[:3] }},
			{"slow_recipients removed", "events.timings", func(m jobj) { withoutEvidenceOf(m, "slow_recipients") }},
			{"absent_recipients removed", "events.timings", func(m jobj) { withoutEvidenceOf(m, "absent_recipients") }},
			{"rolling_restart removed", "events.timings", func(m jobj) { withoutEvidenceOf(m, "rolling_restart") }},
			{"slow recipients whose frames show no wait", "events.timings", func(m jobj) {
				for _, frame := range phaseOf(m, 0)["recipient_transcripts"].([]any) {
					frame.(jobj)["ReceiptAt"] = frame.(jobj)["AnsweredAt"]
				}
			}},
			{"slow recipients with other waits than their frames show", "events.timings", func(m jobj) {
				first(m["events"].(jobj)["slow_recipients"])["receipt_waits"] = latencySummary([]float64{10_000, 10_000})
			}},
			{"slow recipients with no message stored for them", "events.timings", func(m jobj) {
				first(m["events"].(jobj)["slow_recipients"])["evidence"] = []any{}
			}},
			{"an absent recipient that received its message", "events.timings", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["absent_recipients"]), "messages_stored", func(stored *[]MovedMessage) { (*stored)[0].Stored.StreamSeq = 2 })
			}},
			{"absent recipients that no step of their phase made", "events.timings", func(m jobj) {
				first(m["events"].(jobj)["absent_recipients"])["started_at"] = phaseOf(m, 0)["ended_at"]
			}},
			{"an absent recipient that was slow already", "events.timings", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["absent_recipients"]), "messages_stored", func(stored *[]MovedMessage) { (*stored)[0].SessionID = madeSession(0) })
			}},
			{"a new process that delivers nothing once the old one has ended", "events.timings", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["rolling_restart"]), "stored_after_old_process_ended", func(stored *[]MovedMessage) { (*stored)[0].Stored.StreamSeq = 6000 })
			}},
			{"a killed server that is the same process afterwards", "events.timings", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["kill_nats_server"]), "nats_back", func(back *jobj) { (*back)["server_id"] = "NFIRST" })
			}},
			{"a revoked credential that a server still admits", "events.timings", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["revoke_credential"]), "admitted_after", func(answer *jobj) { (*answer)["servers"] = jlist("nats-1") })
			}},
			{"a revoked credential that no server admitted before", "events.timings", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["revoke_credential"]), "admitted_before", func(answer *jobj) { (*answer)["servers"] = []any{} })
			}},
			{"every count but stored removed", "record", func(m jobj) { setTo(phaseOf(m, 0)["counts"].(jobj), "stored") }},
			{"a gap that no transcript shows", "events.counts", func(m jobj) { phaseOf(m, 0)["counts"].(jobj)["gaps"] = 1 }},
			{"a second delivery that no transcript shows", "events.counts", func(m jobj) {
				phaseOf(m, 0)["counts"].(jobj)["delivered_twice"] = 1
			}},
			{"a lost delivery whose receipt the transcripts show", "events.counts", func(m jobj) {
				frame, counts := first(phaseOf(m, 0)["recipient_transcripts"]), phaseOf(m, 0)["counts"].(jobj)
				phaseOf(m, 0)["lost_deliveries"] = []any{jobj{"session_id": frame["SessionID"], "stream_seq": frame["StreamSeq"], "subject": frame["Subject"], "stored_at": frame["StoredAt"]}}
				counts["lost"], counts["eligible"] = 1, counts["eligible"].(float64)+1
			}},
			{"a received message that nobody was owed", "events.no-loss", func(m jobj) {
				frame := first(phaseOf(m, 0)["recipient_transcripts"])
				phaseOf(m, 0)["unowed_receipts"] = []any{jobj{"session_id": frame["SessionID"], "stream_seq": frame["StreamSeq"], "subject": frame["Subject"], "stored_at": frame["StoredAt"]}}
				counts := phaseOf(m, 0)["counts"].(jobj)
				counts["delivered"], counts["eligible"] = counts["delivered"].(float64)-1, counts["eligible"].(float64)-1
			}},
		}},
	} {
		t.Run(check.name, func(t *testing.T) {
			t.Parallel()
			whole := once(check.make)
			manifest, _ := CheckClauseManifest(check.name)
			served := slices.IndexFunc(manifest.Clauses, func(c ManifestClause) bool { return strings.HasSuffix(c.ID, "."+notServedClause) })
			missing := evidenceRow{"a series that the listener at the head does not serve", manifest.Clauses[served].ID, func(m jobj) {
				rule := first(m["evaluator"].(jobj)["rules"])
				rule["status"], rule["missing_series"] = ruleNotServed, rule["series"]
			}}
			for _, row := range append([]evidenceRow{{name: "complete"}, missing}, check.rows...) {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					m := whole()
					if row.change != nil {
						row.change(m)
					}
					judgeEvidence(t, check.name, m, check.opts, row)
				})
			}
		})
	}

	for _, control := range []struct {
		name, check string
		make        func() *madeCase
		rows        []evidenceRow
	}{
		{"the dropped-series control", "h-v-job", madeDroppedSeries, []evidenceRow{
			{"its dropped rule read as not run", "job.not-served", func(m jobj) {
				for _, rule := range m["evaluator"].(jobj)["rules"].([]any) {
					if rule := rule.(jobj); rule["status"] == ruleNotServed {
						rule["status"], rule["program"], rule["missing_series"] = ruleNotRun, programListener, []any{}
					}
				}
			}},
		}},
		{"the missing-digest control", "h-v-job", madeMissingDigest, []evidenceRow{
			{"a build that failed because it has no crane", "job.invalid-build", func(m jobj) {
				for _, build := range m["builds"].([]any) {
					build.(jobj)["error"] = `exec: "crane": executable file not found in $PATH`
				}
			}},
		}},
		{"events.drop", "h-v-event-faults", func() *madeCase { return madeDrop(1545, 16) }, []evidenceRow{
			{"ten of 1,545 deliveries lost", "events.drop", func(m jobj) {
				maps.Copy(m, madeDrop(1545, 10).jobj())
			}},
			{"three of 150 deliveries lost, within one for each process", "events.drop", func(m jobj) {
				maps.Copy(m, madeDrop(150, 3).jobj())
			}},
			{"the fault's record removed", "events.drop", func(m jobj) { delete(m["faults"].(jobj), "drop_after_storage") }},
		}},
		{"events.count-at-send", "h-v-event-faults", func() *madeCase { return madeCountAtSend(2) }, []evidenceRow{
			{"a counter that stays at 0, with no receipt, one snapshot and no absent share", "events.count-at-send", func(m jobj) {
				record := first(m["faults"].(jobj)["count_at_send"])
				record["delivered_counter"], record["distinct_receipts"], record["excess"], record["absent_share"] = jobj{"before": 0, "after": 0, "delta": 1}, 0, 1, 0
				record["snapshots"], record["evidence"] = record["snapshots"].([]any)[:1], []any{}
			}},
			{"the fault's record removed", "events.count-at-send", func(m jobj) { delete(m["faults"].(jobj), "count_at_send") }},
			{"a counter that counts the receipts alone, recorded as an excess", "events.count-at-send", func(m jobj) {
				maps.Copy(m, madeCountAtSend(0).jobj())
				first(m["faults"].(jobj)["count_at_send"])["excess"] = 2
			}},
			{"no read of one listener at its window's start", "events.count-at-send", func(m jobj) {
				editEvidence(first(m["faults"].(jobj)["count_at_send"]), "metrics_"+metricsStart, func(reads *[]ListenerMetricsRead) { *reads = (*reads)[:1] })
			}},
			{"no read of one listener at all", "events.count-at-send", func(m jobj) {
				for _, when := range []string{metricsStart, metricsAfter} {
					editEvidence(first(m["faults"].(jobj)["count_at_send"]), "metrics_"+when, func(reads *[]ListenerMetricsRead) { *reads = (*reads)[:1] })
				}
			}},
			{"a first read before its window", "events.count-at-send", func(m jobj) {
				editEvidence(first(m["faults"].(jobj)["count_at_send"]), "metrics_"+metricsStart, func(reads *[]ListenerMetricsRead) { (*reads)[0].AskedAt = (*reads)[0].AskedAt.Add(-time.Second) })
			}},
			{"no delivery owed to an absent recipient", "events.count-at-send", func(m jobj) {
				counts := phaseOf(m, 0)["counts"].(jobj)
				counts["absent"], counts["eligible"] = 0, counts["delivered"]
			}},
		}},
		{"events.drive-faults", "h-v-event-faults", madeStoreFaults, []evidenceRow{
			{"an accepted send with no receipt and no committed effect, recorded as detected", "events.drive-faults", func(m jobj) {
				record := first(m["faults"].(jobj)["role_transfer_unread_mail"])
				editEvidence(record, "committed_read", func(read *StoreFaultCommitted) { read.Messages, read.Copies = nil, nil })
			}},
			{"a lost publish answer that the hop never had, recorded as detected", "events.drive-faults", func(m jobj) {
				editEvidence(first(m["faults"].(jobj)["lost_publish_answer"]), "fault_act", func(act *StoreFaultAct) { act.ListenerStatus.AnsweredAt = nil })
			}},
			{"a store fault with no sender's call", "events.drive-faults", func(m jobj) {
				editEvidence(first(m["faults"].(jobj)["lost_publish_answer"]), "fault_act", func(act *StoreFaultAct) { act.Sends = nil })
			}},
			{"a former holder that kept its role", "events.drive-faults", func(m jobj) {
				editEvidence(first(m["faults"].(jobj)["paused_former_holder"]), "fault_act", func(act *StoreFaultAct) { act.HoldersAfter = act.HoldersBefore })
			}},
			{"a removed stream whose target was told no gap", "events.drive-faults", func(m jobj) {
				for _, answer := range phaseOf(m, 3)["registration_transcripts"].([]any) {
					answer.(jobj)["GapAnswer"] = false
				}
			}},
			{"one fault's record removed", "events.drive-faults", func(m jobj) { delete(m["faults"].(jobj), "expired_or_restored_stream") }},
		}},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			whole := once(control.make)
			for _, row := range append([]evidenceRow{{name: "complete"}}, control.rows...) {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					m := whole()
					if row.change != nil {
						row.change(m)
					}
					judgeEvidence(t, control.check, m, JudgeOptions{}, row)
				})
			}
		})
	}
}

func auditRows() []evidenceRow {
	audit := func(m jobj, list string) jobj { return first(m["audit"].(jobj)[list]) }
	tally := func(m jobj) jobj { return audit(m, "steps")["tally"].(jobj) }
	less := func(counts jobj, name string, by float64) { counts[name] = counts[name].(float64) - by }
	drained := func(m jobj) time.Time {
		return made(time.Parse(time.RFC3339Nano, audit(m, "drain")["system_varz"].(jobj)["answered_at"].(string)))
	}
	return []evidenceRow{
		{"no readiness read of one account", "audit.readiness", func(m jobj) {
			m["audit"].(jobj)["readiness"] = m["audit"].(jobj)["readiness"].([]any)[1:]
		}},
		{"a readiness read that did not complete", "audit.readiness", func(m jobj) {
			read := audit(m, "readiness")["read"].(jobj)
			read["completed_at"], read["object"], read["error"] = nil, nil, "timed out"
		}},
		{"a readiness read that ended after the first /varz read", "audit.readiness", func(m jobj) {
			audit(m, "readiness")["read"].(jobj)["completed_at"] = madeAt(20 * time.Second)
		}},
		{"no quiet-point read of one server", "audit.quiet", func(m jobj) {
			m["audit"].(jobj)["quiet_point"] = m["audit"].(jobj)["quiet_point"].([]any)[1:]
		}},
		{"a quiet-point read after the first program's start", "audit.quiet", func(m jobj) {
			audit(m, "quiet_point")["now"], m["audit"].(jobj)["stream_consumer_started_at"] = madeAt(madeFirstPhase+time.Second), madeAt(madeFirstPhase+time.Minute)
		}},
		{"no drain of one server", "audit.drain", func(m jobj) { m["audit"].(jobj)["drain"] = m["audit"].(jobj)["drain"].([]any)[1:] }},
		{"a drain that timed out", "audit.drain", func(m jobj) { audit(m, "drain")["timed_out"] = true }},
		{"one drain read", "audit.drain", func(m jobj) { audit(m, "drain")["equal_reads"] = audit(m, "drain")["equal_reads"].([]any)[1:] }},
		{"drain reads that are not equal", "audit.drain", func(m jobj) { less(first(audit(m, "drain")["equal_reads"]), "api_total", 1) }},
		{"a drain read with calls in flight", "audit.drain", func(m jobj) { first(audit(m, "drain")["equal_reads"])["api_inflight"] = 3 }},
		{"no system-account answer", "audit.drain", func(m jobj) {
			varz := audit(m, "drain")["system_varz"].(jobj)
			varz["answered_at"], varz["now"], varz["api_total"] = nil, nil, nil
		}},
		{"a system-account answer below the drain's reads", "audit.drain", func(m jobj) { less(audit(m, "drain")["system_varz"].(jobj), "api_total", 1) }},
		{"a marker that arrived before it was published", "audit.marker", func(m jobj) {
			audit(m, "drain")["marker"] = jobj{"published_at": drained(m).Add(2 * time.Second), "received_at": drained(m).Add(time.Second)}
		}},
		{"a marker published before the system-account answer", "audit.marker", func(m jobj) {
			audit(m, "drain")["marker"].(jobj)["published_at"] = drained(m).Add(-time.Millisecond)
		}},
		{"a tally by API subject that lacks one advisory", "audit.dimensions", func(m jobj) { less(tally(m)["by_operation"].(jobj), "STREAM.INFO", 1) }},
		{"a tally that gives one server another's advisory", "audit.dimensions", func(m jobj) {
			less(tally(m)["by_server"].(jobj), jobServers[0], 1)
			less(tally(m)["by_server"].(jobj), jobServers[1], -1)
		}},
		{"calls of a connection with no name", "audit.programs", func(m jobj) { tally(m)["unnamed_other_kinds"] = jobj{"Client": 1} }},
		{"a program's calls under another program's name", "audit.programs", func(m jobj) {
			by := tally(m)["by_program"].(jobj)
			by["machine-0-a"] = maps.Clone(by["dispatch-a"].(jobj))
		}},
	}
}

func driveLogRows() []evidenceRow {
	var rows []evidenceRow
	for _, c := range driveClauses {
		if slices.Contains(c.reads, "log") {
			rows = append(rows, evidenceRow{"every log line of " + c.drive + " removed, with shown left true", c.id, func(m jobj) {
				driveReadOf(m, c.drive, "log")["value"].(jobj)["lines"] = jobj{}
			}})
		}
	}
	return rows
}

func withoutEvidenceOf(m jobj, event string) {
	for i := range m["phases"].([]any) {
		withoutEvent(phaseOf(m, i), event)
	}
	delete(m["events"].(jobj), event)
}

func judgeEvidence(t *testing.T, check string, m jobj, opts JudgeOptions, row evidenceRow) {
	t.Helper()
	record, opts, err := judgeInputs(m, opts)
	if want, refused := map[string]string{"record": " lacks ", "schema": "does not hold results-v1.schema.json"}[row.clause]; refused {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("the record reads (%v), want a refusal that says %q", err, want)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	report, err := sideAJudges().judge(context.Background(), check, record, opts)
	if err != nil {
		t.Fatal(err)
	}
	expected := report.ExpectFail
	switch row.clause {
	case "":
		if !report.Passed {
			t.Fatalf("the complete record reads %s (%s)\n%s", report.Status, report.Error, verdictText(report))
		}
	case "run":
		if report.Passed || !strings.Contains(report.Error, "effective run") {
			t.Fatalf("the record reads %s (%s), want a failure that says how its run differs", report.Status, report.Error)
		}
	default:
		status := statusOf(report, row.clause)
		if report.Passed || slices.Contains(expected, row.clause) && status == ClauseFail || !slices.Contains(expected, row.clause) && status != ClauseFail && status != ClauseIncomplete {
			t.Fatalf("the record reads %s (%s) and %s reads %s\n%s", report.Status, report.Error, row.clause, status, verdictText(report))
		}
	}
}

func TestTheJudgeRefusesARecordThatDoesNotHoldItsSchema(t *testing.T) {
	t.Parallel()
	whole := string(judgeRecordJSON(madeFrom("runs/h-v-job-head.yaml").jobj()))
	for _, row := range []struct {
		name string
		data func() string
		want []string
	}{
		{"an older harness's record", func() string {
			m := madeFrom("runs/h-v-job-head.yaml").jobj()
			delete(phaseOf(m, 0), "role_forwards")
			delete(phaseOf(m, 0)["counts"].(jobj), "undecided")
			return string(judgeRecordJSON(m))
		}, []string{"an older harness wrote it", "/phases/* lacks role_forwards", "/phases/*/counts lacks undecided"}},
		{"a member given twice", func() string { return strings.Replace(whole, `"status":`, `"status":"failed","status":`, 1) }, []string{"/status is given twice"}},
		{"a value of another type", func() string { return strings.Replace(whole, `"load_offered":true`, `"load_offered":"yes"`, 1) }, []string{"/load_offered is of type string, not boolean"}},
		{"two values", func() string { return whole + "{}" }, []string{"more than one JSON value"}},
		{"a cut record", func() string { return whole[:len(whole)/2] }, []string{"does not read"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := ReadEndRecord([]byte(row.data()))
			if err == nil {
				t.Fatal("the record reads")
			}
			for _, want := range row.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal %q does not say %q", err, want)
				}
			}
		})
	}
}

func judgeTestJob(run string, failed, succeeded int, condition string) jobj {
	return jobj{"apiVersion": "batch/v1", "kind": "Job", "metadata": jobj{"name": "envoy-harness-" + judgeTestRun, "namespace": "builds", "uid": "manager-uid"},
		"spec":   jobj{"template": jobj{"spec": jobj{"containers": []any{jobj{"name": "driver", "env": []any{jobj{"name": "RUN_ID", "value": run}}}}}}},
		"status": jobj{"failed": failed, "succeeded": succeeded, "conditions": []any{jobj{"type": condition, "status": "True"}}}}
}

func TestTheJudgeCommandGivesItsVerdictByItsExitCode(t *testing.T) {
	t.Parallel()
	loadgen := cmdtest.BuildCommand(t, cmdtest.Command{Name: "loadgen", Dir: filepath.Join("..", ".."), Target: "./loadtest"})
	dir := t.TempDir()
	write := func(name string, value jobj) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, judgeRecordJSON(value), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	broken := judgeRunOf("h-v-job")
	broken["builds"] = broken["builds"].([]any)[:1]
	whole := write("whole.json", judgeRunOf("h-v-job"))
	complete := write("complete.json", judgeTestJob(judgeTestRun, 0, 1, "Complete"))
	for _, row := range []struct {
		name, record, job string
		exit              int
		says              string
	}{
		{"a pass", whole, complete, 0, "passed=true"},
		{"a fail", write("broken.json", broken), complete, 1, "job.target-identity"},
		{"a run that must pass whose Job did not complete", whole, write("failed.json", judgeTestJob(judgeTestRun, 2, 0, "Failed")), 1, "did not complete"},
		{"no record", filepath.Join(dir, "absent.json"), complete, 1, "no such file"},
	} {
		t.Run(row.name, func(t *testing.T) {
			cmd := exec.CommandContext(testwait.Context(t), loadgen, "envoy-judge", "-check", "h-v-job", "-record", row.record, "-job-record", row.job)
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != row.exit || !strings.Contains(string(out), row.says) {
				t.Fatalf("the command ends with %v, want the exit code %d and %q\n%s", err, row.exit, row.says, out)
			}
		})
	}
}

func TestTheJudgeCommandReadsTheNewestAttemptOfAJob(t *testing.T) {
	t.Parallel()
	const bucket, folder = "results-bucket", "folder"
	record := judgeRunOf("h-v-job")
	record["attempt"].(jobj)["pod_uid"] = "pod-1"
	started := func(pod string, at time.Time) []byte {
		return workloadRaw(jobj{"schema": ResultsSchema, "run_id": judgeTestRun, "status": StatusStarted, "started_at": at, "attempt": jobj{"pod_uid": pod, "deadline_at": at.Add(time.Hour)}, "run": record["run"]})
	}
	first := map[string][]byte{"pod-1/started.json": started("pod-1", madeAt(0)), "pod-1/results.json": judgeRecordJSON(record)}
	second := maps.Clone(first)
	second["pod-2/pod-started.json"] = []byte("{}")
	unended := map[string][]byte{"pod-1/started.json": first["pod-1/started.json"]}
	older := maps.Clone(first)
	lacking := judgeRunOf("h-v-job")
	lacking["attempt"].(jobj)["pod_uid"] = "pod-1"
	delete(phaseOf(lacking, 0), "role_forwards")
	older["pod-1/results.json"] = judgeRecordJSON(lacking)
	for _, row := range []struct {
		name    string
		objects map[string][]byte
		job     jobj
		want    string
	}{
		{"one attempt that ended", first, judgeTestJob(judgeTestRun, 0, 1, "Complete"), ""},
		{"an attempt with no end", unended, judgeTestJob(judgeTestRun, 1, 0, "Failed"), "attempt killed (A5)"},
		{"a second pod that failed before its driver", second, judgeTestJob(judgeTestRun, 2, 0, "Failed"), "attempt killed (A5)"},
		{"a second pod that stored nothing", first, judgeTestJob(judgeTestRun, 1, 1, "Complete"), "ran 2 pods, and storage holds the attempts of 1"},
		{"the record of an older harness", older, judgeTestJob(judgeTestRun, 0, 1, "Complete"), "/phases/* lacks role_forwards"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			prefix := RunPrefix(folder, judgeTestRun)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"+bucket+"/o")
				if path == "" {
					var items []StorageObject
					for _, name := range slices.Sorted(maps.Keys(row.objects)) {
						created := madeAt(time.Minute)
						if strings.HasPrefix(name, "pod-2") {
							created = madeAt(time.Hour)
						}
						items = append(items, StorageObject{Name: prefix + name, Bucket: bucket, Generation: 7, Size: uint64(len(row.objects[name])), TimeCreated: created})
					}
					writeAnswer(w, http.StatusOK, workloadRaw(jobj{"kind": "storage#objects", "items": items}))
					return
				}
				data, stored := row.objects[strings.TrimPrefix(path, "/"+prefix)]
				switch {
				case !stored:
					http.NotFound(w, r)
				case r.URL.Query().Get("alt") == "media":
					_, _ = w.Write(data)
				default:
					writeAnswer(w, http.StatusOK, workloadRaw(StorageObject{Name: strings.TrimPrefix(path, "/"), Bucket: bucket, Generation: 7, Size: uint64(len(data))}))
				}
			}))
			defer server.Close()
			job := filepath.Join(t.TempDir(), "job.json")
			if err := os.WriteFile(job, workloadRaw(row.job), 0o600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err := runJudgeCommand(t.Context(), storageTestClient(server), []string{"-check", "h-v-job", "-bucket", bucket, "-results-folder", folder, "-run", judgeTestRun, "-job-record", job}, &out)
			if (err == nil) != (row.want == "") || err != nil && !strings.Contains(err.Error(), row.want) {
				t.Fatalf("the command ends with %v, want %q\n%s", err, row.want, out.String())
			}
		})
	}
}

func TestAnErrorBesideFullVerdictsFailsTheReport(t *testing.T) {
	t.Parallel()
	manifest, _ := CheckClauseManifest("h-v-job")
	pass := passingJudge(manifest, SideA, "", ClausePass)
	reg := newJudgeRegistry()
	reg.addCheck("h-v-job", "", func(ctx context.Context, in *JudgeInput) ([]ClauseVerdict, error) {
		verdicts, _ := pass(ctx, in)
		return verdicts, errors.New("one read of the evidence was cut short")
	})
	if r := judgeOK(t, reg, "h-v-job", judgeRunOf("h-v-job"), JudgeOptions{}); r.Passed || r.Status != ReportFail || !strings.Contains(r.Error, "cut short") {
		t.Errorf("a judge's error beside a pass of each clause reads %s passed=%v (%s)", r.Status, r.Passed, r.Error)
	}
}
