package envoyload

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

const (
	madeHeldEvent   = "41"
	madeKilledRole  = "load-drive-killed-holder-role-1"
	madeUnheldRole  = "load-drive-unheld-role-1"
	madeDriveRole   = "load-role-0"
	madeHandbackRun = "load-drive-handback-1"
	madeOwnListener = "drive-listener"
)

// madeDrive makes one drive's record, and in its phase what the run stores of the same moments
// elsewhere: the messages, their receipts, the calls, the role claims and each program's output.
type madeDrive struct {
	*madeCase
	p        *PhaseRecord
	name     string
	begun    time.Time
	seq      *uint64
	messages *[]StoredMessage
	said     map[string]*bytes.Buffer
	from     map[string]int
	reads    []DriveRead
	evidence []EventEvidence
	reloads  []HarnessReload
	fields   jobj
	last     time.Time

	unfollowed *[]string // the subjects of the messages stored that no session follows
}

// madeBuild is what the build that a drive runs shows: the two failed requests, and whether it sends
// a mention ahead of its held event.
type madeBuild struct {
	requests     func(begun time.Time) []FailedRequest
	mentionFirst bool
}

func madeDrives(file string) *madeCase {
	return madeDrivesAt(file, madeBuild{requests: failedTestRequestsAt})
}

func madeDrivesAt(file string, build madeBuild) *madeCase {
	return madeDrivesFrom(madeFrom(file), build)
}

func madeDrivesFrom(c *madeCase, build madeBuild) *madeCase {
	p := &c.phases[0]
	// A drive can begin with the measured window, so the load's own messages are stored just before it.
	for i := range p.Frames {
		stored := p.RampEndAt.Add(time.Duration(i) * time.Microsecond)
		f, received := &p.Frames[i], stored.Add(time.Millisecond)
		f.StoredAt, f.ReceivedAt, f.AnsweredAt, f.ReceiptAt = stored, received, received, &received
	}
	// The stream has the load's own publish before anything that a drive stores.
	seq, messages, unfollowed, said := max(p.StoredMessages[len(p.StoredMessages)-1].StreamSeq, madeUnfollowedSeq), []StoredMessage{}, []string{}, map[string]*bytes.Buffer{}
	steps := map[string]func(d *madeDrive){
		"interest_registration":      (*madeDrive).registers,
		mentionDrive:                 func(d *madeDrive) { d.holdsMention(build.mentionFirst) },
		"role_holder_kill":           (*madeDrive).killsHolder,
		handbackDrive:                (*madeDrive).handsBack,
		"role_lane_refused_revoked":  (*madeDrive).refusesLane,
		failedRequestsDrive:          func(d *madeDrive) { d.failsRequests(build.requests(d.begun.Add(time.Second))) },
		"resend_in_process":          (*madeDrive).resends,
		"webhook_replay_in_process":  (*madeDrive).replaysWebhook,
		"undecodable_role_envelope":  (*madeDrive).sendsRoleFrame,
		"unreadable_role_frame_kept": (*madeDrive).keepsFrame,
	}
	for _, event := range slices.SortedFunc(slices.Values(c.run.Phases[0].Events), func(a, b ScheduledEvent) int { return cmp.Compare(a.At, b.At) }) {
		if make, known := steps[event.Name]; known {
			begun := p.StartedAt.Add(event.At)
			d := &madeDrive{madeCase: c, p: p, name: event.Name, begun: begun, last: begun, seq: &seq, messages: &messages, unfollowed: &unfollowed, said: said, from: map[string]int{}, evidence: []EventEvidence{}, fields: jobj{}}
			for instance, output := range said {
				d.from[instance] = bytes.Count(output.Bytes(), []byte("\n"))
			}
			make(d)
			d.end(event)
		}
	}
	for _, m := range messages {
		p.StoredMessages = append(p.StoredMessages, StoredMessage{StreamSeq: m.StreamSeq, Control: true})
	}
	p.count(len(p.Frames))
	for _, subject := range unfollowed {
		p.UnfollowedStored[madeFamilySubject(eventline.SubjectFamily(subject))]--
		p.UnfollowedStored[subject]++
	}
	p.StoredMessages = append(slices.DeleteFunc(p.StoredMessages, func(held StoredMessage) bool {
		return slices.ContainsFunc(messages, func(m StoredMessage) bool { return m.StreamSeq == held.StreamSeq })
	}), messages...)
	c.recountAs(p)
	for _, instance := range slices.Sorted(maps.Keys(said)) {
		c.writes(instance, said[instance].Bytes())
	}
	return c
}

