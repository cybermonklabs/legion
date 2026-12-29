package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleholder"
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
	lastSeq                uint64
	missed                 []StoredMessage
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
	c.lastSeq = max(c.lastSeq, frame.StreamSeq) + 1
	frame.SessionID, frame.ListenerInstance, frame.Subject, frame.StreamSeq, frame.EventID = madeSession(session), listener, subject, c.lastSeq, madeEventID(c.lastSeq)
	frame.StoredAt, frame.ReceivedAt, frame.AnsweredAt = stored, received, received
	frame.ReceiptAt = &frame.AnsweredAt
	frame.ReplyInbox = "_INBOX.made." + frame.SessionID
	frame.ReplySubject = frame.ReplyInbox + ".1"
	p.Frames = append(p.Frames, frame)
	p.StoredMessages = append(p.StoredMessages, StoredMessage{StreamSeq: frame.StreamSeq, Control: control})
	return frame
}

// unread stores a message for control that its session does not receive.
func (c *madeCase) unread(p *PhaseRecord, session int, subject string, stored time.Time) MovedMessage {
	c.lastSeq++
	message := MovedMessage{SessionID: madeSession(session), Stored: StoredMessage{StreamSeq: c.lastSeq, Subject: subject, StoredAt: stored, Control: true, Bytes: madeMessageBytes}}
	c.missed = append(c.missed, message.Stored)
	return message
}

// copies are the phase's registrations and receipts of the sessions so far, or of each session
// where none is named, as an event keeps them under the kinds.
func (c *madeCase) copies(p *PhaseRecord, at time.Time, kinds [2]string, sessions ...int) []EventEvidence {
	own := map[string]bool{}
	for _, session := range sessions {
		own[madeSession(session)] = true
	}
	registrations, frames := []RegistrationTranscript{}, []FrameTranscript{}
	for _, r := range p.Registrations {
		if len(own) == 0 || own[r.SessionID] {
			registrations = append(registrations, r)
		}
	}
	for _, f := range p.Frames {
		if len(own) == 0 || own[f.SessionID] {
			frames = append(frames, f)
		}
	}
	return []EventEvidence{madeShown(kinds[0], at, registrations), madeShown(kinds[1], at, frames)}
}

// ended ends a listener in the middle of the run, and shows it as the event that stopped it does.
func (c *madeCase) ended(listener string, at time.Time, signal string) EventEvidence {
	for _, p := range c.programs {
		if p["instance_id"] == listener {
			p["ended_at"] = at
		}
	}
	i := slices.IndexFunc(c.record.ProcessOutput, func(o ProcessOutput) bool { return o.InstanceID == listener })
	if c.record.ProcessOutput[i].WaitResult = (&WaitResult{At: at, ExitCode: new(0)}); signal != "" {
		c.record.ProcessOutput[i].WaitResult = &WaitResult{At: at, Signal: &signal, Error: new("signal: " + signal)}
	}
	stops, evidence := c.endStop["listeners"].([]map[string]any), c.endStop["evidence"].([]EventEvidence)
	i = slices.IndexFunc(stops, func(l map[string]any) bool { return l["instance_id"] == listener })
	c.endStop["listeners"], c.endStop["evidence"] = slices.Delete(slices.Clone(stops), i, i+1), slices.Delete(slices.Clone(evidence), i, i+1)
	return madeShown("process_wait", at, ReplicaWaitResult{InstanceID: listener, Signal: signal, StdoutEOF: true, StderrEOF: true})
}

var (
	lastCopies  = [2]string{"registration_transcripts", "recipient_transcripts"}
	movedCopies = [2]string{"moved_registration_transcripts", "post_move_recipient_transcripts"}
)

const (
	madeNoSession     = 1 << 20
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
		"evidence": append([]EventEvidence{madeShown("messages_waiting", again, waited)}, c.copies(p, again.Add(5*time.Second), lastCopies)...)})

	var slowed []MovedMessage
	for i := range slowMessages {
		slowed = append(slowed, send(slow, listeners[1], at(8), at(8).Add(time.Millisecond)))
		frame := &p.Frames[len(p.Frames)-1]
		frame.AnsweredAt = frame.ReceivedAt.Add(time.Duration(i) * SlowRecipientInterval)
		frame.ReceiptAt = new(frame.AnsweredAt)
	}
	receipts, _ := slowReceipts(slowed, p.Frames)
	c.events["slow_recipients"] = c.event(p, at(8), jobj{"share": 0.1, "sessions": 1, "sessions_left_out": 0, "receipt_interval_s": SlowRecipientInterval.Seconds(), "not_slowed": 0, "receipt_waits": latencySummary([]float64{10_000, 20_000}), "ended_at": at(8).Add(30 * time.Second),
		"evidence": append([]EventEvidence{madeShown("messages_stored", at(8), slowed), madeShown("slow_receipts", at(8).Add(25*time.Second), receipts)}, c.copies(p, at(8).Add(25*time.Second), lastCopies, slow)...)})
	c.away = append(c.away, SessionAbsence{SessionID: madeSession(absent), From: at(11)})
	c.events["absent_recipients"] = c.event(p, at(11), jobj{"share": 0.05, "sessions": 1, "sessions_left_out": 0, "received_anyway": 0, "evidence": append([]EventEvidence{madeShown("messages_stored", at(11),
		[]MovedMessage{c.unread(p, absent, topic(absent), at(11))})}, c.copies(p, at(11).Add(absentWatch), lastCopies, absent)...)})

	down := at(14).Add(15 * time.Second)
	up := down.Add(time.Minute)
	c.events["kill_nats_server"] = c.event(p, at(14), jobj{"server": "nats-2", "stream_leader_before": "nats-1", "stream_leader_at_kill": "nats-2", "stream_leader_after": "nats-0", "led_meta_group": false,
		"killed_at": down, "restarted_at": up, "stream_accepts_again_ms": 850.0, "server_serves_again_ms": 61500.0, "ended_at": up.Add(2 * time.Second),
		"evidence": append([]EventEvidence{madeShown("nats_kill", down, "nats-2"), madeShown("nats_down", down, jobj{"server": "nats-2", "server_id": madeServerID("nats-2"), "error": "connection refused"}),
			madeShown("nats_start", up, "nats-2"), madeShown("nats_back", down.Add(61500*time.Millisecond), jobj{"server": "nats-2", "server_id": "NSECOND", "served_at": down.Add(61500 * time.Millisecond)}),
			madeShown("stream_publish_accepted", down.Add(61500*time.Millisecond), StreamAcceptance{SentAt: down.Add(800 * time.Millisecond), AcceptedAt: down.Add(850 * time.Millisecond)})},
			c.copies(p, up.Add(1900*time.Millisecond), lastCopies, madeNoSession)...)})

	var sessions []R3RevokedSession
	var sent []PathMessage
	var calls []workloadEventLine
	var shown []EventEvidence
	var reloads []HarnessReload
	pathOf := map[uint64]string{}
	for i := range madeEventRevoked {
		id, cut := revoked+i, at(17).Add(time.Duration(1+7*i)*time.Second)
		sessions, reloads = append(sessions, R3RevokedSession{SessionID: madeSession(id), RevokedAt: cut}), append(reloads, HarnessReload{StartedAt: cut.Add(-100 * time.Millisecond), EndedAt: cut})
		shown = append(shown, madeShown("admitted_before", cut.Add(-revokeLead), jobj{"session_id": madeSession(id), "servers": jobServers}),
			EventEvidence{Kind: "credential_revoked", At: cut, Detail: madeSession(id)}, madeShown("admitted_after", cut, jobj{"session_id": madeSession(id), "servers": []string{}}))
		c.away = append(c.away, SessionAbsence{SessionID: madeSession(id), From: reloads[i].StartedAt})
		c.claims = append(c.claims, RoleClaim{Role: "load-paths-" + madeSession(id), Change: ChangeClaim, SessionID: madeSession(id), AskedAt: cut.Add(-revokeLead), AnsweredAt: new(cut.Add(-revokeLead))})
		for offset := -revokeLead; offset <= revokedWatch; offset += 500 * time.Millisecond {
			for _, path := range sessionPathNames {
				subject, stored := contracts.LegacyAgentSubject(madeSession(id)), cut.Add(offset+map[string]time.Duration{pathRole: 10 * time.Millisecond, pathTopic: 20 * time.Millisecond}[path])
				if path == pathTopic {
					subject = topic(id)
				}
				message := PathMessage{SessionID: madeSession(id), Path: path}
				if offset < 0 {
					message.Stored = madeStored(c.deliver(p, id, listeners[(id+1)%2], subject, stored, stored.Add(time.Millisecond), true)).Stored
					p.Frames[len(p.Frames)-1].EventID = fmt.Sprintf("path-%d", message.Stored.StreamSeq)
				} else {
					message.Stored = c.unread(p, id, subject, stored).Stored
				}
				sent, pathOf[message.Stored.StreamSeq] = append(sent, message), path
				call := c.answer(p, "send_direct", uint64(1000+len(sent)), stored.Add(-500*time.Microsecond))
				switch call.Control = true; path {
				case pathDirect:
					call.SessionID = new(madeSession(id))
				case pathRole:
					call.Kind, call.Topic = "send_role", new(contracts.RoleTopicPrefix+"load-paths-"+madeSession(id))
				default:
					continue
				}
				calls = append(calls, workloadEventLine{call.At, "request_answer", call})
			}
		}
	}
	p.RequestAnswers.Parts, p.RequestAnswers.Count = append(p.RequestAnswers.Parts, c.part(calls...)), p.RequestAnswers.Count+len(calls)
	cutOff := EventRecord{Name: "revoke_credential", Fields: map[string]any{"sessions": sessions}, Evidence: append(shown, madeShown("sent_on_paths", at(17).Add(13900*time.Millisecond), sent),
		madeShown("refused_on_paths", at(17).Add(13900*time.Millisecond), map[string]int{madeSession(revoked): 0, madeSession(revoked + 1): 0}))}
	cutOff.Evidence = append(cutOff.Evidence, c.copies(p, at(17).Add(13900*time.Millisecond), lastCopies, revoked, revoked+1)...)
	completeRevocations(&cutOff, p.Frames, func(seq uint64) string { return pathOf[seq] })
	c.events["revoke_credential"] = c.event(p, at(17), jobj{"step": *p.Step, "sessions_left_out": 0, "harness_reloads": reloads, "sessions": cutOff.Fields["sessions"], "evidence": cutOff.Evidence, "ended_at": at(17).Add(14 * time.Second)})

	stop := at(20)
	for _, session := range []int{1, 3, 5, 7} {
		c.register(p, session, "machine-0-b", stop.Add(time.Second))
	}
	moved := c.copies(p, stop.Add(time.Second), movedCopies, 1, 3, 5, 7)
	var after []MovedMessage
	for _, session := range []int{3, 5} {
		after = append(after, send(session, "machine-0-b", stop.Add(1500*time.Millisecond), stop.Add(1600*time.Millisecond)))
	}
	moved = append(moved, madeShown("post_move_stored", stop.Add(1600*time.Millisecond), after), c.copies(p, stop.Add(1700*time.Millisecond), movedCopies, 1, 3, 5, 7)[1], c.ended("machine-0-a", stop.Add(2*time.Second), ""))
	successor := []MovedMessage{send(3, "machine-0-b", stop.Add(3*time.Second), stop.Add(3100*time.Millisecond))}
	replaced, generation := c.run.generation(programListener, "machine-0-b")
	replacement := ReplicaProcess{MachineID: replaced.MachineID, InstanceID: generation.InstanceID, Address: generation.Address, InboxPrefix: generation.InboxPrefix}
	c.events["rolling_restart"] = c.event(p, stop, jobj{"machine_id": "machine-0", "old_instance_id": "machine-0-a", "new_instance_id": "machine-0-b", "new_ready_at": stop, "sigterm_at": stop,
		"moved_sessions": 4, "most_registrations_in_flight": 4, "messages_after_move": madeEventMessages, "unanswered_within_bound": 0, "next_delivery": latencySummary([]float64{100, 100}), "no_delivery": 0,
		"evidence": slices.Concat([]EventEvidence{madeShown("replacement_start", stop, replacement), madeShown("v1_ready", stop, replacement)}, moved[:1], moved[2:],
			[]EventEvidence{madeShown("stored_after_old_process_ended", stop.Add(3*time.Second), successor)}, c.copies(p, stop.Add(3200*time.Millisecond), lastCopies, 1, 3, 5, 7))})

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
	moved = c.copies(p, killed.Add(4*time.Second), movedCopies, 0, 2, 4, 6)[:1]
	for _, session := range []int{2, 4} {
		after = append(after, send(session, "machine-0-b", killed.Add(5*time.Second), killed.Add(5100*time.Millisecond)))
	}
	c.events["kill_delivering_replica"] = c.event(p, kill, jobj{"step": *p.Step, "machine_id": "machine-1", "instance_id": "machine-1-a", "killed_at": killed, "moved_sessions": 4, "most_registrations_in_flight": 4,
		"messages_after_move": madeEventMessages, "messages_waiting": len(waited), "stored_after_kill": latencySummary([]float64{200, 200}), "next_delivery": latencySummary([]float64{2000, 4000}), "no_delivery": 0,
		"timing_observed_through_at": p.EndedAt, "timing_observations": ObservationParts{Count: len(lines), Parts: []string{c.part(lines...)}},
		"evidence": slices.Concat([]EventEvidence{madeShown("messages_waiting", killed.Add(300*time.Millisecond), waited)}, moved, []EventEvidence{madeShown("post_move_stored", killed.Add(5100*time.Millisecond), after)},
			c.copies(p, killed.Add(5200*time.Millisecond), movedCopies, 0, 2, 4, 6)[1:], []EventEvidence{c.ended("machine-1-a", killed.Add(5300*time.Millisecond), "killed")}, c.copies(p, killed.Add(5400*time.Millisecond), lastCopies, 0, 2, 4, 6))})

	p.count(len(p.Frames))
	p.StoredMessages = slices.SortedFunc(slices.Values(append(p.StoredMessages, c.missed...)), func(a, b StoredMessage) int { return cmp.Compare(a.StreamSeq, b.StreamSeq) })
	held := map[uint64]StoredMessage{}
	for i := range p.StoredMessages {
		m := &p.StoredMessages[i]
		if pathOf[m.StreamSeq] == pathRole {
			m.RecipientKind, m.Role, m.KeepUntil = RecipientRole, "load-paths-"+strings.TrimPrefix(m.Subject, contracts.LegacyAgentSubject("")), m.StoredAt.Add(roleholder.KeptRoleWindow)
		}
		held[m.StreamSeq] = *m
	}
	c.recountAs(p)
	for _, planned := range c.run.Phases[0].Events {
		if records := c.events[planned.Name]; records != nil {
			first(records)["params"], first(records)["load_errors"] = nonNilMap(planned.Params), jobj{}
		}
	}
	for name := range c.events {
		event := first(c.events[name])
		if evidence, shown := event["evidence"].([]EventEvidence); shown {
			for i, e := range evidence {
				var rows []PathMessage
				if !slices.Contains(ownMessageKinds, e.Kind) || json.Unmarshal([]byte(e.Detail), &rows) != nil {
					continue
				}
				kept := make([]MovedMessage, len(rows))
				for j := range rows {
					rows[j].Stored = held[rows[j].Stored.StreamSeq]
					kept[j] = MovedMessage{SessionID: rows[j].SessionID, Stored: rows[j].Stored}
				}
				if evidence[i].Detail = string(workloadRaw(kept)); e.Kind == "sent_on_paths" {
					evidence[i].Detail = string(workloadRaw(rows))
				}
			}
			if own := made(ownMessages(evidence, p.Frames)); own != nil {
				event["own_messages"] = own
			}
		}
	}
	return c
}

