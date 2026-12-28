package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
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
	files                  fstest.MapFS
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

func madeFrom(file string) *madeCase { return madeFromFiles(committedRunFiles, file) }

func madeFromFiles(files fs.FS, file string) *madeCase {
	record := made(newMadeRecord(files, file, testHarnessCommit, judgeTestRun))
	return &madeCase{madeRecord: record, store: judgeTestStore(record.stored), events: jobj{"run_end_stop": []any{record.endStop}}, faults: jobj{}, drives: jobj{}}
}

func once(build func() *madeCase) func() jobj {
	whole := sync.OnceValues(func() (jobj, []byte) {
		m := build().jobj()
		return m, judgeRecordJSON(m)
	})
	return func() jobj {
		m, data := whole()
		again := madeJSON[jobj](json.RawMessage(data))
		again[judgeTestStoreKey] = maps.Clone(m[judgeTestStoreKey].(judgeTestStore))
		if files, edited := m[judgeTestRunFilesKey]; edited {
			again[judgeTestRunFilesKey] = files
		}
		return again
	}
}

func (c *madeCase) jobj() jobj {
	if c.record.Status == StatusFailed {
		m := madeJSON[jobj](c.record)
		m[judgeTestStoreKey] = c.store
		return m
	}
	record := made(c.finish())
	record.Events, record.Faults, record.Drives, record.Replay = workloadRaw(c.events), workloadRaw(c.faults), workloadRaw(c.drives), workloadRaw(c.replay)
	m := madeJSON[jobj](record)
	m[judgeTestStoreKey] = c.store
	if c.files != nil {
		m[judgeTestRunFilesKey] = c.files
	}
	return m
}

func (c *madeCase) event(p *PhaseRecord, started time.Time, fields jobj) []any {
	e := jobj{"phase": p.Name, "at_s": started.Sub(p.StartedAt).Seconds(), "started_at": started, "ended_at": started.Add(10 * time.Second),
		"params": jobj{}, "outcome": "made", "not_run_route": nil, "error": nil, "evidence": []any{}}
	maps.Copy(e, fields)
	return []any{e}
}

func (c *madeCase) register(p *PhaseRecord, session int, listener string, at time.Time) RegistrationTranscript {
	r := c.registration(madeSession(session), listener, at.Add(-500*time.Millisecond), at)
	p.Registrations = append(p.Registrations, r)
	return r
}

func registerTogether(m jobj, event string, together int) {
	e := first(m["events"].(jobj)[event])
	e["most_registrations_in_flight"] = together
	from, until := madeJSON[time.Time](e["started_at"]), madeJSON[time.Time](e["ended_at"])
	for _, r := range phaseOf(m, 0)["registration_transcripts"].([]any) {
		registration := r.(jobj)
		if sent := madeJSON[time.Time](registration["SentAt"]); sent.Before(from) || sent.After(until) {
			continue
		}
		if together--; together < 0 {
			registration["SentAt"] = registration["At"]
		}
	}
}

func (c *madeCase) receive(p *PhaseRecord, session int, listener, subject string, at time.Time) FrameTranscript {
	return c.deliver(p, session, listener, subject, at, at.Add(time.Millisecond), false)
}

func (c *madeCase) deliver(p *PhaseRecord, session int, listener, subject string, stored, received time.Time, control bool) FrameTranscript {
	frame := p.Frames[len(p.Frames)-1]
	frame.SessionID, frame.ListenerInstance, frame.Subject, frame.StreamSeq = madeSession(session), listener, subject, frame.StreamSeq+1
	frame.StoredAt, frame.ReceivedAt, frame.AnsweredAt = stored, received, received
	frame.ReceiptAt = &frame.AnsweredAt
	frame.ReplyInbox = "_INBOX.made." + frame.SessionID
	frame.ReplySubject = frame.ReplyInbox + ".1"
	p.Frames = append(p.Frames, frame)
	p.StoredMessages = append(p.StoredMessages, StoredMessage{StreamSeq: frame.StreamSeq, Control: control})
	return frame
}

const (
	madeEventRevoked  = 2
	madeEventMessages = 2
)

func madeEventsFile(name string) fstest.MapFS {
	var file jobj
	if err := yaml.Unmarshal(made(committedRunFiles.ReadFile(name)), &file); err != nil {
		panic(err)
	}
	phase := first(file["phases"])
	profile := made(ResolveProfile(made(CommittedProfiles()), phase["profile"].(string), "1", nil))
	phase["axes"] = jobj{"live_sessions": madeEventSessions / profile.Axes.LiveSessions.Value}
	for _, event := range phase["events"].([]any) {
		for param, value := range map[string]int{"sessions": madeEventRevoked, "messages_after_move": madeEventMessages} {
			if _, stated := event.(jobj)[param]; stated {
				event.(jobj)[param] = value
			}
		}
	}
	return fstest.MapFS{name: {Data: workloadRaw(file)}, memoryRunFile: {Data: made(committedRunFiles.ReadFile(memoryRunFile))}}
}

