package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/harnessdrop"
)

// phaseRows are the rows of a phase's own lists as the driver writes them, for the copies that the
// phase's events keep of them.
type phaseRows struct {
	registrations, frames []phaseRow
	stored                map[uint64]json.RawMessage
	sent                  []StoredMessage
	receipts              []FrameTranscript
	err                   error
}

type phaseRow struct {
	session string
	// done is when the row was complete.
	done time.Time
	seq  uint64
	// moved is when an accepted registration was sent, zero for another row.
	moved time.Time
	raw   json.RawMessage
}

func (p jvPhase) rowsAsWritten() *phaseRows {
	registrations, frames, err := p.transcripts()
	rows := &phaseRows{stored: map[uint64]json.RawMessage{}, sent: p.StoredMessages, receipts: frames, err: err}
	for _, r := range registrations {
		row := phaseRow{session: r.SessionID, done: r.At, raw: workloadRaw(r)}
		if r.Status == http.StatusOK {
			row.moved = r.SentAt
		}
		rows.registrations = append(rows.registrations, row)
	}
	for _, f := range frames {
		rows.frames = append(rows.frames, phaseRow{session: f.SessionID, done: later(later(f.ReceivedAt, f.AnsweredAt), deref(f.ReceiptAt)), seq: f.StreamSeq, raw: workloadRaw(f)})
	}
	for _, m := range p.StoredMessages {
		rows.stored[m.StreamSeq] = workloadRaw(m)
	}
	return rows
}

// eventKinds are the kinds of evidence that each maker writes, in its order. A maker writes the
// kinds of eachSession once for each of its sessions.
var (
	eventKinds = map[string][]string{
		"reconnect_all":     {"messages_waiting"},
		"slow_recipients":   {"messages_stored", "slow_receipts"},
		"absent_recipients": {"messages_stored"},
		"kill_delivering_replica": {"messages_waiting", "moved_registration_transcripts", "post_move_stored", "post_move_recipient_transcripts",
			"process_wait"},
		"rolling_restart": {"replacement_start", "v1_ready", "moved_registration_transcripts", "post_move_stored", "post_move_recipient_transcripts",
			"process_wait", "stored_after_old_process_ended"},
		"kill_nats_server":  {"nats_kill", "nats_down", "nats_start", "nats_back", "stream_publish_accepted"},
		"revoke_credential": {"sent_on_paths", "refused_on_paths"},
	}
	revocationKinds = []string{"admitted_before", "credential_revoked", "admitted_after"}
	transcriptKinds = []string{"registration_transcripts", "recipient_transcripts"}
)

// eventCopies holds the evidence of one event to the other places of the run that show it again.
type eventCopies struct {
	issueList
	v     *judgeView
	name  string
	index int
	at    string
	event jvEvent
	rows  *phaseRows
	own   []sentRequest
	sent  []PathMessage
}

func (in *JudgeInput) eventCopyIssues(ctx context.Context, v *judgeView) []string {
	issues := v.explainedIssues(in.eventRows(ctx).failed)
	rows, calls := map[string]*phaseRows{}, map[string][]sentRequest{}
	for _, maker := range sideAEvents {
		if _, copies := eventKinds[maker.name]; !copies {
			continue
		}
		for i, event := range v.events[maker.name] {
			c := &eventCopies{v: v, name: maker.name, index: i, at: fmt.Sprintf("%s[%d]", maker.name, i), event: event}
			at := slices.IndexFunc(v.phases, func(p jvPhase) bool { return p.Name == deref(event.Phase) && deref(p.Step) == deref(event.Step) })
			if at < 0 || event.EndedAt == nil {
				issues = append(issues, c.at+" names no phase of the record, or no end")
				continue
			}
			p := v.phases[at]
			key := stepKey(p.Name, deref(p.Step))
			if rows[key] == nil {
				rows[key] = cached(in.cache, "phase rows", slices.Concat(p.StoredRows, p.Registrations, p.Frames), p.rowsAsWritten)
				calls[key] = in.phaseAnswers(ctx, p).own
			}
			if c.rows, c.own = rows[key], calls[key]; c.rows.err != nil {
				issues = append(issues, fmt.Sprintf("the lists of phase %s do not read: %v", p.Name, c.rows.err))
				continue
			}
			c.read()
			issues = append(issues, c.issueList...)
		}
	}
	return issues
}