func answeredLate(m jobj, list string) {
	change := first(m["recipient_changes"].(jobj)[list])
	change["answered_at"] = made(time.Parse(time.RFC3339Nano, change["asked_at"].(string))).Add(changeWithin + time.Second)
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

func madeShown(kind string, at time.Time, value any) EventEvidence {
	return EventEvidence{Kind: kind, At: at, Detail: string(workloadRaw(value))}
}

func madeStored(frame FrameTranscript) MovedMessage {
	return MovedMessage{SessionID: frame.SessionID, Stored: StoredMessage{StreamSeq: frame.StreamSeq, Subject: frame.Subject, StoredAt: frame.StoredAt}}
}

func madeDrop(deliveries, dropped int) *madeCase { return madeDropBeside(deliveries, dropped, 0) }

// madeDropBeside is a drop beside which further deliveries, that no listener discarded, are lost.
func madeDropBeside(deliveries, dropped, beside int) *madeCase {
	c := madeFrom("runs/h-v-events-drop.yaml")
	p := &c.phases[0]
	template := p.Frames[0]
	p.Frames = nil
	cut := faultCut{StreamID: template.StreamID}
	discards := []StoredDiscard{}
	for i := range deliveries {
		frame := template
		session := i % 2
		frame.SessionID, frame.ListenerInstance, frame.Subject = madeSession(session), fmt.Sprintf("machine-%d-a", session), "notifications.team."+madeSession(session)
		frame.StreamSeq, frame.EventID, frame.StoredAt = uint64(i+1), madeEventID(uint64(i+1)), p.RampEndAt.Add(time.Duration(i)*time.Millisecond)
		frame.ReceivedAt, frame.AnsweredAt = frame.StoredAt.Add(time.Millisecond), frame.StoredAt.Add(time.Millisecond)
		frame.ReceiptAt = &frame.AnsweredAt
		frame.ReplyInbox = "_INBOX.made." + frame.SessionID
		frame.ReplySubject = frame.ReplyInbox + ".1"
		owed := LostDelivery{SessionID: frame.SessionID, StreamSeq: frame.StreamSeq, Subject: frame.Subject, StoredAt: frame.StoredAt}
		cut.Eligible = append(cut.Eligible, owed)
		if i >= dropped+beside {
			p.Frames = append(p.Frames, frame)
			continue
		}
		p.LostDeliveries = append(p.LostDeliveries, owed)
		if i >= dropped {
			continue
		}
		discards = append(discards, StoredDiscard{InstanceID: frame.ListenerInstance, At: frame.ReceivedAt, MachineID: fmt.Sprintf("machine-%d", session), ProcessID: fmt.Sprint(41 + session), SessionID: frame.SessionID,
			StreamID: frame.StreamID, StreamSeq: frame.StreamSeq, Subject: frame.Subject, StoredAt: frame.StoredAt, Delivered: 1, AckSent: true})
	}
	p.count(deliveries)
	cut.Stored = slices.Clone(p.StoredMessages)
	for _, subject := range slices.SortedFunc(maps.Keys(p.UnfollowedStored), func(a, b string) int {
		return cmp.Or(-cmp.Compare(btoi(a == madeUnfollowed), btoi(b == madeUnfollowed)), cmp.Compare(a, b))
	}) {
		for range p.UnfollowedStored[subject] {
			cut.Stored = append(cut.Stored, StoredMessage{StreamSeq: uint64(madeUnfollowedSeq + len(cut.Stored) - len(p.StoredMessages)), Subject: subject, Family: eventline.SubjectFamily(subject), StoredAt: p.EndedAt, Bytes: madeMessageBytes})
		}
	}
	clock := p.StartedAt
	c.plant(p, &clock, nil, nil, cut, &FaultContext{
		DropStreamID: func(context.Context) (string, error) { return cut.StreamID, nil },
		DropBuild: func(every int) (any, error) {
			var processes []dropProcess
			for _, listener := range c.listeners() {
				program, _ := c.run.generation(programListener, listener)
				process := c.programs[slices.IndexFunc(c.programs, func(p map[string]any) bool { return p["instance_id"] == listener })]
				processes = append(processes, dropProcess{InstanceID: listener, MachineID: program.MachineID, PID: process["pid"].(int), StartedAt: process["started_at"].(time.Time), Build: made(c.run.dropBuildOf(c.record.Builds, listener, every))})
			}
			return processes, nil
		},
		ReadListenerDiscards: func(context.Context) ([]StoredDiscard, error) {
			clock = p.ComparisonCutAt.Add(time.Second)
			return discards, nil
		},
	})
	return c
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// plant takes the fault of a phase through the driver's own steps, on the reads given.
func (c *madeCase) plant(p *PhaseRecord, clock *time.Time, specs []SessionSpec, sessions Sessions, cut faultCut, reads *FaultContext) {
	cut.Frames, cut.Registrations, cut.Lost, cut.Counts = p.Frames, p.Registrations, p.LostDeliveries, *p.Counts
	cut.MeasuredFrom, cut.WorkloadStoppedAt, cut.SettledAt, cut.ComparisonCutAt = p.RampEndAt, p.EndedAt, *p.SettledAt, p.ComparisonCutAt
	cut.Away = c.changes().asOf(p.ComparisonCutAt).absences()
	phase := c.run.Run.Phases[slices.IndexFunc(c.run.Run.Phases, func(phase RunPhase) bool { return phase.Name == p.Name })]
	e := &EventContext{Now: func() time.Time { return *clock }, Faults: reads, SessionSpecs: specs, Sessions: sessions}
	record, err := plantFault(context.Background(), e, ScheduledEvent{Name: *p.Fault, Phase: p.Name, Params: phase.Fault.Params}, cut)
	if err != nil && !strings.Contains(err.Error(), "was not observed in the measured window") {
		panic(err)
	}
	c.faults[*p.Fault] = []any{record}
}

// recountAs counts a phase's deliveries by the follows, claims and absences that the record holds.
func (c *madeCase) recountAs(p *PhaseRecord) {
	counted := p.recount(c.changes(), madeSettle)
	p.Counts, p.LostDeliveries, p.UndecidedDeliveries, p.UnowedReceipts, p.RoleForwards = &counted.summary, counted.lost, counted.undecided, counted.unowed, counted.forwarded
	p.ServiceConsumers.Stored = p.Counts.Stored
	p.StreamBytesPerDelivered = StreamBytesPerDeliveredMessage(*p.StreamBytesRead, p.Counts.Delivered)
}

func madeCountAtSend(excess int64) *madeCase {
	c := madeFrom("runs/h-v-events-count-at-send.yaml")
	p := &c.phases[0]
	specs := make([]SessionSpec, peakNear(c.run.Phases[0].Profiles[0].Axes.LiveSessions.Value))
	specs[0].ID = madeAbsent
	c.away = append(c.away, SessionAbsence{SessionID: madeAbsent, From: p.StartedAt})
	for n := 1; n < shareOf(len(specs), 0.1); n++ {
		specs[n].ID = madeSession(madeSessions + n)
		c.register(p, madeSessions+n, c.listeners()[n%2], p.StartedAt)
		c.away = append(c.away, SessionAbsence{SessionID: specs[n].ID, From: p.StartedAt})
	}
	p.count(madeMessages + 1)
	receipts := int64(len(p.Frames))
	clock := p.StartedAt
	read := func(_ context.Context, when string) ([]ListenerMetricsRead, error) {
		var reads []ListenerMetricsRead
		for i, listener := range c.listeners() {
			at, count := map[string]time.Time{metricsBefore: p.StartedAt, metricsStart: p.RampEndAt, metricsAfter: p.EndedAt}[when], int64(5)
			if when == metricsAfter {
				if count += receipts / 2; i == 0 {
					count += excess
				}
			}
			body := faultTestMetrics(count)
			ref := ObjectRef{Object: "metrics/" + listener + "-" + when + ".prom", Bytes: uint64(len(body)), SHA256: sha256Hex(body), ObjectGeneration: madeGeneration}
			c.store[ref.Object] = body
			reads = append(reads, ListenerMetricsRead{InstanceID: listener, AskedAt: at, At: at, Object: ref, Body: body})
		}
		if when == metricsStart {
			clock = p.ComparisonCutAt.Add(time.Second)
		}
		return reads, nil
	}
	after := made(read(context.Background(), metricsAfter))
	c.plant(p, &clock, specs, recordedSessions{}, faultCut{AfterMetrics: after}, &FaultContext{ReadListenerMetrics: read,
		CountAtSendBuild: func() (any, error) { return c.run.countAtSendBuilds(c.record.Builds, c.listeners()) }})
	return c
}

func madeStoreFaults() *madeCase {
	c := madeFrom("runs/h-v-events-faults.yaml")
	const role, sender, event = "load-role-0", 3, "event-0"
	follows := map[string][]string{}
	for i := range c.phases {
		p := &c.phases[i]
		for n := range p.Registrations {
			p.Registrations[n] = c.resumed(p.Registrations[n]) // the phases before it have their messages now
			if topics := follows[p.Registrations[n].SessionID]; topics != nil {
				p.Registrations[n].Topics = topics
			}
		}
		begun := p.RampEndAt.Add(5 * time.Minute)
		if *p.Fault == "expired_or_restored_stream" {
			begun = p.RampEndAt.Add((madeMessages + 1) * time.Second)
		}
		at := func(ms int) time.Time { return begun.Add(time.Duration(ms) * time.Millisecond) }
		register := func(session, sent int, topics ...string) *RegistrationTranscript {
			r := c.registration(madeSession(session), "machine-0-a", at(sent), at(sent+1))
			if r.Topics = append(r.Topics, topics...); follows[r.SessionID] != nil {
				r.Topics = follows[r.SessionID]
			}
			follows[r.SessionID] = r.Topics
			p.Registrations = append(p.Registrations, r)
			return &p.Registrations[len(p.Registrations)-1]
		}
		former, next := 0, 2
		if *p.Fault == "role_transfer_unread_mail" {
			former, next = 2, 1
		}
		act := StoreFaultAct{Marker: faultMarker(*p.Fault, c.run.Run.Seed, begun), ActedAt: begun, Target: madeSession(former),
			Fence: uint64(madeUnfollowedSeq + madeUnfollowedGap*i)}
		seq := act.Fence + 1
		committed := StoreFaultCommitted{At: p.ComparisonCutAt.Add(time.Second)}
		told := func(seq uint64, subject string, ms int) StoredMessage {
			return StoredMessage{StreamSeq: seq, Subject: subject, Family: eventline.SubjectFamily(subject), EventID: event, SenderSession: madeSession(sender), StoredAt: at(ms), Bytes: madeMessageBytes, Control: true}
		}
		ofRole := func(m StoredMessage, kept time.Time) StoredMessage {
			m.Role, m.RecipientKind, m.KeepUntil = role, RecipientRole, kept.Add(roleholder.KeptRoleWindow)
			return m
		}
		var stored, copies []StoredMessage
		call := c.answer(p, "send_direct", 1000, at(3))
		call.Control, call.SourceSession = true, madeSession(sender)
		send := FaultSend{Session: madeSession(sender), Outcome: "accepted", At: call.At}
		receiver, delivered := next, 7
		direct := contracts.LegacyAgentSubject(madeSession(former))
		switch *p.Fault {
		case "lost_publish_answer":
			receiver, delivered = former, 5
			send.To, send.Outcome, send.Error = "notifications.team."+madeSession(former), "unknown", "EOF"
			call.Kind, call.Topic, call.Status = "publish", &send.To, "transport_error"
			act.ListenerStatus = &HopAnswer{Method: http.MethodPost, Path: publishRoute, ForwardedAt: at(3), Status: http.StatusOK, AnswerBytes: 40, AnsweredAt: new(at(4)), CutAt: at(4)}
			stored = []StoredMessage{told(seq, send.To, 3)}
		case "paused_former_holder", "role_transfer_unread_mail":
			paused := *p.Fault == "paused_former_holder"
			if paused {
				register(former, -60_000, contracts.RoleTopicPrefix+role)
			}
			register(next, 5, contracts.RoleTopicPrefix+role)
			send.To = contracts.RoleTopicPrefix + role
			call.Kind, call.Topic = "send_role", &send.To
			act.Role = role
			act.HoldersBefore = &RoleClaimRead{Role: role, Key: made(contracts.RoleClaimOf(role)).Key, Found: true, Holder: madeSession(former), Revision: 1, At: at(1)}
			act.HoldersAfter = new(*act.HoldersBefore)
			act.HoldersAfter.Holder, act.HoldersAfter.Revision, act.HoldersAfter.At = madeSession(next), 2, at(9)
			act.Claim = &FaultClaim{Session: madeSession(next), Role: role, At: at(6), FormerHolderDisconnected: paused}
			if paused {
				act.DisconnectedAt, act.ReconnectedAt = new(at(2)), new(at(8))
				register(former, 7)
			} else {
				consumer, _ := bus.SessionConsumerName(act.Target)
				c.away = append(c.away, SessionAbsence{SessionID: act.Target, From: at(2), Until: new(at(10))})
				act.Unread, act.PolicyRestoredAt = &SessionConsumerRead{Session: act.Target, Consumer: consumer, NumAckPending: 1, AckFloor: act.Fence, Unread: 1, At: at(4)}, new(at(10))
			}
			first := ofRole(told(seq, direct, 3), at(3))
			first.RoleForwards = &RoleFrameForward{SessionID: madeSession(next), StreamSeq: seq + 2, StoredAt: at(6)}
			kept := ofRole(told(seq+1, bus.KeptRoleSubject(role), 4), at(3))
			kept.CopyOf = seq
			stored = []StoredMessage{first, kept}
			copies = []StoredMessage{ofRole(told(seq+2, contracts.LegacyAgentSubject(madeSession(next)), 6), at(3))}
		case "expired_or_restored_stream":
			receiver = -1
			send.To = act.Target
			call.SessionID = &send.To
			stored = []StoredMessage{told(seq, direct, 3)}
			lowered := int((faultExpiryAge + time.Second) / time.Millisecond)
			act.DisconnectedAt, act.ReconnectedAt = new(at(2)), new(at(lowered+4))
			act.Expiry = &StreamExpiryRead{MaxAgeBefore: madeStreamAge, DuplicatesBefore: madeStreamAge, FirstSeqBefore: madeFirstSeq, MaxAgeSet: faultExpiryAge, DuplicatesSet: faultExpiryAge,
				FirstSeqAfter: seq + 1, Gone: []uint64{seq}, Remaining: []uint64{}, LoweredAt: at(lowered), ReadAt: at(lowered + 1)}
			answer := register(former, lowered+3)
			answer.GapAnswer = true
			act.Resume = &FaultResume{StreamID: answer.ResumeStreamID, Seq: answer.ResumeSeq}
			committed.MaxAge = &MaxAgeRestoreRead{Restored: true, BeforeS: madeStreamAge.Seconds(), ReadS: madeStreamAge.Seconds(), Reads: 1, At: committed.At}
		}
		act.Sends = []FaultSend{send}
		if receiver >= 0 {
			all := slices.Concat(stored, copies)
			message := all[len(all)-1]
			frame := c.deliver(p, receiver, "machine-0-a", message.Subject, message.StoredAt, at(delivered), true)
			p.Frames[len(p.Frames)-1].EventID, p.Frames[len(p.Frames)-1].StreamSeq = event, message.StreamSeq
			p.StoredMessages = slices.DeleteFunc(p.StoredMessages, func(m StoredMessage) bool { return m.StreamSeq == frame.StreamSeq && m.Subject == "" })
		}
		p.StoredMessages = append(p.StoredMessages, slices.Concat(stored, copies)...)
		p.count(len(p.Frames))
		for _, m := range slices.Concat(stored, copies) {
			p.StoredMessages = append(slices.DeleteFunc(p.StoredMessages, func(held StoredMessage) bool { return held.StreamSeq == m.StreamSeq }), m)
		}
		slices.SortFunc(p.StoredMessages, func(a, b StoredMessage) int { return cmp.Compare(a.StreamSeq, b.StreamSeq) })
		c.recountAs(p)
		p.RequestAnswers.Parts, p.RequestAnswers.Count = append(p.RequestAnswers.Parts, c.part(workloadEventLine{call.At, "request_answer", call})), p.RequestAnswers.Count+1
		as := func(messages []StoredMessage) []FaultMessage {
			all := []FaultMessage{}
			for _, m := range messages {
				all = append(all, FaultMessage{Send: new(0), StreamSeq: m.StreamSeq, Subject: m.Subject, EventID: m.EventID, SenderSession: m.SenderSession, StoredAt: m.StoredAt})
			}
			return all
		}
		act.Stored, committed.Copies = as(stored), as(copies)
		for _, m := range stored {
			read := FaultCommittedRead{StreamSeq: m.StreamSeq}
			if act.Expiry == nil {
				read.Found, read.EventID = true, m.EventID
			}
			committed.Messages = append(committed.Messages, read)
		}
		clock := p.StartedAt
		reads := storeFaultReads{act: act, committed: committed}.context(*p.Fault)
		for _, injector := range []*StoreFaultInjector{&reads.LosePublishAnswer, &reads.PauseFormerHolder, &reads.TransferUnreadMail, &reads.ExpireStream} {
			injector.Committed = func(context.Context, StoreFaultAct) (StoreFaultCommitted, error) {
				clock = committed.At.Add(time.Second)
				return committed, nil
			}
		}
		c.plant(p, &clock, nil, nil, faultCut{}, reads)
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
	last := p.StoredMessages[len(p.StoredMessages)-1]
	asked := last.StoredAt.Add(30 * time.Second) // once each event of the phase has ended
	r := c.registration(madeSession(0), c.listeners()[0], asked, asked.Add(800*time.Millisecond))
	r.Topics = append(r.Topics, added)
	p.Registrations = append(p.Registrations, r)
	p.StoredMessages = append(p.StoredMessages, StoredMessage{StreamSeq: last.StreamSeq + 1, Subject: added, StoredAt: asked.Add(400 * time.Millisecond), Control: true, Bytes: madeMessageBytes})
	c.recountAs(p)
	return c
}

// madeLost is the events run with one more message, which a request sent to the session or to the role
// that it holds, and which nobody received. The record tells it as one to the session told.
func madeLost(session, told, sender int, role string) *madeCase {
	c := madeEvents()
	p := &c.phases[0]
	last := p.StoredMessages[len(p.StoredMessages)-1]
	stored := last.StoredAt.Add(30 * time.Second) // once each event of the phase has ended
	message := StoredMessage{StreamSeq: last.StreamSeq + 1, Subject: contracts.LegacyAgentSubject(madeSession(told)), Family: "agent", SenderSession: madeSession(sender), EventID: "made-lost", StoredAt: stored, Bytes: madeMessageBytes}
	call := c.answer(p, "send_direct", uint64(p.RequestAnswers.Count+1), stored.Add(-500*time.Microsecond))
	call.SourceSession, call.SessionID = message.SenderSession, new(madeSession(session))
	answers := &p.Answers.SendDirect
	if role != "" {
		message.RecipientKind, message.Role, message.KeepUntil = RecipientRole, role, stored.Add(roleholder.KeptRoleWindow)
		c.claims = append(c.claims, RoleClaim{Role: role, Change: ChangeClaim, SessionID: madeSession(session), AskedAt: stored.Add(-time.Second), AnsweredAt: new(stored.Add(-time.Second))})
		call.Kind, call.SessionID, call.Topic = "send_role", nil, new(contracts.RoleTopicPrefix+role)
		answers = &p.Answers.SendRole
	}
	*answers = AnswerSummary{LatencySummary: latencySummary([]float64{1, 1}), ByStatus: map[string]int{"200": 2}}
	p.RequestAnswers.Parts, p.RequestAnswers.Count = append(p.RequestAnswers.Parts, c.part(workloadEventLine{call.At, "request_answer", call})), p.RequestAnswers.Count+1
	p.StoredMessages = append(p.StoredMessages, message)
	p.UnfollowedStored[madeFamilySubject(message.Family)]--
	c.recountAs(p)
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

func madeAudit() *madeCase { return madeAuditOf("runs/h-v-api-audit.yaml") }

func madeAuditOf(file string) *madeCase {
	c := madeFrom(file)
	accounts := clusterAccounts(c.run)
	audit := AuditRecord{StreamConsumerStartedAt: new(madeAt(150 * time.Second)), Holds: []AuditHoldRecord{}, Failures: []FailureRecord{}}
	const calls = 1000
	drained := c.record.Finalization.StopStartedAt.Add(time.Second)
	for _, server := range jobServers {
		audit.Connections = append(audit.Connections, AuditConnectionRecord{Server: server, ServerID: madeServerID(server), ConnectedAt: madeAt(0), Subscriptions: []string{">"},
			PendingLimits: made(auditPendingLimits(&c.run.Run))})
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
	audit.Subjects = *c.put(auditSubjectsObject, workloadRaw(map[string]int64{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS": total}))
	c.audit = &audit
	return c
}

func madeReplay() *madeCase { return madeReplayOf(committedRunFiles) }

func madeReplayOf(files fs.FS) *madeCase {
	c := madeFromFiles(files, "runs/h-v-replay.yaml")
	c.files, _ = files.(fstest.MapFS)
	p := &c.phases[0]
	rate := *c.run.Run.Phases[0].ReplayRatePerS
	sent := int(rate * p.EndedAt.Sub(p.RampEndAt).Seconds())
	lines := make([]workloadEventLine, 0, sent)
	ms, fromSchedule, statuses := make([]float64, sent), []float64{}, map[string]int{"200": sent - 1, "401": 1}
	window := &answerWindow{answerScope{p.Name, *p.Step}, p.StartedAt, p.RampEndAt, p.EndedAt}
	corpus := c.run.Run.Corpus
	kinds, github := map[string]map[string]float64{"github": {}, "slack": {}}, map[time.Duration]float64{}
	order := rand.New(rand.NewPCG(uint64(c.run.Run.Seed), 0)).Perm(len(corpusDeliveries[corpus.Name]))
	for i := range sent {
		started := p.RampEndAt.Add(time.Duration(float64(i) / rate * float64(time.Second)))
		status, outcome := 200, "accepted"
		if i == 0 {
			status, outcome = 401, "refused"
		}
		answer := c.answer(p, "webhook", uint64(i+1), started)
		sender, event, _ := strings.Cut(corpusDeliveries[corpus.Name][order[i%len(order)]], " ")
		kinds[sender][event]++
		if sender == "github" {
			github[started.Sub(p.RampEndAt)/time.Minute]++
		}
		answer.Route = new("/webhook/" + sender)
		answer.Status, answer.ScheduledAt, ms[i] = fmt.Sprint(status), new(started.Add(-time.Millisecond)), answer.MS
		if since, due := window.sinceScheduled(answer); due {
			fromSchedule = append(fromSchedule, since)
		}
		row := struct {
			workloadAnswer
			Index         int    `json:"index"`
			Event         string `json:"event"`
			HTTPStatus    int    `json:"status"`
			Outcome       string `json:"outcome"`
			ForeignSecret bool   `json:"foreign_secret"`
		}{answer, i, event, status, outcome, i == 0}
		lines = append(lines, workloadEventLine{started, "webhook_delivery", row})
	}
	published, publish := c.published(p, uint64(sent+1))
	lines = append(lines, published)
	c.replayedLoad(p, kinds, slices.Max(slices.Collect(maps.Values(github))), rate*60)
	p.RequestAnswers = &ObservationParts{Parts: []string{c.part(lines...)}, Count: len(lines)}
	webhooks := AnswerSummary{LatencySummary: latencySummary(ms), ByStatus: statuses, FromSchedule: new(latencySummary(fromSchedule))}
	none := AnswerSummary{ByStatus: map[string]int{}}
	p.Answers = &R3Answers{SendDirect: none, SendRole: none, Publish: publish, Webhook: webhooks}
	c.replay = jobj{"corpus": jobj{"name": corpus.Name, "source": corpus.Name[:strings.LastIndex(corpus.Name, "-")], "manifest_object": "in/made/" + corpus.Name + "/manifest.json", "manifest_sha256": corpus.ManifestSHA256, "manifest_object_generation": "1", "deliveries": len(order), "files_verified": true},
		"rate_per_s": rate, "offered_per_s": rate, "sent": sent, "answers": webhooks, "foreign_secret": jobj{"sent": 1, "refused": 1}}
	return c
}

// replayedLoad gives a phase the load of its schedule without the profile's webhooks, and what the
// replay offers beside it.
func (c *madeCase) replayedLoad(p *PhaseRecord, deliveries map[string]map[string]float64, githubInAMinute, inAMinute float64) {
	step := owedSteps(c.run)[0]
	planned, _ := step.planned(made(step.actions(c.run.Run.Seed)))
	held := p.Load.Steady
	p.Load.Steady = map[string]LoadCounts{"live_sessions": held["live_sessions"], "roles_held": held["roles_held"]}
	for axis, n := range planned {
		p.Load.Steady[axis] = LoadCounts{Planned: n, Sent: n, Accepted: n}
	}
	stored, roles, seconds := 0.0, 0.0, p.EndedAt.Sub(p.RampEndAt).Seconds()
	for _, family := range p.Load.StoredByFamily {
		stored += family.Stored
	}
	for _, m := range p.StoredMessages {
		if m.RecipientKind == "role" && !m.Control && !m.StoredAt.Before(p.RampEndAt) && m.StoredAt.Before(p.EndedAt) {
			roles++
		}
	}
	offered := *p.Offered
	offered.Burst, offered.GitHubBusiestMinute = planned["burst"]+inAMinute, githubInAMinute
	offered.WebhookDeliveriesPerS = map[string]map[string]float64{}
	for sender, events := range deliveries {
		offered.WebhookDeliveriesPerS[sender] = map[string]float64{}
		for event, n := range events {
			offered.WebhookDeliveriesPerS[sender][event] = n / seconds
		}
	}
	offered.RecipientsPerMessageByKind = map[string]float64{"session": planned["recipients_per_message_by_kind/session"] / stored}
	if roles > 0 {
		offered.RecipientsPerMessageByKind["role"] = roles / stored
	}
	p.Offered = &offered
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
	commit := m["harness"].(jobj)["commit"].(string)
	committed := made(statedRun(files, RunMeta{File: name, Effective: madeEffective(commit)}, commit))
	m["run"], m[judgeTestRunFilesKey] = madeJSON[jobj](committed.meta), files
}

type evidenceRow struct {
	name, clause, says string
	change             func(m jobj)
}

// answerThrough gives the receipt that a phase took last, a drive's own, another reply inbox.
func answerThrough(m jobj, inbox string) {
	frames := phaseOf(m, 0)["recipient_transcripts"].([]any)
	frame := frames[len(frames)-1].(jobj)
	frame["ReplyInbox"], frame["ReplySubject"] = inbox, inbox+".1"
}

// giveBack makes the receipt of a message that was stored during a drive, after its last reload, the
// second delivery of that message. Beside a reload, that reload ran until the storing.
func giveBack(m jobj, beside bool) {
	p := phaseOf(m, 0)
	for _, name := range slices.Sorted(maps.Keys(m["drives"].(jobj))) {
		drive := first(m["drives"].(jobj)[name])
		reloads, _ := drive["harness_reloads"].([]any)
		if len(reloads) == 0 {
			continue
		}
		last := reloads[len(reloads)-1].(jobj)
		for _, frame := range p["recipient_transcripts"].([]any) {
			stored := madeJSON[time.Time](frame.(jobj)["StoredAt"])
			if !stored.After(madeJSON[time.Time](last["ended_at"])) || !stored.Before(madeJSON[time.Time](drive["ended_at"])) {
				continue
			}
			if beside {
				last["ended_at"] = stored
			}
			frame.(jobj)["Delivered"] = 2
			read := p["stream_reads"].(jobj)[StreamReadSession].(jobj)
			read["deliveries"], read["redelivered"] = madeJSON[int](read["deliveries"])+1, madeJSON[int](read["redelivered"])+1
			return
		}
	}
	panic("the made drives hold no such receipt")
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

func addRow(m jobj, kind string, value any) {
	ref, store := first(m["event_parts"]), maps.Clone(m[judgeTestStoreKey].(judgeTestStore))
	name := ref["object"].(string)
	data := slices.Concat(store[name], workloadRaw(workloadEventLine{madeAt(0), kind, value}), []byte("\n"))
	store[name], ref["bytes"], ref["sha256"], m[judgeTestStoreKey] = data, len(data), sha256Hex(data), store
}

// refusedKeptSend stores a kept send that kill_nats_server refused, and the claim that was due a minute
// after the event and was not made for it. The claim leaves the role claims.
func refusedKeptSend(m jobj, change func(message, claim *LoadError, began, ended time.Time)) {
	event := first(m["events"].(jobj)["kill_nats_server"])
	began, ended := madeJSON[time.Time](event["started_at"]), madeJSON[time.Time](event["ended_at"])
	changes := m["recipient_changes"].(jobj)
	role := changes["role_claims"].([]any)[0].(jobj)
	changes["role_claims"] = changes["role_claims"].([]any)[1:]
	message := LoadError{Event: new("kill_nats_server"), Action: actionMessage, SessionID: new(role["session_id"].(string)), Status: "503",
		ScheduledAt: began.Add(time.Second), StartedAt: began.Add(time.Second), EndedAt: began.Add(4 * time.Second)}
	claim := message
	claim.Action, claim.ScheduledAt, claim.StartedAt, claim.EndedAt = actionKeepClaim, ended.Add(time.Minute), ended.Add(time.Minute), ended.Add(time.Minute)
	claim.Cause = &LoadCause{Action: actionMessage}
	change(&message, &claim, began, ended)
	if claim.Cause != nil && claim.Cause.StartedAt.IsZero() {
		claim.Cause.StartedAt, claim.Cause.EndedAt = message.StartedAt.Add(time.Microsecond), message.EndedAt.Add(-time.Microsecond)
	}
	once := map[string]AxisRefusals{}
	for _, failed := range []LoadError{message, claim} {
		once[failed.Action] = AxisRefusals{Explained: map[string]float64{"503": 1}, Unexplained: map[string]float64{}, Expected: map[string]float64{}}
		addRow(m, loadErrorRow, failed)
	}
	phaseOf(m, 0)["load"].(jobj)["refused_actions"] = once
	event["load_errors"] = jobj{actionMessage: jobj{"503": 1}, actionKeepClaim: jobj{"503": 1}}
}

// reloadCutOff stores a registration that failed at a time after the first reload of the drive
// role_lane_refused_revoked began, and has the drive count n of them.
func reloadCutOff(m jobj, after time.Duration, n int) {
	const drive = "role_lane_refused_revoked"
	record := first(m["drives"].(jobj)[drive])
	at := made(time.Parse(time.RFC3339Nano, first(record["harness_reloads"])["started_at"].(string))).Add(after)
	addRow(m, loadErrorRow, LoadError{Event: new(drive), Action: actionRegistration, SessionID: new(madeSession(0)), Status: "503", Error: "nats: no responders available for request", StartedAt: at, EndedAt: at})
	p := phaseOf(m, 0)
	p["load"].(jobj)["refused_actions"].(jobj)[actionRegistration] = AxisRefusals{Explained: map[string]float64{"503": 1}, Unexplained: map[string]float64{}, Expected: map[string]float64{}}
	registrations := p["registration_transcripts"].([]any)
	i := slices.IndexFunc(registrations, func(r any) bool { return r.(jobj)["SessionID"] == madeSession(0) })
	refused := maps.Clone(registrations[i].(jobj))
	refused["SentAt"], refused["At"], refused["Status"], refused["Err"], refused["ConsumerStart"] = at, at, http.StatusServiceUnavailable, "no responders", 0
	answered := uint64(0)
	for _, f := range madeJSON[[]FrameTranscript](p["recipient_transcripts"]) {
		if f.SessionID == madeSession(0) && !f.AnsweredAt.After(at) {
			answered = max(answered, f.StreamSeq)
		}
	}
	refused["ResumePresent"], refused["ResumeSeq"], refused["ResumeStreamID"] = true, answered, madeStreamID
	p["registration_transcripts"] = append(slices.Clone(registrations), refused)
	if n > 0 {
		record["load_errors"] = map[string]map[string]int{actionRegistration: {"503": n}}
	}
}

// registrationAsClaim counts one of the first phase's registrations as the claim of a kept role.
func registrationAsClaim(m jobj) {
	lags := phaseOf(m, 0)["load"].(jobj)["lag"].(jobj)
	registrations := lags[actionRegistration].(jobj)
	claim := maps.Clone(registrations)
	registrations["count"], claim["count"] = registrations["count"].(float64)-1, 1
	lags[actionKeepClaim] = claim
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
			{"a follow that was answered too late for a call", "whole", "changes of what a session follows whose answer came after the next was asked for, or too late for a call", func(m jobj) {
				answeredLate(m, "follows")
			}},
			{"a claim that was answered too late for a call", "whole", "calls for a role whose answer came after the next of their session was asked for, or too late for a call", func(m jobj) {
				answeredLate(m, "role_claims")
			}},
			{"one action more than was planned, which no row explains", "whole", "of question_map_per_s, and planned", func(m jobj) {
				counts := phaseOf(m, 0)["load"].(jobj)["steady"].(jobj)["question_map_per_s"].(jobj)
				counts["sent"], counts["accepted"] = counts["planned"].(float64)+1, counts["planned"].(float64)+1
			}},
			{"one action fewer than was planned, which no row explains", "whole", "of question_map_per_s, and planned", func(m jobj) {
				counts := phaseOf(m, 0)["load"].(jobj)["steady"].(jobj)["question_map_per_s"].(jobj)
				counts["sent"], counts["accepted"] = counts["planned"].(float64)-1, counts["planned"].(float64)-1
			}},
			{"a registration counted as a claim of a kept role", "whole", "began 1 claims of a kept role, and its event parts show 0 that completed and 0 that failed", registrationAsClaim},
			{"a claim of a kept role that completed", "", "", func(m jobj) {
				registrationAsClaim(m)
				addRow(m, keptCompletionRow, jobj{"role": scheduleRoleID(0), "exchange_at": phaseOf(m, 0)["ramp_end_at"]})
			}},
			{"a claim of a kept role counted as a registration", "whole", "began 0 claims of a kept role, and its event parts show 1 that completed and 0 that failed", func(m jobj) {
				addRow(m, keptCompletionRow, jobj{"role": scheduleRoleID(0), "exchange_at": phaseOf(m, 0)["ramp_end_at"]})
			}},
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
			{"a stop that the follows leave out", "whole", "1 stops that ended no following", func(m jobj) {
				changes := m["recipient_changes"].(jobj)
				changes["follows"] = slices.DeleteFunc(changes["follows"].([]any), func(c any) bool { return c.(jobj)["change"] == ChangeStop })
			}},
			{"a stop whose call took no time", "whole", "1 stops whose call took longer than the stop", func(m jobj) {
				first(phaseOf(m, 0)["session_stops"])["delete"].(jobj)["took_ms"] = 0
			}},
			{"a registration without a topic that its session follows", "whole", "1 registrations that leave out a topic whose following did not end", func(m jobj) {
				p, changes := phaseOf(m, 0), m["recipient_changes"].(jobj)
				again := maps.Clone(first(p["registration_transcripts"]))
				again["Topics"], again["SentAt"], again["At"] = []any{}, p["ended_at"], p["ended_at"]
				p["registration_transcripts"] = append(p["registration_transcripts"].([]any), again)
				changes["follows"] = append(changes["follows"].([]any), jobj{"session_id": again["SessionID"], "change": ChangeFollow, "topics": []any{}, "asked_at": again["SentAt"], "answered_at": again["At"]})
			}},
			{"a follow that names a topic twice", "whole", "1 changes that name a topic twice", func(m jobj) {
				follow, registration := first(m["recipient_changes"].(jobj)["follows"]), first(phaseOf(m, 0)["registration_transcripts"])
				twice := append(slices.Clone(follow["topics"].([]any)), follow["topics"].([]any)[0])
				follow["topics"], registration["Topics"] = twice, twice
			}},
			{"a message numbered after one that the stream stored later", "whole", "messages out of the order in which the stream stored them", func(m jobj) {
				first(phaseOf(m, 0)["stored_messages"])["StreamSeq"] = 1 << 20
			}},
			{"a role claim left out", "whole", "1 follows of a role that their session never claimed", func(m jobj) {
				changes := m["recipient_changes"].(jobj)
				changes["role_claims"] = changes["role_claims"].([]any)[1:]
			}},
			{"a refusal by an event that the run does not have", "whole", "phase one-times/0 holds 1 refusals that name an event which did not run at their time, the first: a message", func(m jobj) {
				at := made(time.Parse(time.RFC3339Nano, phaseOf(m, 0)["ramp_end_at"].(string)))
				phaseOf(m, 0)["load"].(jobj)["refused_actions"] = map[string]AxisRefusals{actionMessage: {Explained: map[string]float64{"503": 1}, Unexplained: map[string]float64{}, Expected: map[string]float64{}}}
				addRow(m, loadErrorRow, LoadError{Event: new("kill_nats_server"), Action: actionMessage, Status: "503", SessionID: new(madeSession(0)), ScheduledAt: at, StartedAt: at, EndedAt: at})
			}},
			{"a claim of a role that another cause than its kept send stopped", "whole", "began 0 claims of a kept role, and its event parts show 0 that completed and 1 that failed", func(m jobj) {
				addRow(m, loadErrorRow, LoadError{Action: actionKeepClaim, SessionID: new(madeSession(0)), Cause: &LoadCause{Action: actionRegistration},
					ScheduledAt: made(time.Parse(time.RFC3339Nano, phaseOf(m, 0)["ramp_end_at"].(string)))})
			}},
			{"a claim of a role that began and failed, and is not counted", "whole", "began 0 claims of a kept role, and its event parts show 0 that completed and 1 that failed", func(m jobj) {
				addRow(m, loadErrorRow, LoadError{Action: actionKeepClaim, SessionID: new(madeSession(0)), ScheduledAt: made(time.Parse(time.RFC3339Nano, phaseOf(m, 0)["ramp_end_at"].(string)))})
			}},
			{"a role hand-back left out", "whole", "1 hand-backs of a stop or of a stored release that the role claims leave out", func(m jobj) {
				changes := m["recipient_changes"].(jobj)
				changes["role_claims"] = changes["role_claims"].([]any)[:1]
			}},
			{"a role hand-back that got no answer", "whole", "1 hand-backs that no stop and no stored release shows", func(m jobj) {
				m["recipient_changes"].(jobj)["role_claims"].([]any)[1].(jobj)["answered_at"] = nil
			}},
			{"a role hand-back of another session", "whole", "1 hand-backs of a role that their session had not claimed", func(m jobj) {
				m["recipient_changes"].(jobj)["role_claims"].([]any)[1].(jobj)["session_id"] = madeSession(0)
			}},
			{"a role claim that stands in it twice", "whole", "1 calls for a role that stand in it twice", func(m jobj) {
				changes := m["recipient_changes"].(jobj)
				changes["role_claims"] = slices.Insert(changes["role_claims"].([]any), 0, changes["role_claims"].([]any)[0])
			}},
			{"a registration of the schedule left out", "whole", "holds 4 registrations that its schedule sent, and began 5 actions that send one", func(m jobj) {
				phaseOf(m, 0)["registration_transcripts"] = phaseOf(m, 0)["registration_transcripts"].([]any)[1:]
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
			{"twice the webhooks that its rows show", "whole", "webhook_deliveries_per_s[github push] 60, not 0.79", func(m jobj) {
				phaseOf(m, 0)["offered"].(jobj)["webhook_deliveries_per_s"].(jobj)["github"].(jobj)["push"] = 60
			}},
			{"no busiest minute", "whole", "webhook_deliveries_per_s[github/busiest_minute] 0, not 1564", func(m jobj) {
				delete(phaseOf(m, 0)["offered"].(jobj), "github_busiest_minute")
			}},
			{"recipients that no session was", "whole", "recipients_per_message_by_kind[session] 7", func(m jobj) {
				phaseOf(m, 0)["offered"].(jobj)["recipients_per_message_by_kind"].(jobj)["session"] = 7
			}},
			{"a burst beyond its messages and deliveries", "whole", "offered a burst of 9999", func(m jobj) { phaseOf(m, 0)["offered"].(jobj)["burst"] = 9999 }},
			{"a burst below its mean minute", "whole", "offered a burst of 1,", func(m jobj) { phaseOf(m, 0)["offered"].(jobj)["burst"] = 1 }},
			{"twice the sessions of its profile", "replay.rate", "offered live_sessions", func(m jobj) {
				offered := phaseOf(m, 0)["offered"].(jobj)
				offered["live_sessions"] = 2 * offered["live_sessions"].(float64)
			}},
			{"another plan than its schedule", "whole", "of question_map_per_s, and its schedule", func(m jobj) {
				counts := phaseOf(m, 0)["load"].(jobj)["steady"].(jobj)["question_map_per_s"].(jobj)
				for _, count := range []string{"planned", "sent", "accepted"} {
					counts[count] = counts[count].(float64) + 1
				}
			}},
			{"nothing of what its schedule holds", "whole", "holds nothing of question_map_per_s", func(m jobj) {
				delete(phaseOf(m, 0)["load"].(jobj)["steady"].(jobj), "question_map_per_s")
			}},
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
			{"a family set beside its whole profile, webhooks among it", "whole", "and its schedule", func(m jobj) {
				family := phaseOf(m, 0)["load"].(jobj)["stored_by_family"].(jobj)["github"].(jobj)
				family["profile"] = family["stored"]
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
			{"the killed holder as the receiver of each message owed to the next one", "drives.role-kill", "owed message e1 went to load-drive-killed-holder-00000001, which is not the next holder", func(m jobj) {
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
				driveReadOf(m, "webhook_replay_in_process", "answers")["value"].([]any)[1].(jobj)["sent_at"] = driveTime(m, "webhook_replay_in_process", 4*time.Second)
			}},
			{"a drive's program that outlived the drive", "whole", "of the drive takeover_stalled_handback ran from", func(m jobj) {
				for _, p := range m["programs"].([]any) {
					if program := p.(jobj); program["drive"] == handbackDrive {
						late := made(time.Parse(time.RFC3339Nano, program["ended_at"].(string))).Add(time.Hour)
						i := slices.IndexFunc(m["process_output"].([]any), func(o any) bool { return o.(jobj)["instance_id"] == program["instance_id"] })
						program["ended_at"], m["process_output"].([]any)[i].(jobj)["wait_result"].(jobj)["at"] = late, late
					}
				}
			}},
			{"a hand-back that does not say how many naks its proxy read", "whole", "takeover_stalled_handback[0]'s evidence handback_proxy holds no naks_read_after_stall", func(m jobj) {
				editEvidence(handbackTestDrive(m), "handback_proxy", func(shown *jobj) { delete(*shown, "naks_read_after_stall") })
			}},
			{"a refused delivery that no line of the log shows", "whole", "says that its event's delivery was refused, and its log holds no such line", func(m jobj) {
				delete(driveReadOf(m, mentionDrive, "log")["value"].(jobj)["lines"].(jobj), "held_event")
			}},
			{"a drive's program that opened one connection fewer", "whole", "names the connections", func(m jobj) {
				for _, p := range m["programs"].([]any) {
					if program := p.(jobj); program["drive"] == handbackDrive {
						program["connection_names"] = program["connection_names"].([]any)[1:]
					}
				}
			}},
			{"a program whose end was read after the run", "whole", "outside of its run, which ended at", func(m jobj) {
				first(m["process_output"])["wait_result"].(jobj)["at"] = made(time.Parse(time.RFC3339Nano, m["attempt"].(jobj)["ended_at"].(string))).Add(time.Hour)
			}},
			{"a key that is listed twice after the deregistration", "whole", "s row after the deregistration reads", func(m jobj) {
				left := driveReadOf(m, "interest_registration", "interest_keys_after_deregister")
				left["value"] = jlist("load-other", "load-other")
			}},
			{"a refused registration that no transcript shows", "whole", "stored the refusal 503 of a registration of session \"load-session-00000000\" at", func(m jobj) {
				at := made(time.Parse(time.RFC3339Nano, phaseOf(m, 0)["ramp_end_at"].(string)))
				addRow(m, loadErrorRow, LoadError{Action: actionRegistration, Status: "503", SessionID: new(madeSession(0)), ScheduledAt: at, StartedAt: at, EndedAt: at})
				phaseOf(m, 0)["load"].(jobj)["refused_actions"].(jobj)[actionRegistration] = AxisRefusals{Explained: map[string]float64{"503": 1}, Unexplained: map[string]float64{}, Expected: map[string]float64{}}
			}},
			{"a registration that the drive's reload cut off", "", "", func(m jobj) { reloadCutOff(m, 0, 1) }},
			{"a registration cut off, which no drive counts", "whole", "role_lane_refused_revoked[0]'s load_errors is {}, and what the run stored of it shows {\"registration\":{\"503\":1}}", func(m jobj) { reloadCutOff(m, 0, 0) }},
			{"a registration cut off, counted twice", "whole", "role_lane_refused_revoked[0]'s load_errors is {\"registration\":{\"503\":2}}", func(m jobj) { reloadCutOff(m, 0, 2) }},
			{"a registration that failed before the drive's first reload", "whole", "explains the 503 of a registration", func(m jobj) { reloadCutOff(m, -time.Millisecond, 1) }},
			{"a log line that a pass must not have", "drives.registration", "holds a line it must not: a pass of a chunked store failed", func(m jobj) {
				lines := driveReadOf(m, "interest_registration", "log")["value"].(jobj)["lines"].(jobj)
				lines["other"] = []any{jobj{"line": 1 << 20, "level": "ERROR", "msg": "a pass", "attrs": jobj{reaperChunksAttr: "0", "error": "no bucket"}}}
			}},
			{"a mention that another Dispatch than the drive's build held", "drives.first-delivery", "names build 7777777777777777777777777777777777777777, and the Dispatch it acted on ran at", func(m jobj) {
				driveRecord(m, mentionDrive)["build"] = jsha('7')[:40]
			}},
			{"two copies of the frame on the kept lane", "drives.bad-envelope", "its kept-lane copies at [601 602], not one copy", func(m jobj) {
				driveReadOf(m, "undecodable_role_envelope", "stored_frames")["value"].(jobj)["kept"] = []any{601, 602}
			}},
			{"session_copies null", "drives.bad-envelope", "holds no read session_copies", func(m jobj) { driveReadOf(m, "undecodable_role_envelope", "session_copies")["value"] = nil }},
			{"kept_lane_copy the text x", "drives.bad-envelope", "a read of another form: read kept_lane_copy", func(m jobj) { driveReadOf(m, "undecodable_role_envelope", "kept_lane_copy")["value"] = "x" }},
			{"no key list after the deregistration", "drives.registration", "holds no read interest_keys_after_deregister", func(m jobj) {
				driveReadOf(m, "interest_registration", "interest_keys_after_deregister")["value"] = nil
			}},
			{"no row read after the deregistration", "drives.registration", "holds no read " + interestRowRead, func(m jobj) {
				driveReadOf(m, "interest_registration", interestRowRead)["value"] = nil
			}},
			{"topics of a row that was not found", "whole", "row after the deregistration reads", func(m jobj) {
				driveReadOf(m, "interest_registration", interestRowRead)["value"].(jobj)["topics"] = 1
			}},
			{"a second listener's read with one member less", "drives.registration", "it lacks a member that its writer gives", func(m jobj) {
				delete(driveReadOf(m, "interest_registration", "second_listener")["value"].(jobj), "missing")
			}},
			{"a build that the run does not make", "drives.registration", "which its run does not make", func(m jobj) {
				driveRecord(m, "interest_registration")["build"] = jsha('7')[:40]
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
			{"an event that the record holds twice", "events.timings", "the phase's list names it 1 time(s), and the record holds 2 of it there", func(m jobj) {
				events := m["events"].(jobj)
				events["slow_recipients"] = append(events["slow_recipients"].([]any), events["slow_recipients"].([]any)[0])
			}},
			{"an event with other params than its run file's", "whole", "slow_recipients[0]'s params are", func(m jobj) {
				first(m["events"].(jobj)["slow_recipients"])["params"] = jobj{"share": 0.2}
			}},
			{"an event that names another share", "whole", "absent_recipients[0]'s share is 0.2", func(m jobj) {
				first(m["events"].(jobj)["absent_recipients"])["share"] = 0.2
			}},
			{"a made event that names a missing route", "whole", "was made, and names the route", func(m jobj) {
				first(m["events"].(jobj)["kill_nats_server"])["not_run_route"] = "GET /healthz"
			}},
			{"an absent session that received its message", "whole", "absent_recipients[0]'s received_anyway is 1", func(m jobj) {
				first(m["events"].(jobj)["absent_recipients"])["received_anyway"] = 1
			}},
			{"a slow session that was not slowed", "whole", "slow_recipients[0]'s not_slowed is 1, and the run shows 0", func(m jobj) {
				first(m["events"].(jobj)["slow_recipients"])["not_slowed"] = 1
			}},
			{"connections that closed before their event", "whole", "and closed its last connection at", func(m jobj) {
				first(m["events"].(jobj)["reconnect_all"])["all_closed_at"] = madeAt(0)
			}},
			{"a revocation that no reload made", "whole", "reloaded the servers' authorization 1 times for its 2 sessions", func(m jobj) {
				event := first(m["events"].(jobj)["revoke_credential"])
				event["harness_reloads"] = event["harness_reloads"].([]any)[1:]
			}},
			{"an explained error that no stored call shows", "whole", `kill_nats_server explains the errors {"message":{"503":1}}`, func(m jobj) {
				first(m["events"].(jobj)["kill_nats_server"])["load_errors"] = jobj{actionMessage: jobj{"503": 1}}
			}},
			{"a move that does not say how many messages did not come", "events.timings", "times other deliveries of the messages stored during its move", func(m jobj) {
				delete(first(m["events"].(jobj)["rolling_restart"]), "no_delivery")
			}},
			{"a refusal due after its event", "whole", "holds 2 refusals that name an event which did not run at their time, the first: a message", func(m jobj) {
				refusedKeptSend(m, func(message, _ *LoadError, _, ended time.Time) {
					message.ScheduledAt, message.StartedAt, message.EndedAt = ended.Add(time.Minute), ended.Add(time.Minute), ended.Add(2*time.Minute)
				})
			}},
			{"a refusal that ended before its event", "whole", "holds 2 refusals that name an event which did not run at their time, the first: a message", func(m jobj) {
				refusedKeptSend(m, func(message, _ *LoadError, began, _ time.Time) {
					message.ScheduledAt, message.StartedAt, message.EndedAt = began.Add(-3*time.Second), began.Add(-3*time.Second), began.Add(-time.Second)
				})
			}},
			{"a claim due after its event that names no cause", "whole", "holds 1 refusals that name an event which did not run at their time, the first: a keep_claim", func(m jobj) {
				refusedKeptSend(m, func(_, claim *LoadError, _, _ time.Time) { claim.Cause = nil })
			}},
			{"a claim whose cause no stored refusal shows", "whole", "holds 1 refusals that name an event which did not run at their time, the first: a keep_claim", func(m jobj) {
				refusedKeptSend(m, func(_, claim *LoadError, _, _ time.Time) {
					claim.Cause.StartedAt = claim.Cause.StartedAt.Add(-time.Hour)
				})
			}},
			{"a role of the revoked credential under another name in each place of the record", "whole", "messages that no stored request of the phase sent", func(m jobj) {
				role := "load-paths-" + madeSession(madeEventSessions-1)
				maps.Copy(m, madeJSON[jobj](json.RawMessage(bytes.ReplaceAll(judgeRecordJSON(m), []byte(role), []byte(role+"-changed")))))
			}},
			{"an absence that nothing made", "whole", "the record holds 1 absences that no event and no planted fault made, the first of " + madeSession(2), func(m jobj) {
				changes := m["recipient_changes"].(jobj)
				changes["absences"] = append(changes["absences"].([]any), jobj{"session_id": madeSession(2), "from": phaseOf(m, 0)["ended_at"], "until": nil})
			}},
			{"an absence from long before the event that made it", "whole", "the record holds 1 absences that no event and no planted fault made", func(m jobj) {
				first(m["recipient_changes"].(jobj)["absences"])["from"] = phaseOf(m, 0)["ramp_end_at"]
			}},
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
			{"a killed server that is the same process afterwards", "events.timings", "server \"NMADENATS2\" after its start and \"NMADENATS2\" before its kill", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["kill_nats_server"]), "nats_back", func(back *jobj) { (*back)["server_id"] = madeServerID("nats-2") })
			}},
			{"a revoked credential that a server still admits", "events.timings", "and servers [nats-1] after it", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["revoke_credential"]), "admitted_after", func(answer *jobj) { (*answer)["servers"] = jlist("nats-1") })
			}},
			{"a revoked credential that no server admitted before", "events.timings", "show that servers [] admitted the credential of session", func(m jobj) {
				editEvidence(first(m["events"].(jobj)["revoke_credential"]), "admitted_before", func(answer *jobj) { (*answer)["servers"] = []any{} })
			}},
			{"every count but stored removed", "record", "/phases/*/counts lacks absent, delivered, delivered_twice, eligible, gaps, lost, storage_to_receipt, undecided", func(m jobj) { setTo(phaseOf(m, 0)["counts"].(jobj), "stored") }},
			{"wakes left out that no stored message shows", "events.counts", "holds 0 wakes of the harness's own messages, and leaves out 3", func(m jobj) { phaseOf(m, 0)["load"].(jobj)["control_wakes"] = 3 }},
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
			{"a rule that was not run, with a missing series", "job.not-served", "is reported not_run, with the missing series [filled]", func(m jobj) {
				for _, rule := range m["evaluator"].(jobj)["rules"].([]any) {
					if rule := rule.(jobj); rule["status"] == ruleNotRun {
						rule["missing_series"] = []any{"filled"}
					}
				}
			}},
		}},
		{"the drive of an old build", "h-v-drive-events", func() *madeCase { return madeDrives("runs/h-v-drive-5f3d552e.yaml") }, []evidenceRow{
			{"the inbox of the drive's own old listener, which names no session", "", "", func(jobj) {}},
			{"an inbox that names no session, once the drive's own listener ended", "whole", "receipts that another session's inbox answers", func(m jobj) {
				for _, p := range m["programs"].([]any) {
					if p := p.(jobj); p["program"] == programListener && p["drive"] == mentionDrive {
						p["ended_at"] = p["started_at"]
					}
				}
			}},
			{"a lost delivery, beside an old build that the drive alone starts", "drives.no-loss", "lost 1 deliveries, and no fault planted there loses one", func(m jobj) { unreceived(m, "lost_deliveries", "lost") }},
			{"another session's inbox, while the drive's own old listener runs", "whole", "receipts that another session's inbox answers", func(m jobj) {
				answerThrough(m, "_INBOX.made.another-session")
			}},
		}},
		{"an old listener that serves the load", "h-v-drive-events", func() *madeCase { return madeDrives("runs/h-v-drive-22a9041a.yaml") }, []evidenceRow{
			{"a lost delivery, which the run records", "", "", func(m jobj) { unreceived(m, "lost_deliveries", "lost") }},
		}},
		{"the drives at the head", "h-v-drive-events", func() *madeCase { return madeDrives("runs/h-v-drive-events.yaml") }, []evidenceRow{
			{"an inbox that names no session, while a drive's own listener of the head runs", "whole", "receipts that another session's inbox answers", func(m jobj) {
				answerThrough(m, "_INBOX.made")
			}},
			{"a lost delivery", "drives.no-loss", "lost 1 deliveries, and no fault planted there loses one", func(m jobj) { unreceived(m, "lost_deliveries", "lost") }},
			{"a kept copy that is kept an hour from its own storing", "whole", "1 messages kept until another time than their role's window gives", func(m jobj) {
				stored := phaseOf(m, 0)["stored_messages"].([]any)
				i := slices.IndexFunc(stored, func(m any) bool { return m.(jobj)["RoleForwards"] != nil })
				forward := stored[i].(jobj)["RoleForwards"].(jobj)
				for _, copied := range stored {
					if copied := copied.(jobj); copied["StreamSeq"] == forward["StreamSeq"] {
						copied["KeepUntil"] = madeJSON[time.Time](copied["StoredAt"]).Add(roleholder.KeptRoleWindow)
					}
				}
			}},
			{"a message that came at its second delivery, beside a drive's reload", "", "", func(m jobj) { giveBack(m, true) }},
			{"a message that came at its second delivery, beside no reload", "whole", "1 receipts of a later delivery than their session had", func(m jobj) { giveBack(m, false) }},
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
			{"a stored message that carries no send's text", "events.drive-faults", "carries the text of none of its 1 sends", func(m jobj) {
				editEvidence(first(m["faults"].(jobj)["expired_or_restored_stream"]), "fault_act", func(act *StoreFaultAct) { act.Stored[0].Send = nil })
			}},
			{"a withheld answer whose session was not away", "events.drive-faults", "holds no absence of " + madeSession(2) + " while its answers were withheld", func(m jobj) {
				m["recipient_changes"].(jobj)["absences"] = []any{}
			}},
			{"more unread messages than the stream stored", "events.drive-faults", "of " + madeSession(2) + " held 9 messages above", func(m jobj) {
				editEvidence(first(m["faults"].(jobj)["role_transfer_unread_mail"]), "fault_act", func(act *StoreFaultAct) { act.Unread.NumPending = 8 })
			}},
			{"a copy of a message that the stream never stored", "whole", "a copy of message 1, which is no earlier message of its role, id and sender", func(m jobj) {
				for _, message := range phaseOf(m, 1)["stored_messages"].([]any) {
					if message := message.(jobj); message["CopyOf"] != nil {
						message["CopyOf"] = 1
					}
				}
			}},
			{"a kept copy from another sender than its original", "whole", "which is no earlier message of its role, id and sender", func(m jobj) {
				for _, message := range phaseOf(m, 1)["stored_messages"].([]any) {
					if message := message.(jobj); message["CopyOf"] != nil {
						message["SenderSession"] = madeSession(1)
					}
				}
			}},
			{"a kept copy on the lane of another role", "whole", "the kept lane of another role", func(m jobj) {
				for _, message := range phaseOf(m, 1)["stored_messages"].([]any) {
					if message := message.(jobj); message["CopyOf"] != nil {
						message["Subject"] = bus.KeptRoleSubject("another")
					}
				}
			}},
			{"a kept copy that names no original", "whole", ", which does not say that it is a copy of message", func(m jobj) {
				for _, message := range phaseOf(m, 1)["stored_messages"].([]any) {
					delete(message.(jobj), "CopyOf")
				}
			}},
			{"a message of the load with no event id", "whole", "on notifications.team." + madeSession(0) + " with no event id", func(m jobj) {
				first(phaseOf(m, 1)["stored_messages"])["EventID"], first(phaseOf(m, 1)["recipient_transcripts"])["EventID"] = "", ""
			}},
			{"a takeover record with an event id", "whole", "and such a record has none", func(m jobj) {
				record := first(phaseOf(m, 1)["stored_messages"])
				record["Subject"], record["EventID"] = bus.TakeoverSubjectPrefix+"made", "made"
			}},
			{"a receipt from another stream beside a lowered age", "whole", "nothing replaced the run's one", func(m jobj) {
				first(phaseOf(m, 3)["recipient_transcripts"])["StreamID"] = "another"
			}},
			{"messages of a family that the profile has none of", "whole", "which has none of it", func(m jobj) {
				phaseOf(m, 0)["load"].(jobj)["stored_by_family"].(jobj)["envoy_takeover"] = jobj{"profile": 1, "stored": 0, "excused": 0}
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
		{"a program's calls under another program's name", "audit.programs", "tallies calls of machine-0-a under \"dispatch", func(m jobj) {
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
	unfollowed := func(keys string) string {
		return strings.Replace(whole, `"unfollowed_stored":{`, `"unfollowed_stored":{`+keys, 1)
	}
	if _, err := ReadEndRecord([]byte(unfollowed(`"notifications.github.Login.added":1,"notifications.github.login.added":2,"notifications.github.LOGIN.added":3,`))); err != nil {
		t.Errorf("a map with keys that differ only in their letters does not read: %v", err)
	}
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
		{"a member given twice in other letters", func() string { return strings.Replace(whole, `"status":`, `"Status":"failed","status":`, 1) }, []string{"/status is given twice, once as Status"}},
		{"a time given again as null in other letters", func() string {
			reconnect := workloadRaw(first(judgeTestRuns["h-v-event-faults"]()["events"].(jobj)["reconnect_all"]))
			m := judgeTestRuns["h-v-event-faults"]()
			m["events"].(jobj)["reconnect_all"] = []any{json.RawMessage(slices.Concat(reconnect[:len(reconnect)-1], []byte(`,"Reconnect_At":null}`)))}
			return string(judgeRecordJSON(m))
		}, []string{"/events/reconnect_all/0/Reconnect_At is given twice, once as reconnect_at"}},
		{"a key of a map given twice", func() string { return unfollowed(`"notifications.github.Made":1,"notifications.github.Made":2,`) }, []string{"/unfollowed_stored/notifications.github.Made is given twice"}},
		{"a member given twice in other letters beside the keys of a map", func() string { return strings.Replace(whole, `"device":`, `"Device":"made","device":`, 1) }, []string{"/device is given twice, once as Device"}},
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
	status := jobj{"conditions": []any{jobj{"type": condition, "status": "True"}}, "startTime": of.Attempt.StartedAt.Truncate(time.Second)}
	if condition == jobComplete {
		status["completionTime"] = of.Attempt.EndedAt.Add(time.Second).Truncate(time.Second)
	}
	if failed > 0 {
		status["failed"] = failed
	}
	if succeeded > 0 {
		status["succeeded"] = succeeded
	}
	return jobj{"apiVersion": "batch/v1", "kind": "Job", "metadata": jobj{"name": of.Job.Name, "generateName": of.Job.Name[:strings.LastIndex(of.Job.Name, "-")+1], "namespace": of.Job.Namespace, "uid": "manager-uid"},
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
	ended := func(failed, succeeded int, condition, field string, value any) jobj {
		job := judgeTestJob(lacking, failed, succeeded, condition)
		job["status"].(jobj)[field] = value
		return job
	}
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
		{"a Job that began after its attempt", first, ended(0, 1, jobComplete, "startTime", madeAt(24*time.Hour)), "before its Job did"},
		{"a Job with no start", first, ended(0, 1, jobComplete, "startTime", nil), "before its Job did"},
		{"a Job complete before its attempt ended", first, ended(0, 1, jobComplete, "completionTime", madeAt(0)), "not within 10m0s after it"},
		{"a Job complete long after its attempt ended", first, ended(0, 1, jobComplete, "completionTime", madeAt(24*time.Hour)), "not within 10m0s after it"},
		{"a Job that began at no time", first, ended(0, 1, jobComplete, "startTime", time.Time{}), "before its Job did"},
		{"a failed Job with no failed pod", first, judgeTestJob(lacking, 0, 0, jobFailed), "failed, and none of its pods did"},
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
			if report, err := JudgeRecord(t.Context(), "h-v-job", record, JudgeOptions{Attempt: parts}); err != nil || !report.Passed {
				t.Fatalf("what -keep wrote reads %s (%v)\n%s", report.Status, err, verdictText(report))
			}
			if given, kept := made(ParseManagerJobRecord(workloadRaw(row.job))), made(ParseManagerJobRecord(parts[keptJob])); !reflect.DeepEqual(given, kept) {
				t.Fatalf("-keep wrote the Job %+v, not %+v", kept, given)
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