func (c *madeCase) writes(instance string, data []byte) {
	i := slices.IndexFunc(c.record.ProcessOutput, func(o ProcessOutput) bool { return o.InstanceID == instance })
	object := *c.put("output/"+instance+"/stderr-0", data)
	stderr := &c.record.ProcessOutput[i].Streams[1]
	stderr.Bytes = int64(len(data))
	stderr.Parts = []OutputPart{{Length: stderr.Bytes, Object: object.Object, ObjectGeneration: object.ObjectGeneration, SHA256: object.SHA256}}
}

func (d *madeDrive) at(ms int) time.Time {
	at := d.begun.Add(time.Duration(ms) * time.Millisecond)
	if at.After(d.last) {
		d.last = at
	}
	return at
}

func (d *madeDrive) read(name string, ms int, value any) {
	d.reads = append(d.reads, DriveRead{Name: name, At: d.at(ms), Value: value})
	d.fields[name] = value
}

func (d *madeDrive) shows(kind string, ms int, detail any) {
	d.evidence = append(d.evidence, madeShown(kind, d.at(ms), detail))
}

func (d *madeDrive) reload(ms int) {
	d.reloads = append(d.reloads, HarnessReload{StartedAt: d.at(ms), EndedAt: d.at(ms + 400)})
}

func (d *madeDrive) end(event ScheduledEvent) {
	build := testHarnessCommit
	if starts := driveStarts[d.name]; len(starts) > 0 {
		own, _ := buildFor(d.run.Builds, starts[0], d.name)
		build = own.revision()
	}
	record := jobj{"phase": d.p.Name, "at_s": event.At.Seconds(), "started_at": d.begun, "ended_at": d.last.Add(time.Second), "params": nonNilMap(event.Params),
		"outcome": "made", "not_run_route": nil, "error": nil, "evidence": d.evidence, "build": build, "reads": d.reads}
	if len(d.reloads) > 0 {
		record["harness_reloads"] = d.reloads
	}
	maps.Copy(record, d.fields)
	d.drives[d.name] = []any{record}
	for _, program := range d.programs {
		if program["drive"] != d.name {
			continue
		}
		program["ended_at"] = d.last
		i := slices.IndexFunc(d.record.ProcessOutput, func(o ProcessOutput) bool { return o.InstanceID == program["instance_id"] })
		d.record.ProcessOutput[i].WaitResult.At = d.last
	}
}

// says writes a line of a program's log and reads it as a drive does, whose lines count from where it began.
func (d *madeDrive) says(instance string, text []byte) DriveLogLine {
	if d.said[instance] == nil {
		d.said[instance] = &bytes.Buffer{}
	}
	d.said[instance].Write(append(text, '\n'))
	line := parseDriveLogLine(bytes.Count(d.said[instance].Bytes(), []byte("\n"))-d.from[instance], string(text)).cut()
	line.Log = instance
	return line
}

func (d *madeDrive) logs(instance string, ms int, level, msg string, attrs map[string]string) DriveLogLine {
	record := map[string]string{"time": d.at(ms).Format(time.RFC3339Nano), "level": level, "msg": msg}
	maps.Copy(record, attrs)
	return d.says(instance, workloadRaw(record))
}

func (d *madeDrive) logged(ms int, lines ...DriveLogLine) DriveLogMatch {
	match := made(judgeDriveLog(d.name, lines))
	d.read("log", ms, match)
	return match
}

func (d *madeDrive) stores(m StoredMessage, ms int) StoredMessage {
	*d.seq++
	m.StreamSeq, m.StoredAt, m.Family, m.Control = *d.seq, d.at(ms), eventline.SubjectFamily(m.Subject), true
	m.Bytes = cmp.Or(m.Bytes, madeMessageBytes)
	if m.Role != "" {
		m.RecipientKind = RecipientRole
		if m.KeepUntil.IsZero() {
			m.KeepUntil = m.StoredAt.Add(roleholder.KeptRoleWindow)
		}
	}
	*d.messages = append(*d.messages, m)
	return m
}