func (c *eventCopies) read() {
	c.fields()
	if !c.inOrder() {
		return
	}
	c.stored()
	c.transcripts()
	switch c.name {
	case "slow_recipients":
		c.slowReceipts()
	case "revoke_credential":
		c.revocations()
	case "kill_nats_server":
		c.serverKill()
	case "kill_delivering_replica", "rolling_restart":
		c.replicaMove()
	}
}

// inOrder holds the evidence to the kinds that the event's maker writes, each at its time.
func (c *eventCopies) inOrder() bool {
	if c.event.Outcome == "made" && c.event.Error != nil {
		c.addf("%s is made, and holds the error %q", c.at, *c.event.Error)
	}
	want := slices.Concat(eventKinds[c.name], transcriptKinds)
	if c.name == "revoke_credential" {
		want = slices.Concat(slices.Repeat(revocationKinds, len(c.revoked())), want)
	}
	var kinds []string
	last := c.event.StartedAt
	for _, e := range c.event.Evidence {
		if e.Object != nil {
			c.addf("%s names the object %q of its evidence %s, and it stores none", c.at, *e.Object, e.Kind)
		}
		if e.At.Before(last) || e.At.After(*c.event.EndedAt) {
			c.addf("%s has the evidence %s at %s, out of its order", c.at, e.Kind, e.At.Format(time.RFC3339Nano))
		}
		last = e.At
		kinds = append(kinds, e.Kind)
	}
	if !slices.Equal(kinds, want) {
		c.addf("%s holds the evidence %v, and its maker writes %v", c.at, kinds, want)
		return false
	}
	return true
}

func (c *eventCopies) revoked() []R3RevokedSession {
	var sessions []R3RevokedSession
	if c.name == "revoke_credential" {
		_ = json.Unmarshal(c.event.Sessions, &sessions)
	}
	return sessions
}

// sentRow is a row of what an event stored, whose message stays as the record holds it.
type sentRow struct {
	SessionID string
	Path      string `json:",omitempty"`
	Stored    json.RawMessage
}

// stored holds each message that the event says it stored to the phase's own row of it, and all of
// them to the messages for control that the stream stored during the event.
func (c *eventCopies) stored() {
	held := map[uint64]bool{}
	for _, kind := range ownMessageKinds {
		var rows []sentRow
		if !slices.Contains(eventKinds[c.name], kind) || !c.reads(kind, &rows) {
			continue
		}
		from := len(c.sent)
		for i, row := range rows {
			var message StoredMessage
			if err := json.Unmarshal(row.Stored, &message); err != nil || !bytes.Equal(row.Stored, c.rows.stored[message.StreamSeq]) {
				c.addf("%s's %s holds the message %.300s, and its phase %.300s", c.at, kind, row.Stored, c.rows.stored[message.StreamSeq])
				continue
			}
			path := ""
			if kind == "sent_on_paths" {
				switch agent := message.Subject == contracts.LegacyAgentSubject(row.SessionID); {
				case agent && message.RecipientKind == RecipientRole:
					path = pathRole
				case agent:
					path = pathDirect
				default:
					path = pathTopic
				}
			}
			if held[message.StreamSeq] || path != row.Path || !strings.HasSuffix(message.Subject, "."+row.SessionID) {
				c.addf("%s's %s holds message %d on %s as one of session %s by the path %q, or holds it twice", c.at, kind, message.StreamSeq, message.Subject, row.SessionID, row.Path)
			}
			held[message.StreamSeq] = true
			c.sent = append(c.sent, PathMessage{SessionID: row.SessionID, Path: row.Path, Stored: message})
			if i > 0 && len(c.sent) > from+1 {
				before := c.sent[len(c.sent)-2]
				// A message for each session at once is listed by session, and others as they were stored.
				if kind == "messages_waiting" && before.SessionID >= row.SessionID || kind != "messages_waiting" && before.Stored.StreamSeq >= message.StreamSeq {
					c.addf("%s's %s holds message %d of session %s out of its order", c.at, kind, message.StreamSeq, row.SessionID)
				}
			}
		}
	}
	if !slices.ContainsFunc(ownMessageKinds, func(kind string) bool { return slices.Contains(eventKinds[c.name], kind) }) {
		return
	}
	left := 0
	for _, m := range c.rows.sent {
		if m.Control && !m.controlWake() && !held[m.StreamSeq] && !m.StoredAt.Before(c.event.StartedAt) && !m.StoredAt.After(*c.event.EndedAt) {
			left++
		}
	}
	if left > 0 {
		c.addf("%s leaves out %d messages that the stream stored for it", c.at, left)
	}
}