func madeEvents() *madeCase {
	const file = "runs/h-v-events.yaml"
	files := madeEventsFile(file)
	c := madeFromFiles(files, file)
	c.files = files
	p := &c.phases[0]
	at := func(minutes int) time.Time { return p.StartedAt.Add(time.Duration(minutes) * time.Minute) }
	topic := func(session int) string { return "notifications.team." + madeSession(session) }
	send := func(session int, listener string, stored, received time.Time) MovedMessage {
		return madeStored(c.deliver(p, session, listener, topic(session), stored, received, true))
	}
	timing := func(session int, listener string, started, origin, through time.Time, waited *MovedMessage) SessionTiming {
		timing := SessionTiming{SessionID: madeSession(session), ListenerInstance: listener, EventStartedAt: started, Phase: &p.Name, Step: p.Step, OriginAt: &origin, ThroughAt: through}
		if waited != nil {
			received := p.Frames[len(p.Frames)-1].ReceivedAt
			timing.StreamSeq, timing.StoredAt = &waited.Stored.StreamSeq, &waited.Stored.StoredAt
			timing.ObservedAt, timing.MS = &received, new(float64(received.Sub(origin))/float64(time.Millisecond))
		}
		return timing
	}
	listeners := c.listeners()
	for n := madeSessions; n < madeEventSessions; n++ {
		c.register(p, n, listeners[n%2], p.StartedAt)
	}
	const slow, absent, revoked = 0, 1, madeEventSessions - madeEventRevoked

	reconnect := at(5)
	closed, again := reconnect.Add(500*time.Millisecond), reconnect.Add(time.Second)
	var waited []MovedMessage
	var lines []workloadEventLine
	for n := range madeEventSessions {
		r := c.register(p, n, listeners[(n+1)%2], again.Add(time.Second))
		message := send(n, r.ListenerInstance, closed.Add(100*time.Millisecond), again.Add(1500*time.Millisecond))
		current := timing(n, r.ListenerInstance, reconnect, again, reconnect.Add(10*time.Second), &message)
		current.RegisteredAt = &r.At
		waited, lines = append(waited, message), append(lines, workloadEventLine{current.ThroughAt, "current_again", current})
	}
	c.events["reconnect_all"] = c.event(p, reconnect, jobj{"step": *p.Step, "sessions": madeEventSessions, "all_closed_at": closed, "reconnect_at": again, "messages_waiting": madeEventSessions,
		"most_registrations_in_flight": madeEventSessions, "not_current": 0, "registered_again": latencySummary(slices.Repeat([]float64{1000}, madeEventSessions)),
		"current_again": latencySummary(slices.Repeat([]float64{1500}, madeEventSessions)), "timing_observations": ObservationParts{Parts: []string{c.part(lines...)}, Count: madeEventSessions},
		"evidence": []EventEvidence{madeShown("messages_waiting", closed, waited)}})

	var slowed []MovedMessage
	for i := range slowMessages {
		slowed = append(slowed, send(slow, listeners[1], at(8), at(8).Add(time.Millisecond)))
		frame := &p.Frames[len(p.Frames)-1]
		frame.AnsweredAt = frame.ReceivedAt.Add(time.Duration(i) * SlowRecipientInterval)
		frame.ReceiptAt = new(frame.AnsweredAt)
	}
	c.events["slow_recipients"] = c.event(p, at(8), jobj{"share": 0.1, "sessions": 1, "sessions_left_out": 0, "receipt_waits": latencySummary([]float64{10_000, 20_000}), "evidence": []EventEvidence{madeShown("messages_stored", at(8), slowed)}})
	c.events["absent_recipients"] = c.event(p, at(11), jobj{"share": 0.05, "sessions": 1, "sessions_left_out": 0, "evidence": []EventEvidence{madeShown("messages_stored", at(11),
		[]MovedMessage{{SessionID: madeSession(absent), Stored: StoredMessage{StreamSeq: 5000, Subject: topic(absent), StoredAt: at(11)}}})}})

	down := at(14).Add(15 * time.Second)
	up := down.Add(time.Minute)
	c.events["kill_nats_server"] = c.event(p, at(14), jobj{"server": "nats-2", "stream_leader_before": "nats-1", "stream_leader_at_kill": "nats-2", "stream_leader_after": "nats-0", "led_meta_group": false,
		"killed_at": down, "restarted_at": up, "stream_accepts_again_ms": 850.0, "server_serves_again_ms": 61500.0, "ended_at": up.Add(2 * time.Second),
		"evidence": []EventEvidence{madeShown("nats_down", down, jobj{"server_id": "NFIRST"}), madeShown("nats_back", up, jobj{"server_id": "NSECOND", "served_at": down.Add(61500 * time.Millisecond)}),
			madeShown("stream_publish_accepted", up, StreamAcceptance{SentAt: down.Add(800 * time.Millisecond), AcceptedAt: down.Add(850 * time.Millisecond)})}})

	missed := 0
	var sessions []R3RevokedSession
	var sent []PathMessage
	var shown []EventEvidence
	pathOf := map[uint64]string{}
	for i := range madeEventRevoked {
		id, cut := revoked+i, at(17).Add(time.Duration(1+7*i)*time.Second)
		sessions = append(sessions, R3RevokedSession{SessionID: madeSession(id), RevokedAt: cut})
		shown = append(shown, madeShown("admitted_before", cut, jobj{"session_id": madeSession(id), "servers": jobServers}), madeShown("admitted_after", cut, jobj{"session_id": madeSession(id), "servers": []string{}}))
		for offset := -revokeLead; offset <= revokedWatch; offset += 500 * time.Millisecond {
			for _, path := range sessionPathNames {
				subject, stored := contracts.LegacyAgentSubject(madeSession(id)), cut.Add(offset+map[string]time.Duration{pathRole: 10 * time.Millisecond, pathTopic: 20 * time.Millisecond}[path])
				if path == pathTopic {
					subject = topic(id)
				}
				message := PathMessage{SessionID: madeSession(id), Path: path, Stored: StoredMessage{StreamSeq: uint64(6000 + missed), Subject: subject, StoredAt: stored}}
				if offset < 0 {
					message.Stored = madeStored(c.deliver(p, id, listeners[(id+1)%2], subject, stored, stored.Add(time.Millisecond), true)).Stored
				} else {
					missed++
				}
				sent, pathOf[message.Stored.StreamSeq] = append(sent, message), path
			}
		}
	}
	cutOff := EventRecord{Name: "revoke_credential", Fields: map[string]any{"sessions": sessions}, Evidence: append(shown, madeShown("sent_on_paths", at(17), sent))}
	completeRevocations(&cutOff, p.Frames, func(seq uint64) string { return pathOf[seq] })
	c.events["revoke_credential"] = c.event(p, at(17), jobj{"step": *p.Step, "sessions_left_out": 0, "sessions": cutOff.Fields["sessions"], "evidence": cutOff.Evidence, "ended_at": at(17).Add(14 * time.Second)})

	stop := at(20)
	for _, session := range []int{1, 3, 5, 7} {
		c.register(p, session, "machine-0-b", stop.Add(time.Second))
	}
	var after []MovedMessage
	for _, session := range []int{3, 5} {
		after = append(after, send(session, "machine-0-b", stop.Add(1500*time.Millisecond), stop.Add(1600*time.Millisecond)))
	}
	successor := []MovedMessage{send(3, "machine-0-b", stop.Add(3*time.Second), stop.Add(3100*time.Millisecond))}
	c.events["rolling_restart"] = c.event(p, stop, jobj{"machine_id": "machine-0", "old_instance_id": "machine-0-a", "new_instance_id": "machine-0-b", "new_ready_at": stop, "sigterm_at": stop,
		"moved_sessions": 4, "most_registrations_in_flight": 4, "messages_after_move": madeEventMessages, "unanswered_within_bound": 0, "next_delivery": latencySummary([]float64{100, 100}), "no_delivery": 0,
		"evidence": []EventEvidence{madeShown("post_move_stored", stop, after), madeShown("process_wait", stop.Add(2*time.Second), jobj{}), madeShown("stored_after_old_process_ended", stop.Add(3*time.Second), successor)}})

	kill := at(25)
	killed := kill.Add(time.Second)
	waited, lines, after = nil, nil, nil
	for _, session := range []int{0, 2, 4, 6} {
		c.register(p, session, "machine-0-b", killed.Add(time.Second))
		next := timing(session, "machine-0-b", kill, killed, p.EndedAt, nil)
		if session == 2 || session == 4 {
			message := send(session, "machine-0-b", killed.Add(200*time.Millisecond), killed.Add(time.Duration(session)*time.Second))
			next = timing(session, "machine-0-b", kill, killed, p.EndedAt, &message)
			waited = append(waited, message)
		}
		lines = append(lines, workloadEventLine{p.EndedAt, "next_delivery", next})
	}
	for _, session := range []int{2, 4} {
		after = append(after, send(session, "machine-0-b", killed.Add(5*time.Second), killed.Add(5100*time.Millisecond)))
	}
	c.events["kill_delivering_replica"] = c.event(p, kill, jobj{"step": *p.Step, "machine_id": "machine-1", "instance_id": "machine-1-a", "killed_at": killed, "moved_sessions": 4, "most_registrations_in_flight": 4,
		"messages_after_move": madeEventMessages, "messages_waiting": len(waited), "stored_after_kill": latencySummary([]float64{200, 200}), "next_delivery": latencySummary([]float64{2000, 4000}), "no_delivery": 0,
		"timing_observed_through_at": p.EndedAt, "timing_observations": ObservationParts{Count: len(lines), Parts: []string{c.part(lines...)}},
		"evidence": []EventEvidence{madeShown("messages_waiting", killed, waited), madeShown("post_move_stored", killed, after)}})

	for name := range c.events {
		event := first(c.events[name])
		if evidence, shown := event["evidence"].([]EventEvidence); shown {
			if own := made(ownMessages(evidence, p.Frames)); own != nil {
				event["own_messages"] = own
			}
		}
	}
	p.count(len(p.Frames) + missed + 1)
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
	return made(judgeDriveLog(drive, parseDriveLogLines(made(os.ReadFile(filepath.Join("testdata", "captured", "drive-logs", drive+".txt"))))))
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
				"stored_mention": []any{jobj{"event_id": "m1", "path": mentionSend, "at": jt(121 * time.Second)}},
				"log":            madeDriveLog("held_first_delivery_mention"),
			}, nil)
		},
		"role_holder_kill": func() {
			c.drive(p, "role_holder_kill", jobj{"deliveries_to_next_holder": jobj{"role": "load-role-0", "former_holder": "former", "next_holder": "next", "owed": jlist("e1"),
				"received": []any{jobj{"event_id": "e1", "receiver": "next", "at": jt(time.Minute)}}},
				"kept_role_message": jobj{"role": "load-role-unheld", "event_id": "k1", "sent_at": jt(time.Minute), "next_holder": "next", "claimed_at": jt(61 * time.Second),
					"stored":   []any{jobj{"stream_seq": 41, "subject": bus.KeptRoleSubject("load-role-unheld"), "at": jt(time.Minute)}},
					"received": []any{jobj{"event_id": "k1", "receiver": "next", "stream_seq": 42, "at": jt(61 * time.Second)}}},
				"log": madeDriveLog("role_holder_kill")}, nil)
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
		frame.ReplyInbox = "_INBOX.made." + frame.SessionID
		frame.ReplySubject = frame.ReplyInbox + ".1"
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
	p.count(deliveries)
	for n := range p.Counts.Stored - deliveries {
		cut.Stored = append(cut.Stored, StoredMessage{StreamSeq: uint64(deliveries + n + 1), Subject: "notifications.github.made", StoredAt: p.RampEndAt})
	}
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
	p.count(madeMessages + 1)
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
	var away []string
	for n := range int(math.Ceil(c.run.Phases[0].Profiles[0].Axes.LiveSessions.Value * 0.1)) {
		away = append(away, madeSession(madeSessions+n))
	}
	c.faults["count_at_send"] = c.event(p, p.StartedAt, jobj{"absent_share": 0.1, "delivered_counter": jobj{"before": 10, "after": 10 + receipts + excess, "delta": receipts + excess}, "distinct_receipts": receipts, "excess": excess,
		"fault_seen": true, "snapshots": snapshots, "boundaries": madeBoundaries(p),
		"evidence": []EventEvidence{madeShown("absent_sessions", p.ComparisonCutAt, away), madeShown("metrics_"+metricsStart, p.RampEndAt, reads[metricsStart]), madeShown("metrics_"+metricsAfter, p.EndedAt, reads[metricsAfter])}})
	return c
}