// forwards stores a role message again for the role's next holder, which receives it.
func (d *madeDrive) forwards(m StoredMessage, session, listener string, ms int) DriveMessage {
	again := StoredMessage{Subject: contracts.LegacyAgentSubject(session), EventID: m.EventID, SenderSession: m.SenderSession, Role: m.Role, KeepUntil: m.KeepUntil}
	again = d.stores(again, ms)
	i := slices.IndexFunc(*d.messages, func(held StoredMessage) bool { return held.StreamSeq == m.StreamSeq })
	(*d.messages)[i].RoleForwards = &RoleFrameForward{SessionID: session, StreamSeq: again.StreamSeq, StoredAt: again.StoredAt}
	return d.receives(again, session, listener, ms+1)
}

func (d *madeDrive) receives(m StoredMessage, session, listener string, ms int) DriveMessage {
	frame := d.p.Frames[0]
	frame.SessionID, frame.ListenerInstance, frame.Subject, frame.StreamSeq, frame.EventID = session, listener, m.Subject, m.StreamSeq, m.EventID
	frame.StoredAt, frame.ReceivedAt, frame.AnsweredAt = m.StoredAt, d.at(ms), d.at(ms)
	frame.ReceiptAt = new(frame.AnsweredAt)
	frame.ReplyInbox = "_INBOX.made." + session
	frame.ReplySubject = frame.ReplyInbox + ".1"
	d.p.Frames = append(d.p.Frames, frame)
	return DriveMessage{EventID: m.EventID, Receiver: session, StreamSeq: m.StreamSeq, At: frame.ReceivedAt}
}

func (d *madeDrive) claims(session, listener string, ms int, role string) {
	r := d.registration(session, listener, d.at(ms), d.at(ms))
	r.Topics, r.ConsumerStart = []string{}, *d.seq+1
	for _, held := range d.p.Registrations {
		if held.SessionID == session {
			r.Topics, r.ConsumerStart = held.Topics, held.ConsumerStart
		}
	}
	r.Topics = append(slices.Clone(r.Topics), contracts.RoleTopicPrefix+role)
	d.p.Registrations = append(d.p.Registrations, r)
}

func (d *madeDrive) calls(kind, status string, sent, answered int, edit func(a *workloadAnswer)) workloadAnswer {
	answer := d.answer(d.p, kind, uint64(2000+len(d.record.EventParts)), d.at(sent))
	answer.At, answer.MS, answer.Status, answer.Control = d.at(answered), float64(answered-sent), status, true
	edit(&answer)
	d.p.RequestAnswers.Parts, d.p.RequestAnswers.Count = append(d.p.RequestAnswers.Parts, d.part(workloadEventLine{answer.At, "request_answer", answer})), d.p.RequestAnswers.Count+1
	return answer
}

// starts adds a program that the drive starts for itself.
func (d *madeDrive) starts(program, instance string) {
	build, _ := buildFor(d.run.Builds, program, d.name)
	pid := 100 + len(d.programs)
	d.programs = append(d.programs, map[string]any{"program": program, "drive": d.name, "mode": nil, "measured": false, "instance_id": instance, "machine_id": instance, "edge": false, "address": "127.0.0.1:1",
		"inbox_prefix": "_INBOX", "nats_user": instance, "account": AccountENVOY, "connection_names": driveClientNames(program, d.name, instance, build), "pid": pid, "started_at": d.begun,
		"build": program, "r7_process_id": nil})
	exit := 0
	stream := func(name string) OutputStream {
		return OutputStream{Stream: name, Parts: []OutputPart{}, EOF: true, Flushed: true, Errors: []StreamError{}}
	}
	d.record.ProcessOutput = append(d.record.ProcessOutput, ProcessOutput{Program: program, InstanceID: instance, PID: &pid, StartedAt: d.begun, Streams: []OutputStream{stream("stdout"), stream("stderr")},
		WaitResult: &WaitResult{ExitCode: &exit}})
}