func (c *eventCopies) reads(kind string, out any) bool {
	i := slices.IndexFunc(c.event.Evidence, func(e EventEvidence) bool { return e.Kind == kind })
	decoder := json.NewDecoder(strings.NewReader(c.event.Evidence[i].Detail))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		c.addf("%s's %s does not read: %v", c.at, kind, err)
		return false
	}
	return true
}

// transcripts holds each copy of the phase's registrations and receipts to the phase's own rows of
// the event's sessions, in their order and from the first on. A copy goes on at least until the last
// row that came before the event, and until the last one on which the event's numbers rest.
func (c *eventCopies) transcripts() {
	sessions, since := map[string]bool{}, (*time.Time)(nil)
	all := c.name == "reconnect_all"
	if c.name != "rolling_restart" && c.name != "kill_delivering_replica" {
		for _, message := range c.sent {
			sessions[message.SessionID] = true
		}
	}
	switch c.name {
	case "revoke_credential":
		for _, session := range c.revoked() {
			sessions[session.SessionID] = true
		}
	case "reconnect_all":
		since = c.event.ReconnectAt
	case "rolling_restart":
		since = c.event.SigtermAt
	case "kill_delivering_replica":
		since = c.event.KilledAt
	}
	if c.name == "rolling_restart" || c.name == "kill_delivering_replica" {
		var moved []struct{ SessionID string }
		if err := c.event.Evidence.read("registration_transcripts", &moved); err != nil {
			c.addf("%s's registrations do not read: %v", c.at, err)
			return
		}
		for _, r := range moved {
			sessions[r.SessionID] = true
		}
		if len(sessions) != c.event.MovedSessions {
			c.addf("%s moved %d sessions, and its registrations are of %d", c.at, c.event.MovedSessions, len(sessions))
		}
	}
	longest := map[bool]int{}
	sentBefore := map[faultDeliveryKey]bool{}
	for _, e := range c.event.Evidence {
		registers := strings.HasSuffix(e.Kind, "registration_transcripts")
		if !registers && !strings.HasSuffix(e.Kind, "recipient_transcripts") {
			var rows []PathMessage
			if slices.Contains(ownMessageKinds, e.Kind) && json.Unmarshal([]byte(e.Detail), &rows) == nil {
				for _, row := range rows {
					sentBefore[faultDeliveryKey{row.SessionID, row.Stored.StreamSeq}] = true
				}
			}
			continue
		}
		var copies []json.RawMessage
		if err := json.Unmarshal([]byte(e.Detail), &copies); err != nil {
			c.addf("%s's %s does not read: %v", c.at, e.Kind, err)
			continue
		}
		rows := c.rows.frames
		if registers {
			rows = c.rows.registrations
		}
		n, rest, seen := 0, 0, map[string]bool{}
		for _, row := range rows {
			if !all && !sessions[row.session] {
				continue
			}
			rests := row.done.Before(c.event.StartedAt)
			switch {
			case registers && since != nil && sessions[row.session] && !row.moved.IsZero() && !row.moved.Before(*since) && !seen[row.session]:
				seen[row.session], rests = true, rests || !row.done.After(*c.event.EndedAt)
			case !registers && sentBefore[faultDeliveryKey{row.session, row.seq}]:
				rests = rests || !row.done.After(*c.event.EndedAt)
			}
			if n >= len(copies) {
				if rests {
					rest++
				}
				continue
			}
			if !bytes.Equal(copies[n], row.raw) {
				c.addf("%s's %s holds %.300s as row %d, and its phase %.300s", c.at, e.Kind, copies[n], n, row.raw)
				n = len(copies)
				break
			}
			n++
		}
		if n < len(copies) {
			c.addf("%s's %s holds %d rows, and its phase %d of its sessions", c.at, e.Kind, len(copies), n)
		}
		if rest > 0 || len(copies) < longest[registers] {
			c.addf("%s's %s ends after %d rows, before %d on which the event rests, or before its earlier copy of %d", c.at, e.Kind, len(copies), rest, longest[registers])
		}
		longest[registers] = max(longest[registers], len(copies))
	}
}