func madeStoreFaults() *madeCase {
	c := madeFrom("runs/h-v-events-faults.yaml")
	const former, next, role = 0, 2, "load-role-0"
	for i := range c.phases {
		p := &c.phases[i]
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
		p.count(len(p.Frames))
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

func madeUndecided() *madeCase {
	c := madeEvents()
	p := &c.phases[0]
	const added = "notifications.team.made-added"
	r := c.registration(madeSession(0), c.listeners()[0], p.RampEndAt.Add(100*time.Millisecond), p.RampEndAt.Add(900*time.Millisecond))
	r.Topics = append(r.Topics, added)
	p.Registrations = append(p.Registrations, r)
	p.UndecidedDeliveries = append(p.UndecidedDeliveries, LostDelivery{SessionID: r.SessionID, StreamSeq: p.StoredMessages[len(p.StoredMessages)-1].StreamSeq + 1, Subject: added,
		StoredAt: p.RampEndAt.Add(500 * time.Millisecond), Reason: UndecidedFollowChanging})
	p.count(len(p.StoredMessages) + 1)
	p.Counts = new(p.recount(c.changes(), madeSettle).summary)
	return c
}

func madeDroppedSeries() *madeCase {
	return madeWithoutSeries("runs/controls/h-v-job-drop-listener-series.yaml")
}

func madeWithoutSeries(file string) *madeCase {
	c := madeFrom(file)
	rule := &c.evaluator.Rules[slices.IndexFunc(c.evaluator.Rules, func(r EvaluatorRule) bool { return r.Alert == "envoy_session_without_consumer" })]
	gone := rule.Series
	rule.Status, rule.MissingSeries = ruleNotServed, gone
	for i, metrics := range c.evaluator.MetricsAtStart {
		body := string(c.store[metricsAtStartObject(metrics.InstanceID)])
		for _, series := range gone {
			body = strings.ReplaceAll(body, series+" 0\n", "")
		}
		c.evaluator.MetricsAtStart[i].SHA256, c.evaluator.MetricsAtStart[i].Bytes = sha256Hex([]byte(body)), len(body)
		c.store[metricsAtStartObject(metrics.InstanceID)] = []byte(body)
	}
	return c
}

func madeMissingDigest() *madeCase {
	c := madeFrom("runs/controls/h-v-job-no-such-digest.yaml")
	for i := range c.record.Builds {
		build := &c.record.Builds[i]
		build.BinarySHA256, build.Error = nil, new("crane export "+*build.Digest+": MANIFEST_UNKNOWN: manifest unknown")
	}
	c.record.Status, c.record.LoadOffered, c.record.Failures = StatusFailed, false, buildFailures(c.record.Builds)
	c.record.EventParts, c.record.ProcessOutput, c.record.Finalizers = []ObjectRef{}, []ProcessOutput{}, []FinalizerResult{}
	c.record.Execution.Artifacts, c.record.Finalization = nil, nil
	c.record.Harness.Rules, c.record.Harness.Prometheus = nil, nil
	return c
}

func madeAudit() *madeCase {
	c := madeFrom("runs/h-v-api-audit.yaml")
	accounts := clusterAccounts(c.run)
	audit := AuditRecord{StreamConsumerStartedAt: new(madeAt(150 * time.Second)), Holds: []AuditHoldRecord{}, Failures: []FailureRecord{}, Subjects: *madeObject(auditSubjectsObject)}
	const calls = 1000
	drained := c.record.Finalization.StopStartedAt.Add(time.Second)
	for _, server := range jobServers {
		audit.Connections = append(audit.Connections, AuditConnectionRecord{Server: server, ServerID: madeServerID(server), ConnectedAt: madeAt(0), Subscriptions: []string{">"},
			PendingLimits: AuditPendingLimitsRecord{Msgs: 1000000, Bytes: 1 << 30}})
		for _, account := range accounts {
			audit.Readiness = append(audit.Readiness, made(c.auditReadiness(server, account, madeAt(5*time.Second))))
		}
		audit.QuietPoint = append(audit.QuietPoint, AuditQuietRecord{Server: server, AuditVarzPoint: made(c.auditPoint(server, "quiet.json", madeAt(10*time.Second), 0))})
		total := int64(calls * len(c.steps))
		audit.Drain = append(audit.Drain, made(c.auditDrain(server, drained, total)))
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
			s.Servers = append(s.Servers, AuditStepServer{Server: server, APITotalDelta: calls, Advisories: calls,
				First:  made(c.auditPoint(server, fmt.Sprintf("first-%d.json", i), step.StartedAt.Add(-9*time.Minute), int64(i*calls))),
				Second: made(c.auditPoint(server, fmt.Sprintf("second-%d.json", i), step.EndedAt, int64((i+1)*calls)))})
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
	published, publish := c.published(p, uint64(sent+1))
	lines = append(lines, published)
	p.RequestAnswers = &ObservationParts{Parts: []string{c.part(lines...)}, Count: len(lines)}
	webhooks := AnswerSummary{LatencySummary: latencySummary(ms), ByStatus: statuses}
	none := AnswerSummary{ByStatus: map[string]int{}}
	p.Answers = &R3Answers{SendDirect: none, SendRole: none, Publish: publish, Webhook: webhooks}
	corpus := c.run.Run.Corpus
	c.replay = jobj{"corpus": jobj{"name": corpus.Name, "source": "fixtures", "manifest_object": "in/made/" + corpus.Name + "/manifest.json", "manifest_sha256": corpus.ManifestSHA256, "manifest_object_generation": "1", "deliveries": 38, "files_verified": true},
		"rate_per_s": rate, "offered_per_s": rate, "sent": sent, "answers": webhooks, "foreign_secret": jobj{"sent": 1, "refused": 1}}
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
	name, clause, says string
	change             func(m jobj)
}

func ownDriveListener(m jobj, drive string, outlives time.Duration) {
	instance, end := "own-"+programListener, madeJSON[time.Time](workloadRaw(phaseOf(m, 0)["started_at"])).Add(outlives)
	for _, list := range []string{"programs", "process_output"} {
		for _, row := range m[list].([]any) {
			if row.(jobj)["program"] != programListener {
				continue
			}
			own := maps.Clone(row.(jobj))
			own["instance_id"] = instance
			if list == "programs" {
				own["drive"], own["measured"], own["ended_at"] = drive, false, end
			} else {
				own["wait_result"] = maps.Clone(own["wait_result"].(jobj))
				own["wait_result"].(jobj)["at"] = end
			}
			m[list] = append(m[list].([]any), own)
			break
		}
	}
	for _, finalizer := range m["finalizers"].([]any) {
		if record, counted := finalizer.(jobj)["record"].(jobj); counted && record["process_outputs"] != nil {
			record["process_outputs"] = len(m["process_output"].([]any))
		}
	}
}

func answerThrough(m jobj, inbox string) {
	frame := first(phaseOf(m, 0)["recipient_transcripts"])
	frame["ReplyInbox"], frame["ReplySubject"] = inbox, inbox+".1"
}

func first(list any) jobj { return list.([]any)[0].(jobj) }

func setTo(m jobj, keep ...string) {
	for key := range m {
		if !slices.Contains(keep, key) {
			delete(m, key)
		}
	}
}

func rewriteDeliveries(m jobj, edit func(row jobj) bool) {
	rewriteParts(m, func(line jobj) bool { return line["kind"] != "webhook_delivery" || edit(line["value"].(jobj)) })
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
// clause that names that part and in the words of the part. "record" is the refusal of a record that
// its schema does not allow, "run" the failure of a record whose run is not the one its committed
// file states, and "whole" that of a part which belongs to no clause of the check.
func TestEachCheckFailsARecordThatLacksItsEvidence(t *testing.T) {
	t.Parallel()
	for _, check := range []struct {
		name string
		make func() *madeCase
		opts JudgeOptions
		rows []evidenceRow
	}{
		{"h-v-job", func() *madeCase { return madeFrom("runs/h-v-job-head.yaml") }, JudgeOptions{}, []evidenceRow{
			{"one NATS server listed three times", "job.cluster", "holds server nats-0 3 times, not once", func(m jobj) {
				cluster := m["cluster"].(jobj)
				server := first(cluster["servers"])
				cluster["servers"] = []any{server, server, server}
			}},
			{"Dispatch's build identity deleted", "job.target-identity", "names no build of dispatch as its run file states it", func(m jobj) { m["builds"] = m["builds"].([]any)[:1] }},
			{"only stored and the latency left in counts, with no steps, no process output and no finalizers", "record", "/phases/*/counts lacks absent, delivered, delivered_twice, eligible, gaps, lost, undecided", func(m jobj) {
				setTo(phaseOf(m, 0)["counts"].(jobj), "stored", "storage_to_receipt")
				m["steps"], m["process_output"], m["finalizers"] = []any{}, []any{}, []any{}
			}},
			{"two NATS servers with one id", "job.cluster", "server nats-1 has no id of its own (\"NMADENATS0\")", func(m jobj) {
				servers := m["cluster"].(jobj)["servers"].([]any)
				servers[1].(jobj)["server_id"] = servers[0].(jobj)["server_id"]
			}},
			{"a fourth NATS server", "job.cluster", "names server \"nats-3\", which is none of the run's", func(m jobj) {
				cluster := m["cluster"].(jobj)
				cluster["servers"] = append(cluster["servers"].([]any), jobj{"name": "nats-3", "server_id": "NFOURTH", "client_port": 1, "monitor_port": 2, "prof_port": 3})
			}},
			{"a build that the run file does not state", "job.target-identity", "names 3 builds under test, and its run file 2", func(m jobj) {
				extra := maps.Clone(first(m["builds"]))
				extra["program"] = "other"
				m["builds"] = append(m["builds"].([]any), extra)
			}},
			{"no output of one listener", "job.durable-results", "holds no output of listener machine-0-a", func(m jobj) { m["process_output"] = m["process_output"].([]any)[1:] }},
			{"no output of the evaluator", "job.durable-results", "holds no output of the evaluator's prometheus", func(m jobj) {
				m["process_output"] = m["process_output"].([]any)[:len(m["process_output"].([]any))-1]
			}},
			{"a phase that the run file does not state", "job.profile", "holds 2 phase(s) and steps, and its run file states 1", func(m jobj) {
				extra := maps.Clone(phaseOf(m, 0))
				extra["name"] = "another"
				m["phases"] = append(m["phases"].([]any), extra)
			}},
			{"a phase of another name", "job.profile", "phase 0 is another, and its run file's is one-times/0", func(m jobj) { phaseOf(m, 0)["name"] = "another" }},
			{"a phase at scale 10", "job.profile", "ran at scale \"10\"", func(m jobj) { phaseOf(m, 0)["profile"].(jobj)["scale"] = "10" }},
			{"a ramp of two minutes in place of one", "job.profile", "ramped for 2m0s, not the 1m0s", func(m jobj) {
				phaseOf(m, 0)["started_at"] = made(time.Parse(time.RFC3339Nano, phaseOf(m, 0)["ramp_end_at"].(string))).Add(-2 * time.Minute)
			}},
			{"a workload that the head's build could not run", "job.not-served", "question_map was not run for route GET /api/v2/references/questions", func(m jobj) {
				m["not_run"] = []any{jobj{"name": "question_map", "build": programDispatch, "route": "GET /api/v2/references/questions", "before_counters": false}}
			}},
			{"no rule in a run that starts the probe", "job.not-served", "holds rule envoy_delivery/envoy_probe_stopped 0 times, not once", func(m jobj) {
				editRunFile(m, func(file jobj) {
					file["builds"] = append(file["builds"].([]any), jobj{"program": programProbe, "commit": "head"})
					file["programs"] = append(file["programs"].([]any), jobj{"program": programProbe, "generations": []any{jobj{"instance_id": "probe-a", "address": "127.0.0.1:18100", "inbox_prefix": "_INBOX.probe-a", "nats_user": "probe-a"}}})
				})
				m["evaluator"].(jobj)["rules"] = []any{}
			}},
			{"no steps", "job.durable-results", "holds the reads of 0 step(s), and its run file states 1", func(m jobj) { m["steps"] = []any{} }},
			{"no process output", "job.durable-results", "holds no output of dispatch dispatch-a", func(m jobj) { m["process_output"] = []any{} }},
			{"no finalizers", "job.durable-results", "holds no finalizer of the run's observer core", func(m jobj) { m["finalizers"] = []any{} }},
			{"a phase of one minute at scale 10", "job.profile", "ran for 1m0s, not the 10m0s", func(m jobj) {
				endPhase(m, 0, time.Minute)
				phaseOf(m, 0)["profile"].(jobj)["scale"] = "10"
			}},
			{"half of the GitHub load sent", "job.profile", "stored_per_s_by_family/github stored 971.5 of the profile's 1942.8", func(m jobj) {
				family := phaseOf(m, 0)["load"].(jobj)["stored_by_family"].(jobj)["github"].(jobj)
				family["stored"] = family["stored"].(float64) / 2
			}},
			{"an effective run other than the committed one", "run", "run.effective.seed is 7, not 20261201", func(m jobj) {
				m["run"].(jobj)["effective"].(jobj)["seed"] = 7
			}},
			{"a rule that Prometheus never evaluated", "job.not-served", "shows no evaluation of rule envoy_delivery/envoy_registration_refused without an error (health \"ok\"", func(m jobj) {
				first(m["evaluator"].(jobj)["rules"])["transitions"] = []any{jobj{"state": "unknown", "at": nil, "read_at": madeAt(madeFirstPhase)}}
			}},
			{"service consumers compared over another window", "whole", "compares its service consumers with 8586 stored messages", func(m jobj) {
				phaseOf(m, 0)["service_consumers"].(jobj)["until"] = madeAt(madeFirstPhase)
			}},
			{"a service consumer with no word on the stored messages", "whole", "and says of 0 of its", func(m jobj) {
				census := phaseOf(m, 0)["service_consumers"].(jobj)
				census["consumers"] = []any{jobj{"name": "made-service", "created": census["from"], "durable": "made-service", "samples": 1, "first_read_at": census["from"], "last_read_at": census["until"],
					"filter_subjects": []any{"notifications.>"}, "max_delivered_stream_seq": 1, "eligible": 0, "excluded": jobj{}}}
			}},
			{"a program that does not say whether it is the edge listener", "whole", "does not say whether it is the edge listener", func(m jobj) { delete(first(m["programs"]), "edge") }},
			{"a stop at no listener of the run", "whole", "1 stops at no listener of the run", func(m jobj) { first(phaseOf(m, 0)["session_stops"])["listener_instance"] = "machine-9-a" }},
			{"a refused stop with no error", "whole", "1 stops whose status and answer disagree", func(m jobj) {
				first(phaseOf(m, 0)["session_stops"])["delete"].(jobj)["status"] = http.StatusServiceUnavailable
			}},
			{"a stop that began after its answer", "whole", "1 stops not made and answered before the phase's cut", func(m jobj) { first(phaseOf(m, 0)["session_stops"])["started_at"] = phaseOf(m, 0)["ended_at"] }},
			{"a role handed back after its session's stop", "whole", "1 role hand-backs that are not part of their stop", func(m jobj) {
				first(phaseOf(m, 0)["session_stops"])["role_hand_backs"] = []any{jobj{"role": "load-role-0", "status": 200, "error": "", "answered_at": phaseOf(m, 0)["ended_at"], "took_ms": 1}}
			}},
			{"a stop by another client than its session's", "whole", "1 stops by a client that never registered its session", func(m jobj) { first(phaseOf(m, 0)["session_stops"])["client_instance_id"] = "another" }},
			{"a stop that the record holds twice", "whole", "1 stops that stand in it twice", func(m jobj) {
				stops := phaseOf(m, 0)["session_stops"].([]any)
				phaseOf(m, 0)["session_stops"] = append(stops, stops[0])
			}},
			{"a follow that the record holds twice", "whole", "1 changes of what a session follows that no transcript of the session shows, or that stand in it twice", func(m jobj) {
				changes := m["recipient_changes"].(jobj)
				changes["follows"] = slices.Insert(changes["follows"].([]any), 0, changes["follows"].([]any)[0])
			}},
			{"a registration under another client's delivery epoch", "whole", "1 registrations of no client, or of one client under another's delivery epoch", func(m jobj) {
				first(phaseOf(m, 0)["registration_transcripts"])["DeliveryEpoch"] = "another"
			}},
			{"a NATS server's memory read as its RSS", "job.durable-results", "the memory of process nats-0 is its rss, and the harness reads that of a nats_server as its cgroup", func(m jobj) {
				for _, p := range m["processes"].([]any) {
					if p := p.(jobj); p["name"] == jobServers[0] {
						p["memory_source"] = "rss"
					}
				}
			}},
			{"consumer reads that end after the phase's cut", "job.durable-results", "consumer reads that do not end between its load and its cut", func(m jobj) { phaseOf(m, 0)["stream_reads_through_at"] = m["finalization"].(jobj)["completed_at"] }},
			{"a rule whose evaluation ended in an error", "job.not-served", "last error \"query timed out\"", func(m jobj) {
				rule := first(m["evaluator"].(jobj)["rules"])
				rule["health"], rule["last_error"] = "err", "query timed out"
			}},
		}},
		{"h-v-production", func() *madeCase { return madeFrom("runs/h-v-production.yaml") }, JudgeOptions{MergeCommit: testHarnessCommit}, []evidenceRow{
			{"a patched listener", "production.merge-build", "controls/h-v-job-drop-listener-series.patch", func(m jobj) {
				first(m["builds"])["controls"] = []any{jobj{"path": "controls/h-v-job-drop-listener-series.patch", "sha256": jsha('c')}}
			}},
			{"another chart archive", "whole", "names the chart archive \"infra/another.tgz\"", func(m jobj) { m["cluster"].(jobj)["chart_archive"].(jobj)["path"] = "infra/another.tgz" }},
			{"five minutes in place of ten", "production.profile", "ran for 5m0s, not the 10m0s", func(m jobj) {
				endPhase(m, 0, 5*time.Minute)
			}},
		}},
		{"h-v-memory", func() *madeCase { return madeFrom("runs/h-v-memory.yaml") }, JudgeOptions{}, []evidenceRow{
			{"one server recorded three times at each step", "memory.complete", "holds server nats-0 3 times, not once", func(m jobj) {
				for _, step := range m["steps"].([]any) {
					server := first(step.(jobj)["servers"])
					step.(jobj)["servers"] = []any{server, server, server}
				}
			}},
			{"a step read at another load factor", "memory.points", "step 2 is step stepped/2 (3x), and its run file's is stepped/2 (4x)", func(m jobj) { m["steps"].([]any)[2].(jobj)["load_factor"] = 3 }},
			{"an account whose advisory subscribers no read shows", "memory.no-audit", "no /subsz read of $JS.EVENT.ADVISORY.API in account AUDIT", func(m jobj) {
				server := first(first(m["steps"])["servers"])
				server["advisory_subscribers"] = server["advisory_subscribers"].([]any)[1:]
			}},
		}},
		{"h-v-api-audit", madeAudit, JudgeOptions{}, append(auditRows(), []evidenceRow{
			{"a whole run that compares 0 with 0", "audit.whole-total", "the record says 0 and 0 for the whole run", func(m jobj) {
				whole := m["audit"].(jobj)["whole_run"].(jobj)
				whole["advisories"], whole["api_total_delta"] = 0, 0
			}},
			{"the last read of one server 5,000 calls higher", "audit.whole-total", "first and last reads lie 23000 calls apart", func(m jobj) {
				varz := first(m["audit"].(jobj)["drain"])["system_varz"].(jobj)
				varz["api_total"] = varz["api_total"].(float64) + 5000
			}},
			{"a tally that names one call, of client nobody on server nowhere", "audit.dimensions", "tallies 1 of its 3000 advisories by client", func(m jobj) {
				for _, step := range m["audit"].(jobj)["steps"].([]any) {
					tally := step.(jobj)["tally"].(jobj)
					tally["by_operation"], tally["by_client"], tally["by_server"], tally["by_account"] = jobj{"STREAM.INFO": 1}, jobj{"nobody": 1}, jobj{"nowhere": 1}, jobj{"ENVOY": 1}
				}
			}},
			{"calls of the client nobody", "audit.programs", "tallies calls of the client \"nobody\"", func(m jobj) {
				by := first(m["audit"].(jobj)["steps"])["tally"].(jobj)["by_client"].(jobj)
				name := slices.Sorted(maps.Keys(by))[0]
				by["nobody"] = by[name]
				delete(by, name)
			}},
			{"another seed than the memory run", "audit.same-schedule", "the run's seed is 7, and that of runs/h-v-memory.yaml is 20261201", func(m jobj) {
				editRunFile(m, func(file jobj) { file["seed"] = 7 })
				for i := range m["phases"].([]any) {
					phaseOf(m, i)["profile"].(jobj)["seed"] = 7
				}
			}},
			{name: "a store volume of another size than the memory run's", change: func(m jobj) {
				editRunFile(m, func(file jobj) {
					file["nats"].(jobj)["store_gib"], file["nats"].(jobj)["store_below_production"] = 30, true
				})
				cluster := m["cluster"].(jobj)
				cluster["store_volume"] = madeJSON[jobj](natsStoreRates(cluster["store_volume"].(jobj)["storage_class"].(string), 30))
			}},
			{"another NATS memory than the memory run", "audit.same-schedule", "the run's nats.memory is 64Gi, and that of runs/h-v-memory.yaml is 32Gi", func(m jobj) {
				editRunFile(m, func(file jobj) {
					file["nats"].(jobj)["memory"], file["nats"].(jobj)["sized_from"] = "64Gi", jobj{"run": "sized-run", "cgroup_peak_bytes": 40 << 30}
				})
			}},
			{"another profile version than the memory run", "audit.same-schedule", "ran profile version \"another-version\"", func(m jobj) {
				phaseOf(m, 0)["profile"].(jobj)["version"] = "another-version"
			}},
			{"steps that hold no R4 read", "audit.cost-reads", "its read 0 is not complete: not read", func(m jobj) {
				for _, step := range m["steps"].([]any) {
					for _, server := range step.(jobj)["servers"].([]any) {
						for _, name := range []string{"heap_profile", "heap_debug1", "varz", "raftz", "memory_current", "memory_stat"} {
							read := server.(jobj)[name].(jobj)
							read["completed_at"], read["object"], read["error"] = nil, nil, "not read"
						}
					}
				}
			}},
			{"a scheduled nojs_requests that the record lost", "audit.same-schedule", "names the events [] and the fault \"\", and its run file [nojs_requests]", func(m jobj) {
				editRunFile(m, func(file jobj) {
					file["audit"].(jobj)["nojs"] = true
					first(file["phases"])["events"] = []any{jobj{"event": "nojs_requests", "at": "2m", "share": 0.1}}
				})
			}},
			{"no run file of the memory check", "audit.same-schedule", "open runs/h-v-memory.yaml: file does not exist", func(m jobj) {
				editRunFile(m, func(jobj) {})
				delete(m[judgeTestRunFilesKey].(fstest.MapFS), memoryRunFile)
			}},
			{"steps that the memory run does not have", "audit.same-schedule", "at 6 times for 5m0s after a ramp of 1m0s, which is no step of runs/h-v-memory.yaml", func(m jobj) {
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
			{"a phase of no length", "replay.rate", "ran for 0s, not the 10m0s", func(m jobj) { phaseOf(m, 0)["ended_at"] = phaseOf(m, 0)["ramp_end_at"] }},
			{"no delivery rows", "replay.answers", "counts 18000 deliveries answered map[200:17999 401:1], and its rows show 0 answered", func(m jobj) {
				rewriteParts(m, func(jobj) bool { return false })
			}},
			{"no delivery rows, and a replay that counts none", "replay.answers", "holds the row of no replayed delivery", func(m jobj) {
				rewriteParts(m, func(jobj) bool { return false })
				m["replay"].(jobj)["sent"], m["replay"].(jobj)["answers"] = 0, AnswerSummary{ByStatus: map[string]int{}}
			}},
			{"a delivery row of another form, which the replay does not count", "replay.answers", "the row of a replayed delivery does not read", func(m jobj) {
				changed := false
				rewriteDeliveries(m, func(row jobj) bool {
					if !changed && row["foreign_secret"] == false {
						changed, row["status"] = true, "accepted"
					}
					return true
				})
				answers := m["replay"].(jobj)["answers"].(jobj)
				by := answers["by_status"].(jobj)
				m["replay"].(jobj)["sent"], answers["count"], by["200"] = m["replay"].(jobj)["sent"].(float64)-1, answers["count"].(float64)-1, by["200"].(float64)-1
			}},
			{"a run file with no corpus", "replay.corpus", "the run file names no corpus", func(m jobj) {
				editRunFile(m, func(file jobj) {
					delete(file, "corpus")
					delete(first(file["phases"]), "replay_rate_per_s")
				})
			}},
			{"both rates 1 a second", "replay.rate", "ran at a stated 1/s, and its run file states 30/s", func(m jobj) {
				m["replay"].(jobj)["rate_per_s"], m["replay"].(jobj)["offered_per_s"] = 1, 1
			}},
			{"a corpus that the repository does not commit", "replay.public-input", "which is the manifest of no corpus this repository commits", func(m jobj) {
				m["replay"].(jobj)["corpus"].(jobj)["manifest_sha256"] = jsha('a')
			}},
		}},
		{"h-v-profiles", func() *madeCase { return madeFrom("runs/h-v-profiles-axes.yaml") }, JudgeOptions{}, []evidenceRow{
			{"one phase with only a name and a version", "record", "/phases/*/profile lacks axes, provisional, scale, seed, steps", func(m jobj) {
				p := phaseOf(m, 0)
				setTo(p, "name", "profile")
				setTo(p["profile"].(jobj), "version")
				m["phases"] = []any{p}
			}},
			{"a provisional profile recorded as final", "whole", "as provisional false, the profiles file as true", func(m jobj) { phaseOf(m, 0)["profile"].(jobj)["provisional"] = false }},
			{"an axis multiplied by 1.5", "profiles.independent-offer", "with the axes map[session_starts_and_ends_per_min:1.5], not at", func(m jobj) {
				axes := phaseOf(m, 0)["profile"].(jobj)["axes"].(jobj)
				for axis := range axes {
					axes[axis] = 1.5
				}
			}},
			{"a phase of one minute", "profiles.independent-offer", "ran for 1m0s, not the 20m0s", func(m jobj) {
				endPhase(m, 0, time.Minute)
			}},
		}},
		{"h-v-drive-events", func() *madeCase { return madeDrives("runs/h-v-drive-events.yaml") }, JudgeOptions{}, append(driveLogRows(), []evidenceRow{
			{"the killed holder as the receiver of each message owed to the next one", "drives.role-kill", "owed message e1 went to former, which is not the next holder", func(m jobj) {
				value := driveReadOf(m, "role_holder_kill", "deliveries_to_next_holder")["value"].(jobj)
				for _, received := range value["received"].([]any) {
					received.(jobj)["receiver"] = value["former_holder"]
				}
			}},
			{"resends with no send time that are no duplicates and have other event ids", "drives.resends", "was answered 200 \"\" (event \"other-0\"", func(m jobj) {
				for i, answer := range driveReadOf(m, "resend_in_process", "answers")["value"].([]any)[2:] {
					delete(answer.(jobj), "sent_at")
					delete(answer.(jobj), "duplicate")
					answer.(jobj)["event_id"] = fmt.Sprintf("other-%d", i)
				}
			}},
			{"a webhook replay with no original delivery", "drives.replay-inflight", "holds no answer to its webhook_delivery", func(m jobj) {
				answers := driveReadOf(m, "webhook_replay_in_process", "answers")
				answers["value"] = answers["value"].([]any)[1:]
			}},
			{"a replay sent once its original was answered", "drives.replay-inflight", "not while its original was in process", func(m jobj) {
				driveReadOf(m, "webhook_replay_in_process", "answers")["value"].([]any)[1].(jobj)["sent_at"] = jt(4 * time.Second)
			}},
			{"a log line that a pass must not have", "drives.registration", "holds a line it must not: a pass of a chunked store failed", func(m jobj) {
				lines := driveReadOf(m, "interest_registration", "log")["value"].(jobj)["lines"].(jobj)
				lines["other"] = []any{jobj{"line": 1 << 20, "level": "ERROR", "msg": "a pass", "attrs": jobj{reaperChunksAttr: "0", "error": "no bucket"}}}
			}},
			{"a mention that another Dispatch than the drive's build held", "drives.first-delivery", "names build 7777777777777777777777777777777777777777, and the Dispatch it acted on ran at", func(m jobj) {
				driveRecord(m, mentionDrive)["build"] = jsha('7')[:40]
			}},
			{"two copies of the frame on the kept lane", "drives.bad-envelope", "its kept-lane copies at [6 8], not one copy", func(m jobj) {
				driveReadOf(m, "undecodable_role_envelope", "stored_frames")["value"].(jobj)["kept"] = []any{6, 8}
			}},
			{"session_copies null", "drives.bad-envelope", "holds no read session_copies", func(m jobj) { driveReadOf(m, "undecodable_role_envelope", "session_copies")["value"] = nil }},
			{"kept_lane_copy the text x", "drives.bad-envelope", "a read of another form: read kept_lane_copy", func(m jobj) { driveReadOf(m, "undecodable_role_envelope", "kept_lane_copy")["value"] = "x" }},
			{"no key list after the deregistration", "drives.registration", "holds no read interest_keys_after_deregister", func(m jobj) {
				driveReadOf(m, "interest_registration", "interest_keys_after_deregister")["value"] = nil
			}},
			{"rebind of invented text", "drives.revoked-role", "a read of another form: read rebind", func(m jobj) { driveReadOf(m, "role_lane_refused_revoked", "rebind")["value"] = jlist("r1", "r2") }},
			{"self_health_probe of invented text", "drives.refused-role", "a read of another form: read self_health_probe", func(m jobj) {
				driveReadOf(m, "role_lane_refused_revoked", "self_health_probe")["value"] = jlist("p1", "p2", "p3")
			}},
			{"an empty held delivery", "drives.first-delivery", "received 0 copies of the held event, not one", func(m jobj) { driveReadOf(m, "held_first_delivery_mention", "held_delivery")["value"] = []any{} }},
			{"an answer whose subject is a list", "record", "/subject is of type array, not string", func(m jobj) {
				first(driveReadOf(m, "resend_in_process", "answers")["value"])["subject"] = jlist("a")
			}},
			{"an interest record of -1 chunks", "record", "/chunks: minimum: got -1", func(m jobj) {
				driveReadOf(m, "interest_registration", "interest_record")["value"].(jobj)["chunks"] = -1
			}},
			{"an interest record of very many chunks", "record", "/chunks: maximum: got 1.099", func(m jobj) {
				driveReadOf(m, "interest_registration", "interest_record")["value"].(jobj)["chunks"] = 1 << 40
			}},
		}...)},
		{"h-v-event-faults", madeEvents, JudgeOptions{}, []evidenceRow{
			{"one consumer read", "events.consumer-reads", "counts 1 consumer reads, too few", func(m jobj) { m["consumer_reads"].(jobj)["reads"] = 1 }},
			{"one bucket", "events.kv-rate", "no key-value write rate of bucket envoy_interests", func(m jobj) {
				phaseOf(m, 0)["kv_writes_per_s"] = jobj{"envoy_sessions": 1}
			}},
			{"three processes", "events.resources", "nats_server process nats-2 is measured 0 times", func(m jobj) { m["processes"] = m["processes"].([]any)[:3] }},
			{"slow_recipients removed", "events.timings", "schedules slow_recipients 1 time(s) in phase one-times: the phase's list names it 0 time(s)", func(m jobj) { withoutEvidenceOf(m, "slow_recipients") }},
			{"absent_recipients removed", "events.timings", "schedules absent_recipients 1 time(s) in phase one-times: the phase's list names it 0 time(s)", func(m jobj) { withoutEvidenceOf(m, "absent_recipients") }},
			{"rolling_restart removed", "events.timings", "schedules rolling_restart 1 time(s) in phase one-times: the phase's list names it 0 time(s)", func(m jobj) { withoutEvidenceOf(m, "rolling_restart") }},
			{"slow recipients whose frames show no wait", "events.timings", "slowed 1 of its sessions by less than 10s for each receipt", func(m jobj) {
				for _, frame := range phaseOf(m, 0)["recipient_transcripts"].([]any) {
					frame.(jobj)["ReceiptAt"] = frame.(jobj)["ReceivedAt"]
				}
			}},
			{"slow recipients with other waits than their frames show", "events.timings", "records other receipt waits than its sessions' frames show", func(m jobj) {
				first(m["events"].(jobj)["slow_recipients"])["receipt_waits"] = latencySummary([]float64{10_000, 10_000})
			}},
			{"slow recipients with no message stored for them", "events.timings", "no messages_stored evidence", func(m jobj) {
				first(m["events"].(jobj)["slow_recipients"])["evidence"] = []any{}
			}},
			{"an absent recipient that received its message", "events.timings", "stored a message for each absent session, and 1 received it", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["absent_recipients"]), "messages_stored", func(stored *[]MovedMessage) { (*stored)[0].Stored.StreamSeq = 2 })
			}},
			{"absent recipients that no step of their phase made", "events.timings", "in no step of the phase that it names", func(m jobj) {
				first(m["events"].(jobj)["absent_recipients"])["started_at"] = phaseOf(m, 0)["ended_at"]
			}},
			{"an absent recipient that was slow already", "events.timings", "chose session load-session-00000000, which slow_recipients had chosen", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["absent_recipients"]), "messages_stored", func(stored *[]MovedMessage) { (*stored)[0].SessionID = madeSession(0) })
			}},
			{"a new process that delivers nothing once the old one has ended", "events.timings", "no receipt of the message stored once its old process had ended", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["rolling_restart"]), "stored_after_old_process_ended", func(stored *[]MovedMessage) { (*stored)[0].Stored.StreamSeq = 6000 })
			}},
			{"a reconnect whose sessions registered two at a time", "events.timings", "current_again had at most 2 of its 8 sessions registering at once, fewer than half", func(m jobj) {
				registerTogether(m, "reconnect_all", 2)
			}},
			{"a killed replica whose sessions moved one at a time", "events.timings", "next_delivery had at most 1 of its 4 sessions registering at once, fewer than half", func(m jobj) {
				registerTogether(m, "kill_delivering_replica", 1)
			}},
			{"a restarted replica whose sessions moved one at a time", "events.timings", "rolling_restart had at most 1 of its 4 sessions registering at once, fewer than half", func(m jobj) {
				registerTogether(m, "rolling_restart", 1)
			}},
			{"a reconnect that records fewer registrations at once than its sessions show", "events.timings", "current_again records 7 registrations in flight at once, and its sessions' registrations show 8", func(m jobj) {
				first(m["events"].(jobj)["reconnect_all"])["most_registrations_in_flight"] = 7
			}},
			{"a killed replica that records fewer registrations at once than its sessions show", "events.timings", "next_delivery records 3 registrations in flight at once, and its sessions' registrations show 4", func(m jobj) {
				first(m["events"].(jobj)["kill_delivering_replica"])["most_registrations_in_flight"] = 3
			}},
			{"a restarted replica that records fewer registrations at once than its sessions show", "events.timings", "rolling_restart records 3 registrations in flight at once, and its sessions' registrations show 4", func(m jobj) {
				first(m["events"].(jobj)["rolling_restart"])["most_registrations_in_flight"] = 3
			}},
			{"a killed server that is the same process afterwards", "events.timings", "server \"NFIRST\" after its start and \"NFIRST\" before its kill", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["kill_nats_server"]), "nats_back", func(back *jobj) { (*back)["server_id"] = "NFIRST" })
			}},
			{"a revoked credential that a server still admits", "events.timings", "and servers [nats-1] after it", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["revoke_credential"]), "admitted_after", func(answer *jobj) { (*answer)["servers"] = jlist("nats-1") })
			}},
			{"a revoked credential that no server admitted before", "events.timings", "show that servers [] admitted the credential of session", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["revoke_credential"]), "admitted_before", func(answer *jobj) { (*answer)["servers"] = []any{} })
			}},
			{"every count but stored removed", "record", "/phases/*/counts lacks absent, delivered, delivered_twice, eligible, gaps, lost, storage_to_receipt, undecided", func(m jobj) { setTo(phaseOf(m, 0)["counts"].(jobj), "stored") }},
			{"a gap that no transcript shows", "events.counts", "0 undecided and 1 gaps, and its messages, follows, claims and transcripts show", func(m jobj) { phaseOf(m, 0)["counts"].(jobj)["gaps"] = 1 }},
			{"a second delivery that no transcript shows", "events.counts", "42 delivered (1 twice)", func(m jobj) {
				phaseOf(m, 0)["counts"].(jobj)["delivered_twice"] = 1
			}},
			{"a lost delivery whose receipt the transcripts show", "events.counts", "lost_deliveries of phase one-times is not the list that its messages", func(m jobj) {
				frame, counts := first(phaseOf(m, 0)["recipient_transcripts"]), phaseOf(m, 0)["counts"].(jobj)
				phaseOf(m, 0)["lost_deliveries"] = []any{jobj{"session_id": frame["SessionID"], "stream_seq": frame["StreamSeq"], "subject": frame["Subject"], "stored_at": frame["StoredAt"]}}
				counts["lost"], counts["eligible"] = 1, counts["eligible"].(float64)+1
			}},
			{"a received message that nobody was owed", "events.no-loss", "received 1 messages that nobody was owed", func(m jobj) {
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
			missing := evidenceRow{"a series that the listener at the head does not serve", manifest.Clauses[served].ID, "is reported \"not_served\" with the missing series [", func(m jobj) {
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
			{"its dropped rule read as not run", "job.not-served", "envoy_session_without_consumer is reported not_run, and the run file starts a program of listener", func(m jobj) {
				for _, rule := range m["evaluator"].(jobj)["rules"].([]any) {
					if rule := rule.(jobj); rule["status"] == ruleNotServed {
						rule["status"], rule["program"], rule["missing_series"] = ruleNotRun, programListener, []any{}
					}
				}
			}},
		}},
		{"the drive of an old build", "h-v-drive-events", func() *madeCase { return madeDrives("runs/h-v-drive-5f3d552e.yaml") }, []evidenceRow{
			{"the inbox of the drive's own old listener, which names no session", "", "", func(m jobj) {
				ownDriveListener(m, mentionDrive, time.Hour)
				answerThrough(m, "_INBOX.made")
			}},
			{"an inbox that names no session, once the drive's own listener ended", "whole", "receipts that another session's inbox answers", func(m jobj) {
				ownDriveListener(m, mentionDrive, 0)
				answerThrough(m, "_INBOX.made")
			}},
			{"a lost delivery, which the run of an old build records", "", "", func(m jobj) { unreceived(m, "lost_deliveries", "lost") }},
			{"another session's inbox, while the drive's own old listener runs", "whole", "receipts that another session's inbox answers", func(m jobj) {
				ownDriveListener(m, mentionDrive, time.Hour)
				answerThrough(m, "_INBOX.made.another-session")
			}},
		}},
		{"the drives at the head", "h-v-drive-events", func() *madeCase { return madeDrives("runs/h-v-drive-events.yaml") }, []evidenceRow{
			{"an inbox that names no session, while a drive's own listener of the head runs", "whole", "receipts that another session's inbox answers", func(m jobj) {
				ownDriveListener(m, mentionDrive, time.Hour)
				answerThrough(m, "_INBOX.made")
			}},
			{"a lost delivery", "drives.no-loss", "lost 1 deliveries with no planted fault", func(m jobj) { unreceived(m, "lost_deliveries", "lost") }},
			{"a message called unreadable that no listener refused", "whole", "unreadable, and no listener's line refuses it", func(m jobj) {
				first(phaseOf(m, 0)["stored_messages"])["Unreadable"] = true
			}},
		}},
		{"the missing-digest control", "h-v-job", madeMissingDigest, []evidenceRow{
			{"a build that failed because it has no crane", "job.invalid-build", "of them [] for an unknown digest", func(m jobj) {
				for _, build := range m["builds"].([]any) {
					build.(jobj)["error"] = `exec: "crane": executable file not found in $PATH`
				}
			}},
		}},
		{"events.drop", "h-v-event-faults", func() *madeCase { return madeDrop(1545, 16) }, []evidenceRow{
			{"ten of 1,545 deliveries lost", "events.drop", "loss of 10 of 1545 deliveries is not each 100th", func(m jobj) {
				maps.Copy(m, madeDrop(1545, 10).jobj())
			}},
			{"three of 150 deliveries lost, within one for each process", "events.drop", "3 of 150 deliveries, 2.000%, is not within 50% of 1/100", func(m jobj) {
				maps.Copy(m, madeDrop(150, 3).jobj())
			}},
			{"the fault's record removed", "events.drop", "plant drop_after_storage, the record holds 0 fault record(s)", func(m jobj) { delete(m["faults"].(jobj), "drop_after_storage") }},
		}},
		{"events.count-at-send", "h-v-event-faults", func() *madeCase { return madeCountAtSend(2) }, []evidenceRow{
			{"a counter that stays at 0, with no receipt, one snapshot and no absent share", "events.count-at-send", "holds no /metrics reads of its measured window: no metrics_start evidence", func(m jobj) {
				record := first(m["faults"].(jobj)["count_at_send"])
				record["delivered_counter"], record["distinct_receipts"], record["excess"], record["absent_share"] = jobj{"before": 0, "after": 0, "delta": 1}, 0, 1, 0
				record["snapshots"], record["evidence"] = record["snapshots"].([]any)[:1], []any{}
			}},
			{"the fault's record removed", "events.count-at-send", "plant count_at_send, the record holds 0 fault record(s)", func(m jobj) { delete(m["faults"].(jobj), "count_at_send") }},
			{"a counter that counts the receipts alone, recorded as an excess", "events.count-at-send", "counts 12 delivered against 12 distinct receipts in its measured window: no excess", func(m jobj) {
				maps.Copy(m, madeCountAtSend(0).jobj())
				first(m["faults"].(jobj)["count_at_send"])["excess"] = 2
			}},
			{"no read of one listener at its window's start", "events.count-at-send", "holds no /metrics read of listener machine-1-a", func(m jobj) {
				editEvidence(first(m["faults"].(jobj)["count_at_send"]), "metrics_"+metricsStart, func(reads *[]ListenerMetricsRead) { *reads = (*reads)[:1] })
			}},
			{"no read of one listener at all", "events.count-at-send", "holds no /metrics read of listener machine-1-a", func(m jobj) {
				for _, when := range []string{metricsStart, metricsAfter} {
					editEvidence(first(m["faults"].(jobj)["count_at_send"]), "metrics_"+when, func(reads *[]ListenerMetricsRead) { *reads = (*reads)[:1] })
				}
			}},
			{"a first read before its window", "events.count-at-send", "/metrics at 2026-12-10T00:03:59Z, before its measured window begins", func(m jobj) {
				editEvidence(first(m["faults"].(jobj)["count_at_send"]), "metrics_"+metricsStart, func(reads *[]ListenerMetricsRead) { (*reads)[0].AskedAt = (*reads)[0].AskedAt.Add(-time.Second) })
			}},
			{"no delivery owed to an absent recipient", "events.count-at-send", "owes no delivery to an absent recipient in its phase", func(m jobj) {
				counts := phaseOf(m, 0)["counts"].(jobj)
				counts["absent"], counts["eligible"] = 0, counts["delivered"]
			}},
		}},
		{"events.drive-faults", "h-v-event-faults", madeStoreFaults, []evidenceRow{
			{"an accepted send with no receipt and no committed effect, recorded as detected", "events.drive-faults", "role_transfer_unread_mail[0] does not show its fault: the stream holds none of its messages", func(m jobj) {
				record := first(m["faults"].(jobj)["role_transfer_unread_mail"])
				editEvidence(record, "committed_read", func(read *StoreFaultCommitted) { read.Messages, read.Copies = nil, nil })
			}},
			{"a lost publish answer that the hop never had, recorded as detected", "events.drive-faults", "lost_publish_answer[0] does not show its fault: the hop had no whole answer", func(m jobj) {
				editEvidence(first(m["faults"].(jobj)["lost_publish_answer"]), "fault_act", func(act *StoreFaultAct) { act.ListenerStatus.AnsweredAt = nil })
			}},
			{"a store fault with no sender's call", "events.drive-faults", "lost_publish_answer[0] does not hold the sender's calls", func(m jobj) {
				editEvidence(first(m["faults"].(jobj)["lost_publish_answer"]), "fault_act", func(act *StoreFaultAct) { act.Sends = nil })
			}},
			{"a former holder that kept its role", "events.drive-faults", "by \"load-session-00000000\" after it", func(m jobj) {
				editEvidence(first(m["faults"].(jobj)["paused_former_holder"]), "fault_act", func(act *StoreFaultAct) { act.HoldersAfter = act.HoldersBefore })
			}},
			{"a removed stream whose target was told no gap", "events.drive-faults", "expired_or_restored_stream[0] does not show its fault: the target was told no gap", func(m jobj) {
				for _, answer := range phaseOf(m, 3)["registration_transcripts"].([]any) {
					answer.(jobj)["GapAnswer"] = false
				}
			}},
			{"one fault's record removed", "events.drive-faults", "plant expired_or_restored_stream, the record holds 0 fault record(s)", func(m jobj) { delete(m["faults"].(jobj), "expired_or_restored_stream") }},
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
		{"no readiness read of one account", "audit.readiness", "no /subsz readiness read of server nats-0 in account AUDIT", func(m jobj) {
			m["audit"].(jobj)["readiness"] = m["audit"].(jobj)["readiness"].([]any)[1:]
		}},
		{"a readiness read that did not complete", "audit.readiness", "/subsz of account AUDIT did not complete", func(m jobj) {
			read := audit(m, "readiness")["read"].(jobj)
			read["completed_at"], read["object"], read["error"] = nil, nil, "timed out"
		}},
		{"a readiness read that ended after the first /varz read", "audit.readiness", "/subsz of account AUDIT completed after its first /varz read", func(m jobj) {
			audit(m, "readiness")["read"].(jobj)["completed_at"] = madeAt(20 * time.Second)
		}},
		{"no quiet-point read of one server", "audit.quiet", "server nats-0 has no quiet-point read", func(m jobj) {
			m["audit"].(jobj)["quiet_point"] = m["audit"].(jobj)["quiet_point"].([]any)[1:]
		}},
		{"a quiet-point read after the first program's start", "audit.quiet", "quiet-point read follows the first program's start", func(m jobj) {
			read := audit(m, "quiet_point")["read"].(jobj)
			read["started_at"], read["completed_at"] = madeAt(madeFirstPhase+time.Second), madeAt(madeFirstPhase+time.Second)
			m["audit"].(jobj)["stream_consumer_started_at"] = madeAt(madeFirstPhase + time.Minute)
		}},
		{"no drain of one server", "audit.drain", "server nats-0 has no drain", func(m jobj) { m["audit"].(jobj)["drain"] = m["audit"].(jobj)["drain"].([]any)[1:] }},
		{"a drain that timed out", "audit.drain", "server nats-0's drain timed out", func(m jobj) { audit(m, "drain")["timed_out"] = true }},
		{"one drain read", "audit.drain", "drain has 1 reads, not two", func(m jobj) { audit(m, "drain")["equal_reads"] = audit(m, "drain")["equal_reads"].([]any)[1:] }},
		{"drain reads that are not equal", "audit.drain", "api.total moved from 5999 to 6000 across its drain", func(m jobj) { less(first(audit(m, "drain")["equal_reads"]), "api_total", 1) }},
		{"a drain read with calls in flight", "audit.drain", "drain read shows api.inflight 3", func(m jobj) { first(audit(m, "drain")["equal_reads"])["api_inflight"] = 3 }},
		{"no system-account answer", "audit.drain", "server nats-0 has no system-account /varz answer", func(m jobj) {
			varz := audit(m, "drain")["system_varz"].(jobj)
			varz["answered_at"], varz["now"], varz["api_total"] = nil, nil, nil
		}},
		{"a system-account answer below the drain's reads", "audit.drain", "system-account answer reads api.total 5999, below its drain's 6000", func(m jobj) { less(audit(m, "drain")["system_varz"].(jobj), "api_total", 1) }},
		{"a marker that arrived before it was published", "audit.marker", "marker arrived before it was published", func(m jobj) {
			audit(m, "drain")["marker"] = jobj{"published_at": drained(m).Add(2 * time.Second), "received_at": drained(m).Add(time.Second)}
		}},
		{"a marker published before the system-account answer", "audit.marker", "marker was published before its system-account answer", func(m jobj) {
			audit(m, "drain")["marker"].(jobj)["published_at"] = drained(m).Add(-time.Millisecond)
		}},
		{"a tally by API subject that lacks one advisory", "audit.dimensions", "tallies 2999 of its 3000 advisories by API subject", func(m jobj) { less(tally(m)["by_operation"].(jobj), "STREAM.INFO", 1) }},
		{"a tally that gives one server another's advisory", "audit.dimensions", "tallies 1001 advisories of server nats-1, whose reads bound 1000", func(m jobj) {
			less(tally(m)["by_server"].(jobj), jobServers[0], 1)
			less(tally(m)["by_server"].(jobj), jobServers[1], -1)
		}},
		{"calls of a connection with no name", "audit.programs", "tallies calls of connections with no name: map[Client:1]", func(m jobj) { tally(m)["unnamed_other_kinds"] = jobj{"Client": 1} }},
		{"a program's calls under another program's name", "audit.programs", "tallies calls of machine-0-a under \"dispatch\"", func(m jobj) {
			by := tally(m)["by_program"].(jobj)
			by["machine-0-a"] = maps.Clone(by["dispatch-a"].(jobj))
		}},
	}
}

func driveLogRows() []evidenceRow {
	var rows []evidenceRow
	for _, c := range driveClauses {
		if slices.Contains(c.reads, "log") {
			rows = append(rows, evidenceRow{"every log line of " + c.drive + " removed, with shown left true", c.id, c.drive + "[0]'s log does not show the pass read", func(m jobj) {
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
	says := func(detail string) {
		t.Helper()
		if row.says == "" || !strings.Contains(detail, row.says) {
			t.Errorf("%s does not say %q: %s", row.clause, row.says, detail)
		}
	}
	record, opts, err := judgeInputs(m, opts)
	if row.clause == "record" {
		if err == nil {
			t.Fatal("the record reads")
		}
		says(err.Error())
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	report, err := sideAJudges().judge(context.Background(), check, record, opts)
	if err != nil {
		t.Fatal(err)
	}
	if report.Passed != (row.clause == "") {
		t.Fatalf("the record reads %s (%s)\n%s", report.Status, report.Error, verdictText(report))
	}
	switch row.clause {
	case "":
	case "run", "whole":
		says(report.Error)
	default:
		i := slices.IndexFunc(report.Clauses, func(v ClauseVerdict) bool { return v.ID == row.clause })
		if i < 0 {
			t.Fatalf("the report has no clause %s\n%s", row.clause, verdictText(report))
		}
		v, asDeclared := report.Clauses[i], ClausePass
		if slices.Contains(report.ExpectFail, row.clause) {
			asDeclared = ClauseFail
		}
		if v.Status == asDeclared {
			t.Fatalf("%s reads %s, as its run file declares\n%s", row.clause, v.Status, verdictText(report))
		}
		says(v.Detail)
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

func judgeTestJob(record jobj, failed, succeeded int, condition string) jobj {
	of := madeJSON[EndRecord](record)
	env := []any{
		jobj{"name": "RUN_ID", "value": of.RunID}, jobj{"name": "RESULTS_FOLDER", "value": of.Run.Effective["results_folder"]},
		jobj{"name": "RUN_FILE_SHA256", "value": of.Run.FileSHA256}, jobj{"name": "HARNESS_COMMIT", "value": of.Harness.Commit}, jobj{"name": "NATS_STORE_CLASS", "value": madeStoreClass},
		jobj{"name": "POD_DEADLINE_SECONDS", "value": strconv.Itoa(int(of.Attempt.DeadlineAt.Sub(of.Attempt.StartedAt).Seconds()) + 240)},
	}
	status := jobj{"conditions": []any{jobj{"type": condition, "status": "True"}}}
	if failed > 0 {
		status["failed"] = failed
	}
	if succeeded > 0 {
		status["succeeded"] = succeeded
	}
	return jobj{"apiVersion": "batch/v1", "kind": "Job", "metadata": jobj{"name": of.Job.Name, "namespace": of.Job.Namespace, "uid": "manager-uid"},
		"spec": jobj{"template": jobj{"spec": jobj{"containers": []any{jobj{"name": "driver", "env": env}}}}}, "status": status}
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
		if store, stored := value[judgeTestStoreKey].(judgeTestStore); stored {
			if err := keptParts(store).write(strings.TrimSuffix(path, ".json") + keptArchive); err != nil {
				t.Fatal(err)
			}
		}
		return path
	}
	broken := judgeRunOf("h-v-job")
	broken["builds"] = broken["builds"].([]any)[:1]
	whole := write("whole.json", judgeRunOf("h-v-job"))
	complete := write("complete.json", judgeTestJob(judgeRunOf("h-v-job"), 0, 1, "Complete"))
	for _, row := range []struct {
		name, record, job string
		exit              int
		says              string
	}{
		{"a pass", whole, complete, 0, "passed=true"},
		{"a fail", write("broken.json", broken), complete, 1, "job.target-identity"},
		{"a run that must pass whose Job did not complete", whole, write("failed.json", judgeTestJob(judgeRunOf("h-v-job"), 2, 0, "Failed")), 1, "did not complete"},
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
	for name, data := range record[judgeTestStoreKey].(judgeTestStore) {
		first["pod-1/"+name] = data
	}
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
		{"one attempt that ended", first, judgeTestJob(lacking, 0, 1, "Complete"), ""},
		{"an attempt with no end", unended, judgeTestJob(lacking, 1, 0, "Failed"), "attempt killed (A5)"},
		{"a second pod that failed before its driver", second, judgeTestJob(lacking, 2, 0, "Failed"), "attempt killed (A5)"},
		{"a second pod that stored nothing", first, judgeTestJob(lacking, 1, 1, "Complete"), "ran 2 pods, and storage holds the attempts of 1"},
		{"the record of an older harness", older, judgeTestJob(lacking, 0, 1, "Complete"), "/phases/* lacks role_forwards"},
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
			args := []string{"-check", "h-v-job", "-bucket", bucket, "-results-folder", folder, "-run", judgeTestRun, "-job-record", job}
			err := runJudgeCommand(t.Context(), storageTestClient(server), args, &out)
			if (err == nil) != (row.want == "") || err != nil && !strings.Contains(err.Error(), row.want) {
				t.Fatalf("the command ends with %v, want %q\n%s", err, row.want, out.String())
			}
			if err != nil {
				return
			}
			kept := filepath.Join(t.TempDir(), "kept"+keptArchive)
			if err := runJudgeCommand(t.Context(), storageTestClient(server), append(args, "-keep", kept, "-run-files", "."), &out); err != nil {
				t.Fatalf("with -keep the command ends with %v\n%s", err, out.String())
			}
			parts, err := readKept(kept)
			if err != nil {
				t.Fatal(err)
			}
			record, err := ReadEndRecord(parts.end())
			if err != nil {
				t.Fatal(err)
			}
			if report, err := JudgeRecord(t.Context(), "h-v-job", record, JudgeOptions{Attempt: parts}); err != nil || !report.Passed || !bytes.Equal(parts[keptJob], workloadRaw(row.job)) {
				t.Fatalf("what -keep wrote reads %s (%v)\n%s", report.Status, err, verdictText(report))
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

func TestASettleMayTakeItsWholeBoundAfterTheLoadStopped(t *testing.T) {
	t.Parallel()
	end := judgeT0.Add(10 * time.Minute)
	for _, row := range []struct {
		name    string
		settled time.Duration
		refused bool
	}{
		{"the bound after the longest stop of a real run's load", 2*time.Minute + 2930*time.Millisecond, false},
		{"longer than the bound and the stop together", 2*time.Minute + 11*time.Second, true},
		{"before the load ended", -time.Second, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			settled := end.Add(row.settled)
			var p jvPhase
			p.Name, p.PreparedAt, p.StartedAt, p.RampEndAt, p.EndedAt = "made", judgeT0, judgeT0, judgeT0.Add(time.Minute), end
			p.SettledAt, p.ComparisonCutAt = &settled, settled.Add(time.Second)
			v := &judgeView{rec: &EndRecord{}, run: &EffectiveRun{Settle: 2 * time.Minute}, phases: []jvPhase{p}}
			if issues := v.phaseTimeIssues(); (len(issues) > 0) != row.refused {
				t.Errorf("a settle that ended %s after the load reads %q, want refused %v", row.settled, issues, row.refused)
			}
		})
	}
}