func (d *madeDrive) registers() {
	params := d.eventParams()
	topics := made(interestTopics(made(eventCount(params, "topics", 302)), made(eventCount(params, "total_bytes", 1048000))))
	record := recordOfTopics(topics)
	record.RecordBytes, record.Generation, record.Chunks = record.TopicsBytes+300, "G", 2
	keys := func(generation string) []string {
		return slices.Sorted(slices.Values(append(kvchunk.Layout{Generation: generation, Chunks: 2}.Keys(), driveInterestSession)))
	}
	d.read("interest_keys_after_register", 20, keys("G"))
	d.read("interest_record", 30, record)
	d.read("interest_keys_after_heartbeat", 50, keys("H"))
	d.read("claim_revisions", 60, map[string]uint64{"before_heartbeat": 4, "after_heartbeat": 5})
	d.read("second_listener", 70, InterestCopyRead{Listener: "machine-1-a", Topics: len(topics)})
	d.read("answers", 90, []DriveAnswer{
		{Request: "register", Subject: subscribeRoute, Status: http.StatusOK, SentAt: d.at(0), At: d.at(10)},
		{Request: "heartbeat", Subject: subscribeRoute, Status: http.StatusOK, SentAt: d.at(40), At: d.at(45)},
		{Request: "remove_interest", Subject: unsubscribeRoute, Status: http.StatusOK, SentAt: d.at(75), At: d.at(80)},
	})
	d.read("interest_keys_after_deregister", 100, []string{})
	d.read(interestRowRead, 105, InterestRowRead{})
	d.logged(120, d.logs("machine-0-a", 110, "INFO", "reaper cycle", map[string]string{reaperChunksAttr: "4"}))
}

func (d *madeDrive) eventParams() map[string]any {
	events := d.run.Run.Phases[0].Events
	return events[slices.IndexFunc(events, func(e PhaseEvent) bool { return e.Event == d.name })].Params
}

func (d *madeDrive) holdsMention(mentionFirst bool) {
	session, ownListener := madeSession(0), false
	var programs []DriveProgram
	for _, name := range driveStarts[mentionDrive] {
		build, _ := buildFor(d.run.Builds, name, mentionDrive)
		instance := map[string]string{programDispatch: "dispatch-a", programListener: "machine-0-a"}[name]
		if build.Drive != "" {
			instance = "own-" + name
			d.starts(name, instance)
			ownListener = ownListener || name == programListener
		}
		programs = append(programs, DriveProgram{Program: name, InstanceID: instance, Build: build.revision(), Own: build.Drive != ""})
	}
	own := slices.ContainsFunc(programs, func(p DriveProgram) bool { return p.Own })
	if own {
		d.reload(500)
	}
	d.reload(1500)
	d.reload(79_000)
	refusal := func(ms int) DriveLogLine {
		subject := contracts.LegacyAgentSubject(session)
		return d.logs(programs[0].InstanceID, ms, "ERROR", outboxPublishFailed, map[string]string{"event_id": madeHeldEvent, "error": `publish route "session:` + session + `": ` + failedTestDenial(subject)})
	}
	lines := []DriveLogLine{refusal(2000), refusal(64_000)}
	receive := func(event, path string, ms int) DriveMessage {
		received := d.receives(d.stores(StoredMessage{Subject: contracts.LegacyAgentSubject(session), EventID: event}, ms-10), session, "machine-0-a", ms)
		if ownListener {
			frame := &d.p.Frames[len(d.p.Frames)-1]
			frame.ReplyInbox, frame.ReplySubject = "_INBOX.made", "_INBOX.made.1"
		}
		received.Path = path
		return received
	}
	var mention DriveMessage
	if mentionFirst {
		mention = receive("m1", mentionSend, 4000)
	}
	event := receive("dispatch-"+madeHeldEvent, eventCopy, 120_000)
	if !mentionFirst {
		mention = receive("m1", mentionSend, 121_000)
	}
	comment := func(n int) string { return fmt.Sprintf("comment 00000000-0000-0000-0000-%012d", n) }
	d.read("programs", 121_010, programs)
	order := []HeldMentionMoment{
		{heldEventStored, d.at(1000), comment(1)}, {heldDeliveryRefused, d.at(2000), refusedDetail(lines[0])}, {heldMentionStored, d.at(3000), comment(2)},
		{heldMentionWaiting, d.at(78_000), "delivery " + dispatchDeliveryPending}, {heldDeliveryReleased, d.at(79_500), heldReleasedDetail},
		{heldEventReceived, event.At, event.EventID}, {heldMentionReceived, mention.At, mention.EventID},
	}
	if mentionFirst {
		order = slices.DeleteFunc(order, func(m HeldMentionMoment) bool { return m.Step == heldMentionWaiting })
	}
	d.read("order", 121_020, order)
	d.read("held_delivery", 121_030, []DriveMessage{event})
	d.read("stored_mention", 121_040, []DriveMessage{mention})
	d.logged(121_050, lines...)
	if own {
		d.reload(121_060)
	}
}