func (c *eventCopies) same(kind string, got, want any) {
	if !reflect.DeepEqual(got, want) {
		c.addf("%s's %s is %.300s, and the run shows %.300s", c.at, kind, workloadRaw(got), workloadRaw(want))
	}
}

func (c *eventCopies) slowReceipts() {
	var receipts []SlowReceipt
	if !c.reads("slow_receipts", &receipts) {
		return
	}
	stored := make([]MovedMessage, len(c.sent))
	for i, message := range c.sent {
		stored[i] = MovedMessage{SessionID: message.SessionID, Stored: message.Stored}
	}
	want, _ := slowReceipts(stored, c.rows.receipts)
	c.same("slow_receipts", receipts, want)
	_, quick := slowWaits(receipts, SlowRecipientInterval)
	c.same("receipt_interval_s", c.event.ReceiptIntervalS, new(SlowRecipientInterval.Seconds()))
	c.same("not_slowed", c.event.NotSlowed, new(len(quick)))
}

// fields holds what the event says of itself to its run file, and to what it did.
func (c *eventCopies) fields() {
	if plan, scheduled := c.v.planOf(c.name, c.index); scheduled {
		// A run file's numbers are integers where a record's are not.
		if got, want := workloadRaw(nonNilMap(c.event.Params)), workloadRaw(nonNilMap(plan.event.Params)); !bytes.Equal(got, want) {
			c.addf("%s's params are %s, and its run file's %s", c.at, got, want)
		}
		if _, shared := plan.event.Params["share"]; shared {
			share, _ := eventNumber(plan.event.Params, "share", 0)
			c.same("share", c.event.Share, &share)
		}
	}
	if c.event.NotRunRoute != nil {
		c.addf("%s was made, and names the route %q that kept it from being made", c.at, *c.event.NotRunRoute)
	}
	switch c.name {
	case "absent_recipients":
		c.same("received_anyway", c.event.ReceivedAnyway, new(0))
	case "reconnect_all":
		if closed := deref(c.event.AllClosedAt); closed.Before(c.event.StartedAt) || closed.After(deref(c.event.ReconnectAt)) {
			c.addf("%s began at %s and reconnected at %s, and closed its last connection at %s", c.at, c.event.StartedAt, deref(c.event.ReconnectAt), closed)
		}
	case "revoke_credential":
		c.reloads()
	}
}