func (d *madeDrive) killsHolder() {
	former, next := killedHolderSessions(1)
	d.claims(former, "machine-0-a", 1, madeKilledRole)
	owed := d.stores(StoredMessage{Subject: contracts.LegacyAgentSubject(former), EventID: "e1", Role: madeKilledRole}, 2)
	d.stores(StoredMessage{Subject: bus.KeptRoleSubject(madeKilledRole), EventID: owed.EventID, Role: madeKilledRole, KeepUntil: owed.KeepUntil, CopyOf: owed.StreamSeq}, 3)
	d.claims(next, "machine-1-a", 4, madeKilledRole)
	received := d.forwards(owed, next, "machine-1-a", 5)
	d.calls("send_role", strconv.Itoa(http.StatusAccepted), 7, 9, func(a *workloadAnswer) {
		a.Topic, a.SourceSession = new(contracts.RoleTopicPrefix+madeUnheldRole), madeSession(3)
	})
	kept := d.stores(StoredMessage{Subject: bus.KeptRoleSubject(madeUnheldRole), EventID: "k1", Role: madeUnheldRole, SenderSession: madeSession(3)}, 8)
	d.claims(next, "machine-1-a", 10, madeUnheldRole)
	forwarded := d.forwards(kept, next, "machine-1-a", 12)
	line := d.logs("machine-0-a", 14, "INFO", takeoverCopyLine, map[string]string{"role": madeKilledRole, "previous_session_id": former, "copied": "1"})
	d.read("deliveries_to_next_holder", 20, RoleHolderKillReads{Role: madeKilledRole, FormerHolder: former, NextHolder: next, Owed: []string{owed.EventID}, Received: []DriveMessage{received}})
	d.read("kept_role_message", 21, KeptRoleMessage{Role: madeUnheldRole, EventID: kept.EventID, SentAt: d.at(7), NextHolder: next, ClaimedAt: d.at(11),
		Stored: []RoleMessageStore{{StreamSeq: kept.StreamSeq, Subject: kept.Subject, At: kept.StoredAt}}, Received: []DriveMessage{forwarded}})
	d.logged(22, line)
}

func (d *madeDrive) handsBack() {
	holder, standby := HandbackConsumer{"_INBOX.A", "holder", d.at(2000)}, HandbackConsumer{"_INBOX.B", "standby", d.at(12_000)}
	d.starts(programDispatch, madeHandbackRun+"-"+handbackHolder)
	d.starts(programDispatch, madeHandbackRun+"-"+handbackStandby)
	d.reload(0)
	deliveries, naks := []DriveMessage{}, uint64(0)
	waiting := handbackIDs(madeHandbackRun)[handbackAcks+2:]
	for i, id := range handbackIDs(madeHandbackRun) {
		*d.seq++
		seq := *d.seq
		d.calls("publish", answerPubAck, 3000+10*i, 3001+10*i, func(a *workloadAnswer) {
			a.Transport, a.Subject, a.StreamSeq = answerJetStream, new(handbackSubject+id+handbackSubjectEnd), &seq
			*d.unfollowed = append(*d.unfollowed, *a.Subject)
		})
		delivery := DriveMessage{EventID: id, Receiver: holder.Receiver, StreamSeq: seq, Consumer: holder.Consumer, Count: 1, At: d.at(3002 + 10*i)}
		if deliveries = append(deliveries, delivery); slices.Contains(waiting, id) {
			naks += uint64(len(handbackNAK(delivery, i+1)))
		}
	}
	for i, delivery := range slices.Clone(deliveries[handbackAcks+2:]) {
		delivery.Receiver, delivery.Consumer, delivery.At = standby.Receiver, standby.Consumer, d.at(12_010+i)
		deliveries = append(deliveries, delivery)
	}
	proxy, acknowledged, read, seen := "stalling", uint64(1800), uint64(0), 0
	if knob, set := d.run.Run.Knobs["handback_proxy"].(string); set && knob != proxy {
		proxy, acknowledged, read, seen = knob, 0, naks, handbackWaiting
	}
	d.shows("handback_proxy", 9000, map[string]any{"proxy": proxy, "client": "127.0.0.1:50000", "bytes_read_after_stall": read, "naks_read_after_stall": seen, "nak_bytes": naks})
	d.shows("hold_lost", 9001, map[string]any{"after_stall_ms": 282, "window_ms": handbackWindow.Milliseconds()})
	severed := d.logs(madeHandbackRun+"-"+handbackHolder, 9100, "WARN", handbackSevered, map[string]string{"name": "delivery-jobs"})
	severed.Log = ""
	d.fields["handback_proxy"], d.fields["bytes_held_in_client_send_queue"] = proxy, seen == 0
	d.read("handed_back", 14_000, waiting)
	d.read("durable_created", 14_001, []HandbackConsumer{holder, standby})
	d.read("deliveries", 14_002, deliveries)
	d.read("naks", 14_003, []DriveMessage{})
	d.read("severed_lines", 14_004, []DriveLogLine{severed})
	d.read("client_send_queue", 14_005, []HandbackSocket{
		{handbackAcknowledged, d.at(8000), true, tcpEstablished, acknowledged}, {handbackHandedBack, d.at(8900), true, tcpEstablished, acknowledged + naks - read}, {handbackTakenOver, d.at(12_500), false, 0, 0},
	})
}

func (d *madeDrive) lane(msg, text string, ms int) DriveLogLine {
	return d.logs("machine-0-a", ms, map[string]string{asyncErrorLine: "ERROR", probeFailedLine: "WARN", recoveredLine: "INFO"}[msg], msg, map[string]string{"error": text})
}

func (d *madeDrive) refusesLane() {
	var changes []RoleLaneChange
	for _, change := range []struct {
		name string
		ms   int
	}{{laneGrantRevoked, 10_000}, {laneGrantRestored, 20_000}, {laneGrantRefused, 50_000}, {laneGrantRestored, 110_000}} {
		changes = append(changes, RoleLaneChange{change.name, d.at(change.ms)})
		d.reload(change.ms + 1)
	}
	log := made(judgeDriveLog(d.name, []DriveLogLine{
		d.lane(asyncErrorLine, laneRevokedText, 11_000), d.lane(probeFailedLine, roleLaneInactive, 15_000), d.lane(recoveredLine, "", 45_000),
		d.lane(asyncErrorLine, laneRevokedText, 51_000), d.lane(asyncErrorLine, laneRefusedText, 79_000),
		d.lane(probeFailedLine, roleLaneInactive, 80_000), d.lane(probeFailedLine, roleLaneInactive, 109_000), d.lane(recoveredLine, "", 139_000),
	}))
	d.read("grant_changes", 140_000, changes)
	for i, read := range []string{laneRevokedRead, laneRefusedRead, laneProbeRead, laneRebindRead} {
		d.read(read, 140_001+i, log.Lines[read])
	}
	d.read("log", 140_010, log)
}

func (d *madeDrive) failsRequests(requests []FailedRequest) {
	d.starts(programListener, madeOwnListener)
	d.reload(0)
	for _, request := range requests {
		if line := request.LogLine; line != nil {
			record := maps.Clone(line.Attrs)
			record["level"], record["msg"] = line.Level, line.Msg
			d.says(madeOwnListener, workloadRaw(record))
		}
	}
	d.reload(15_000)
	d.shows(failedRequestsEvidence, 16_000, map[string]any{"tries": 1, "discarded": []string{}})
	d.read("requests", 16_001, requests)
}

func (d *madeDrive) resends() {
	mark := "load-drive-envoyload-control-resend-00000001"
	publishes := resendPublishes(mark)
	first, again := []DriveAnswer{}, []DriveAnswer{}
	for i := range publishes {
		p := &publishes[i]
		p.Server, p.MessageID, p.Refusal = jobServers[0], fmt.Sprintf("envoy.caller.publish.%s-%d:%s", mark, i, p.Subject), duplicateInProcessText
		p.SeenAt, p.RefusedAt = d.at(100), d.at(301)
		stored := d.stores(StoredMessage{Subject: p.Subject, EventID: fmt.Sprintf("r%d", i+1)}, 90+i)
		answer := DriveAnswer{Request: p.Request, Subject: p.Subject, Status: http.StatusOK, EventID: stored.EventID, Stored: true, SentAt: d.at(0), At: d.at(600)}
		if i > 0 {
			answer.Status, answer.EventID, answer.Code, answer.RetryAfter = http.StatusServiceUnavailable, "", listenerwire.CodeMaybeStored, "1"
		}
		first = append(first, answer)
		answer.Request, answer.SentAt, answer.At, answer.Duplicate = p.Request+driveResendSuffix, d.at(300), d.at(700), i == 0
		again = append(again, answer)
	}
	for _, answer := range slices.Concat(first, again) {
		sent := int(answer.SentAt.Sub(d.begun).Milliseconds())
		d.calls("publish", strconv.Itoa(answer.Status), sent, int(answer.At.Sub(d.begun).Milliseconds()), func(a *workloadAnswer) { a.Topic = &answer.Subject })
	}
	d.read("answers", 710, slices.Concat(first, again))
	d.read("in_process", 711, publishes)
}