// reloads holds each reload of the servers' authorization to the revocation that it made.
func (c *eventCopies) reloads() {
	sessions := c.revoked()
	if len(c.event.Reloads) != len(sessions) {
		c.addf("%s reloaded the servers' authorization %d times for its %d sessions", c.at, len(c.event.Reloads), len(sessions))
		return
	}
	from := c.event.StartedAt
	for i, reload := range c.event.Reloads {
		if revoked := sessions[i].RevokedAt; reload.StartedAt.Before(from) || reload.EndedAt.Before(reload.StartedAt) || reload.EndedAt.After(revoked) || revoked.Sub(reload.EndedAt) > revokeResolution {
			c.addf("%s revoked session %s at %s, and its reload ran from %s to %s", c.at, sessions[i].SessionID, revoked, reload.StartedAt, reload.EndedAt)
		}
		from = reload.EndedAt
	}
}

// explainedIssues holds the errors of the load that the events of one name explain to the stored
// calls that name it.
func (v *judgeView) explainedIssues(all []LoadError) []string {
	var issues issueList
	for _, maker := range sideAEvents {
		if len(v.events[maker.name]) == 0 {
			continue
		}
		away, handOver := refusedCounts{}, refusedCounts{}
		for _, failed := range all {
			if deref(failed.Event) == maker.name {
				map[bool]refusedCounts{false: away, true: handOver}[failed.HandOver].add(failed)
			}
		}
		heldAway, heldHandOver := refusedCounts{}, refusedCounts{}
		for _, event := range v.events[maker.name] {
			heldAway.sum(event.LoadErrors)
			heldHandOver.sum(event.HandOverErrors)
		}
		if !reflect.DeepEqual(heldAway, away) || !reflect.DeepEqual(heldHandOver, handOver) {
			issues.addf("%s explains the errors %s and, of a hand-over, %s, and the stored calls that name it are %s and %s", maker.name, workloadRaw(heldAway), workloadRaw(heldHandOver), workloadRaw(away), workloadRaw(handOver))
		}
	}
	return issues
}

// revocations holds what each server admitted, the revocation and the sends that were refused, of
// each session in turn.
func (c *eventCopies) revocations() {
	sessions, refused := c.revoked(), map[string]int{}
	servers := make([]string, 0, len(jobServers))
	if c.v.cluster != nil {
		for _, server := range c.v.cluster.Servers {
			servers = append(servers, server.Name)
		}
	}
	for i, session := range sessions {
		shown := c.event.Evidence[i*len(revocationKinds):][:len(revocationKinds)]
		for j, want := range []any{map[string]any{"session_id": session.SessionID, "servers": servers}, nil, map[string]any{"session_id": session.SessionID, "servers": []string{}}} {
			if want != nil && shown[j].Detail != string(workloadRaw(want)) || want == nil && shown[j].Detail != session.SessionID {
				c.addf("%s's %s of session %s reads %.300s", c.at, shown[j].Kind, session.SessionID, shown[j].Detail)
			}
		}
		if session.RevokedAt.Before(shown[1].At) || session.RevokedAt.After(shown[2].At) {
			c.addf("%s revoked session %s at %s, not between its revocation at %s and the read after it at %s", c.at, session.SessionID, session.RevokedAt, shown[1].At, shown[2].At)
		}
		refused[session.SessionID] = 0
	}
	for _, call := range c.own {
		id := call.target[max(0, strings.LastIndex(call.target, harnessdrop.SessionPrefix)):]
		if _, asked := refused[id]; asked && call.refused() && !call.started.Before(c.event.StartedAt) && !call.started.After(*c.event.EndedAt) {
			refused[id]++
		}
	}
	var says map[string]int
	if c.reads("refused_on_paths", &says) {
		c.same("refused_on_paths", says, refused)
	}
}

func (c *eventCopies) shown(kind string) EventEvidence {
	return c.event.Evidence[slices.IndexFunc(c.event.Evidence, func(e EventEvidence) bool { return e.Kind == kind })]
}