func (d *madeDrive) replaysWebhook() {
	webhook := func(status int, sent, answered int) DriveAnswer {
		d.calls("webhook", strconv.Itoa(status), sent, answered, func(a *workloadAnswer) { a.Control, a.Route = false, new("/webhook/github") })
		return DriveAnswer{Subject: "/webhook/github", Status: status, SentAt: d.at(sent), At: d.at(answered)}
	}
	exception := d.stores(StoredMessage{Subject: bus.ExceptionTopicPrefix + "notifications.team.load-drive-exception", EventID: "x1"}, 1)
	first, replay := webhook(http.StatusOK, 10, 610), webhook(http.StatusServiceUnavailable, 300, 301)
	first.Request, replay.Request = "webhook_delivery", "webhook_replay"
	d.p.Answers.Webhook = AnswerSummary{LatencySummary: latencySummary([]float64{1, 600, 1}), ByStatus: map[string]int{"200": 2, "503": 1}}
	line := d.says("machine-0-a", []byte(d.at(301).Format("2006/01/02 15:04:05")+` github publish in process: a publish under the same message id is still in process: nats: duplicate message id is in process delivery="load-drive-webhook-1" event="push" topic=notifications.github.example.load.push.branch.main`))
	d.read("answers", 700, []DriveAnswer{first, replay, {Request: "delivery_exception", Subject: exception.Subject, Stored: true, At: d.at(2)}})
	d.read("in_process_lines", 701, []DriveLogLine{line})
	d.logged(702, line)
}

func (d *madeDrive) sendsRoleFrame() {
	d.claims(madeSession(2), "machine-0-a", 1, madeDriveRole)
	frame := d.stores(StoredMessage{Subject: contracts.LegacyAgentSubject(madeSession(0)), Role: madeDriveRole}, 10)
	id := d.at(9).UnixNano()
	kept := d.stores(StoredMessage{Subject: bus.KeptRoleSubject(madeDriveRole), Role: madeDriveRole, KeepUntil: frame.KeepUntil, CopyOf: frame.StreamSeq}, 11)
	received := d.forwards(frame, madeSession(2), "machine-0-a", 12)
	received.EventID, received.Path = driveFrameMark(id), copyForwarded
	line := d.logs("machine-0-a", 13, "INFO", sessionRelayCopyLine+": another session holds the role, or none does", map[string]string{"role": madeDriveRole, "stream_seq": strconv.FormatUint(frame.StreamSeq, 10)})
	d.shows("publish", 20, map[string]any{"subject": frame.Subject, "event_id": id, "stream_seq": frame.StreamSeq, "bytes": frame.Bytes})
	d.read("stored_frames", 21, RoleFrameStores{Original: frame.StreamSeq, Kept: []uint64{kept.StreamSeq}, Forwarded: []uint64{received.StreamSeq}})
	d.read("session_copies", 22, []DriveMessage{})
	d.read("kept_lane_copy", 23, []DriveMessage{received})
	d.logged(24, line)
}

func (d *madeDrive) keepsFrame() {
	frame := d.stores(StoredMessage{Subject: bus.KeptRoleSubject(madeDriveRole), Role: madeDriveRole, Bytes: 557_204, Unreadable: true}, 10)
	line := d.logs("machine-1-a", 20, "ERROR", keptUndecodableLine, map[string]string{"role": madeDriveRole, "sequence": strconv.FormatUint(frame.StreamSeq, 10), "error": "the message's role cannot be read: its topic is a JSON array, not a string"})
	d.shows("publish", 11, map[string]any{"subject": frame.Subject, "event_id": driveFrameMark(d.at(9).UnixNano()), "stream_seq": frame.StreamSeq, "bytes": frame.Bytes})
	d.read("kept_lane_error_line", 30, []DriveLogLine{line})
	d.logged(31, line)
}

// driveTime is a moment of a made drive, which began at its place in the run file's schedule.
func driveTime(m jobj, drive string, after time.Duration) string {
	return madeJSON[time.Time](driveRecord(m, drive)["started_at"]).Add(after).Format(time.RFC3339Nano)
}