// serverKill holds the kill and the start of a server to the times of the event's own fields.
func (c *eventCopies) serverKill() {
	var down struct {
		Server   string `json:"server"`
		ServerID string `json:"server_id"`
		Error    string `json:"error"`
	}
	var back struct {
		Server   string    `json:"server"`
		ServerID string    `json:"server_id"`
		ServedAt time.Time `json:"served_at"`
	}
	var accepted StreamAcceptance
	if !c.reads("nats_down", &down) || !c.reads("nats_back", &back) || !c.reads("stream_publish_accepted", &accepted) {
		return
	}
	server := string(workloadRaw(c.event.Server))
	if c.shown("nats_kill").Detail != server || c.shown("nats_start").Detail != server || down.Server != c.event.Server || back.Server != c.event.Server || down.Error == "" {
		c.addf("%s killed %s, and its evidence is of %s, %s, %s and %s, with the error %q while it was down", c.at, c.event.Server, c.shown("nats_kill").Detail, c.shown("nats_start").Detail, down.Server, back.Server, down.Error)
	}
	killed, restarted := deref(c.event.KilledAt), deref(c.event.RestartedAt)
	times := []time.Time{killed, c.shown("nats_kill").At, c.shown("nats_down").At, restarted, c.shown("nats_start").At, back.ServedAt, c.shown("nats_back").At, c.shown("stream_publish_accepted").At}
	if !slices.IsSortedFunc(times, time.Time.Compare) || accepted.SentAt.Before(killed) || accepted.AcceptedAt.Before(accepted.SentAt) || accepted.AcceptedAt.After(times[len(times)-1]) {
		c.addf("%s killed its server at %s, started it at %s and saw it serve at %s, and its evidence is of other times: %s, with a publish sent at %s and accepted at %s", c.at, killed, restarted, back.ServedAt, workloadRaw(times), accepted.SentAt, accepted.AcceptedAt)
	}
	if c.v.cluster != nil {
		for _, s := range c.v.cluster.Servers {
			if s.Name == c.event.Server && s.ServerID != down.ServerID {
				c.addf("%s killed %s as %s, and the run started it as %s", c.at, s.Name, down.ServerID, s.ServerID)
			}
		}
	}
}

// replicaMove holds the end of the listener that the event stopped to its process, and the start of
// the one that took over to the run file.
func (c *eventCopies) replicaMove() {
	old := cmp.Or(c.event.OldInstanceID, c.event.InstanceID)
	var wait ReplicaWaitResult
	if !c.reads("process_wait", &wait) {
		return
	}
	want := ReplicaWaitResult{InstanceID: old}
	if o := c.v.output(programListener, old); o != nil && o.WaitResult != nil && len(o.Streams) == 2 {
		want.ExitCode, want.Signal = deref(o.WaitResult.ExitCode), deref(o.WaitResult.Signal)
		want.StdoutEOF, want.StderrEOF = o.Streams[0].EOF, o.Streams[1].EOF
		if at := c.shown("process_wait").At; o.WaitResult.At.After(at) {
			c.addf("%s saw %s end at %s, before its Wait returned at %s", c.at, old, at, o.WaitResult.At)
		}
	}
	c.same("process_wait", wait, want)
	if c.name != "rolling_restart" {
		return
	}
	program, generation := c.v.run.generation(programListener, c.event.NewInstanceID)
	for _, kind := range []string{"replacement_start", "v1_ready"} {
		var replica ReplicaProcess
		if c.reads(kind, &replica) {
			c.same(kind, replica, ReplicaProcess{MachineID: program.MachineID, InstanceID: c.event.NewInstanceID, Address: generation.Address, InboxPrefix: generation.InboxPrefix})
		}
	}
	if at := deref(c.event.NewReadyAt); at.Before(c.shown("replacement_start").At) || at.After(c.shown("v1_ready").At) {
		c.addf("%s has its new process ready at %s, not between its start and the read that it was ready", c.at, at)
	}
}
