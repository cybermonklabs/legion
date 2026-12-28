package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

type profileKeptCopy struct {
	eventID  string
	sequence uint64
	refused  *dependentError
}

type profileRuntime struct {
	work           *loadWorkload
	state          *profileStateSource
	identity       string
	stateBase      int64
	sequence       sync.Mutex
	from           time.Time
	until          time.Time
	terminal       int64
	rateSequence   sync.Mutex
	ratePrevious   *time.Time
	processStarted time.Time
	keptMu         sync.Mutex
	kept           map[string]profileKeptCopy
}

func (w *loadWorkload) prepareProfileRuntime(ctx context.Context, schedule Schedule) (*profileRuntime, error) {
	if schedule.resolved.profile == nil {
		return nil, nil
	}
	if !w.oc.Run.Dispatch || w.dsn == "" || w.dispatchURL == "" {
		return nil, errors.New("profile state: the causal profile requires the running Dispatch intake and its database")
	}
	base, err := w.dispatchBase()
	if err != nil {
		return nil, err
	}
	for project := 1; project <= schedule.resolved.profile.projects; project++ {
		key := fmt.Sprintf("PROFILE%d", project)
		raw, status, err := w.call(ctx, http.MethodPost, base+"/api/v2/projects", map[string]string{"key": key, "name": "Load modeled project " + key})
		var refusal struct {
			Code string `json:"code"`
		}
		if err != nil && (status != http.StatusConflict || json.Unmarshal(raw, &refusal) != nil || refusal.Code != "PROJECT_EXISTS") {
			return nil, fmt.Errorf("profile state: create modeled project %s: %w", key, err)
		}
	}
	if w.profileState == nil {
		if w.profileState, err = w.startProfileState(ctx, base); err != nil {
			return nil, err
		}
	}
	stateBase := w.profileState.committed()
	return &profileRuntime{work: w, state: w.profileState, identity: uuid.NewString(), stateBase: stateBase,
		terminal: stateBase + schedule.resolved.profile.stateMessages, processStarted: time.Now().UTC().Truncate(time.Microsecond),
		kept: map[string]profileKeptCopy{}}, nil
}

func (w *loadWorkload) startProfileState(ctx context.Context, base string) (*profileStateSource, error) {
	source, err := newProfileStateSource(ctx, base)
	if err != nil {
		return nil, err
	}
	bootstrap := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := source.Commit(1, bootstrap); err != nil {
		return nil, err
	}
	if _, _, err := w.call(ctx, http.MethodPut, base+"/api/v2/projects/"+profileStateProject+"/legion/daemon", map[string]string{"state_url": source.URL()}); err != nil {
		return nil, fmt.Errorf("profile state: configure source: %w", err)
	}
	ready, cancel := context.WithTimeout(ctx, w.opts.ReadyTimeout)
	defer cancel()
	witness, err := source.Await(ready, w.dsn, 1, bootstrap)
	if err != nil {
		return nil, fmt.Errorf("profile state: initial whole read: %w", err)
	}
	if err := w.emit(ctx, "profile_state_bootstrap", witness); err != nil {
		return nil, err
	}
	return source, nil
}

func (p *profileRuntime) start(at time.Time, ramp, duration time.Duration) {
	p.from, p.until = at.Add(ramp), at.Add(duration)
}

func (p *profileRuntime) publishState(ctx context.Context, publication resolvedPublication) error {
	if p == nil || p.state == nil || p.until.IsZero() {
		return errors.New("profile state: publication has no initialized measured source")
	}
	p.sequence.Lock()
	defer p.sequence.Unlock()
	bounded, cancel := context.WithDeadline(ctx, p.until)
	defer cancel()
	if err := bounded.Err(); err != nil {
		return fmt.Errorf("profile state: publication missed the measured window: %w", err)
	}
	sequence := p.stateBase + publication.sequence - 1
	envelope, err := p.state.Commit(sequence, time.Now().UTC())
	if err != nil {
		return err
	}
	if err := p.work.publishOffered(workContext{bounded}, envelope.Topic, envelope); err != nil {
		return err
	}
	if sequence != p.terminal {
		return nil
	}
	witness, err := p.state.Await(bounded, p.work.dsn, sequence, p.from)
	if err != nil {
		return fmt.Errorf("profile state: terminal event not admitted in the measured window: %w", err)
	}
	witness["measured_until"] = p.until
	witness["margin_ms"] = float64(time.Until(p.until)) / float64(time.Millisecond)
	return p.work.emit(ctx, "profile_state_admission", witness)
}

func (p *profileRuntime) publishEnvelope(ctx context.Context, publication resolvedPublication) error {
	identity := p.identity + "-" + publication.identity
	if publication.identity == "" {
		return errors.New("physical schedule: synthetic publication has no identity")
	}
	source := "agent"
	if publication.path == publicationDispatch {
		source = "dispatch"
	}
	envelope := listenerwire.Envelope{
		EventID: identity, TraceID: identity, Source: source, SourceEventID: identity,
		Topic: publication.subject, SourceSession: publication.sender, DedupeKey: identity,
		IssuedAt: time.Now().UnixMilli(), PayloadSummary: "Load synthetic profile", Payload: publication.payload,
	}
	return p.work.publishOffered(ctx, publication.subject, envelope)
}

func (p *profileRuntime) publishRate(ctx context.Context, publication resolvedPublication) error {
	p.rateSequence.Lock()
	defer p.rateSequence.Unlock()
	at := time.Now().UTC()
	envelope, headers, err := profileQuietRateEnvelope(p.identity, p.processStarted, at, publication.sequence, p.ratePrevious)
	if err != nil {
		return err
	}
	answer := p.work.nativeAnswer(ctx, answerJetStream, envelope.Topic)
	began := time.Now()
	ack, err := p.work.js.PublishMsg(ctx, &nats.Msg{Subject: envelope.Topic, Header: headers, Data: workloadRaw(envelope)})
	ended := time.Now()
	answer.Status = answerPublishError
	if err == nil {
		answer.Status, answer.StreamSeq = answerPubAck, new(ack.Sequence)
		p.ratePrevious = &at
		p.work.addSample(&p.work.publishAcks, began, ended)
	}
	answer.answered(began, ended)
	p.work.recordAnswer(answer)
	return err
}

func (p *profileRuntime) roleRequest(ctx context.Context, sessions *workloadSessions, sender, role, identity string, keep, connected bool) (err error) {
	session, err := sessions.ListenerSessions.running(sender)
	if err != nil {
		return err
	}
	if keep {
		began := time.Now()
		defer func() {
			if err == nil {
				return
			}
			p.keptMu.Lock()
			defer p.keptMu.Unlock()
			p.kept[role] = profileKeptCopy{refused: &dependentError{
				error: fmt.Errorf("physical schedule: role %s was not claimed, since its kept send was refused: %w", role, err), cause: refusedCause(ctx, actionMessage, began, err)}}
		}()
	}
	handOff := false
	raw, _, err := p.work.call(ctx, http.MethodPost, session.client.URL+"/v1/messages/publish", listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{Source: "agent", SourceSession: sender, Message: "Load synthetic role " + identity,
			IdempotencyKey: p.identity + "-" + identity, Handoff: &handOff},
		Topic: contracts.RoleTopicPrefix + role, Keep: &keep, ConnectedOnly: connected,
	})
	if keep {
		if err != nil {
			return err
		}
		var answer listenerwire.PublishResponse
		if err := json.Unmarshal(raw, &answer); err != nil {
			return err
		}
		if !answer.Kept || answer.Duplicate || answer.EventID == "" {
			return fmt.Errorf("physical schedule: role %s did not keep one new copy", role)
		}
		stored, err := p.work.legacy.GetLastMsg(bus.Stream, bus.KeptRoleSubject(role), nats.Context(ctx))
		if err != nil {
			return err
		}
		var envelope listenerwire.Envelope
		if err := json.Unmarshal(stored.Data, &envelope); err != nil {
			return err
		}
		if envelope.EventID != answer.EventID {
			return fmt.Errorf("physical schedule: role %s's kept copy is not the accepted request", role)
		}
		p.keptMu.Lock()
		p.kept[role] = profileKeptCopy{eventID: answer.EventID, sequence: stored.Sequence}
		p.keptMu.Unlock()
		return nil
	}
	expected := http.StatusNotFound
	if connected {
		expected = http.StatusConflict
	}
	var refusal *listenerclient.Refusal
	if errors.As(err, &refusal) && refusal.Status == expected {
		if outcome, _ := ctx.Value(loadOutcomeKey{}).(*loadOutcome); outcome != nil {
			outcome.refuse(loadRefusal{status: strconv.Itoa(expected), expected: true}, []axisLoad{{"role_sends_per_s", 1}})
		}
		return nil
	}
	if err == nil {
		return fmt.Errorf("physical schedule: unclaimed role %s accepted a request that must be refused %d", role, expected)
	}
	return err
}

type deadlineError struct {
	error
	deadline time.Time
}

func (e *deadlineError) Unwrap() error { return e.error }

func (p *profileRuntime) keptCopy(ctx context.Context, role string) (profileKeptCopy, error) {
	for {
		p.keptMu.Lock()
		kept, answered := p.kept[role]
		p.keptMu.Unlock()
		if answered {
			return kept, nil
		}
		if err := workloadSleep(ctx, 10*time.Millisecond); err != nil {
			return kept, fmt.Errorf("physical schedule: role %s's kept send had no answer in time for its claim: %w", role, err)
		}
	}
}

func (p *profileRuntime) claimKept(ctx context.Context, sessions *workloadSessions, keep peakKeep) error {
	holder, role := scheduleSessionID(keep.holder), scheduleRoleID(keep.role)
	due, ok := ctx.Value(scheduledAtKey{}).(time.Time)
	if !ok {
		return errors.New("physical schedule: kept claim has no scheduled time")
	}
	deadline := due.Add(keep.completedBy - keep.exchangeAt)
	bounded, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	missed := func(err error) error {
		if errors.Is(err, context.DeadlineExceeded) {
			return &deadlineError{error: err, deadline: deadline}
		}
		return err
	}
	kept, err := p.keptCopy(bounded, role)
	if err != nil {
		return missed(err)
	}
	if kept.refused != nil {
		return kept.refused
	}
	session, err := sessions.ListenerSessions.running(holder)
	if err != nil {
		return err
	}
	if err := session.takeTurn(ctx); err != nil {
		return err
	}
	defer func() { <-session.turn }()
	session.mu.Lock()
	current := slices.Clone(session.topics)
	session.mu.Unlock()
	if !slices.Equal(current, keep.beforeTopics) {
		return fmt.Errorf("physical schedule: kept role %s holder follows %v before its claim, not %v", role, current, keep.beforeTopics)
	}
	var removed []string
	for _, topic := range current {
		if !slices.Contains(keep.afterTopics, topic) {
			removed = append(removed, topic)
		}
	}
	if len(removed) != 1 || bus.RoleLane(removed[0]) || bus.OverlapsPrivateStreamSubject(removed[0]) {
		return fmt.Errorf("physical schedule: kept role %s must exchange one unused ordinary follow", role)
	}
	asked := time.Now().UTC()
	if _, err := session.client.Unsubscribe(ctx, listenerwire.UnsubscribeRequest{SessionID: holder, Topics: removed, ClientInstanceID: session.instance}); err != nil {
		return err
	}
	p.work.ledger.PutSession(SessionRecord{SessionID: holder, Topics: slices.DeleteFunc(slices.Clone(current), func(topic string) bool { return topic == removed[0] }),
		State: SessionLive, ValidRow: true, AskedAt: asked, Since: time.Now().UTC()})
	if err := workloadSleep(ctx, due.Add(keep.claimAt-keep.exchangeAt).Sub(time.Now())); err != nil {
		return err
	}
	if err := p.work.bindRole(ctx, sessions, role, holder); err != nil {
		return err
	}
	session.mu.Lock()
	session.topics = slices.Clone(keep.afterTopics)
	session.mu.Unlock()
	asked = time.Now().UTC()
	if err := sessions.ListenerSessions.register(ctx, session); err != nil {
		return err
	}
	registered := time.Now().UTC()
	sessions.mu.Lock()
	spec := sessions.specs[holder]
	spec.Topics = slices.Clone(keep.afterTopics)
	sessions.specs[holder] = spec
	sessions.mu.Unlock()
	p.work.ledger.PutSession(SessionRecord{SessionID: holder, Topics: keep.afterTopics, State: SessionLive, ValidRow: true, AskedAt: asked, Since: registered})
	for {
		cursor, err := p.work.legacy.GetLastMsg(bus.Stream, bus.KeptRoleCursorSubject(role), nats.Context(bounded))
		if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			return missed(err)
		}
		var passed bus.KeptRoleCursor
		if cursor != nil && json.Unmarshal(cursor.Data, &passed) != nil {
			return fmt.Errorf("physical schedule: role %s's completion cursor is unreadable", role)
		}
		if cursor != nil && passed.Kept >= kept.sequence && passed.Claiming == 0 && passed.ForwardUnconfirmed == 0 {
			var forward StoredMessage
			subject := contracts.LegacyAgentSubject(holder)
			for _, stored := range p.work.tracker.storedAfterMatching(kept.sequence, func(topic string) bool { return topic == subject }) {
				if stored.EventID == kept.eventID {
					forward = stored
					break
				}
			}
			if forward.StreamSeq != 0 {
				for _, frame := range sessions.Transcripts() {
					if frame.SessionID == holder && frame.StreamSeq == forward.StreamSeq && frame.ReceiptAt != nil &&
						frame.AnswerWord == bus.RelayReplyDone && frame.AnswerErr == "" && !frame.AnsweredAt.After(deadline) {
						return p.work.emit(ctx, "profile_kept_completion", map[string]any{
							"role": role, "holder": holder, "event_id": kept.eventID, "kept_seq": kept.sequence,
							"forward": forward, "cursor_seq": cursor.Sequence, "cursor": passed, "receipt": frame,
							"exchange_at": due, "observed_at": time.Now().UTC(), "deadline": deadline,
						})
					}
				}
			}
		}
		if err := workloadSleep(bounded, 10*time.Millisecond); err != nil {
			return missed(fmt.Errorf("physical schedule: role %s's forward, receipt or cursor missed its in-window completion: %w", role, err))
		}
	}
}

func (p *profileRuntime) cleanupRoles(ctx context.Context, sessions *workloadSessions, keeps []peakKeep) error {
	roles := make([]ProfileRole, len(keeps))
	for i, keep := range keeps {
		roles[i] = ProfileRole{ID: keep.role, Session: keep.holder}
	}
	return p.releaseRoles(ctx, sessions, roles, "kept-role-release")
}

type profileRoleRead struct {
	StartedAt        time.Time `json:"started_at"`
	AnsweredAt       time.Time `json:"answered_at"`
	Status           int       `json:"status"`
	Response         string    `json:"response"`
	Holder           string    `json:"holder"`
	ClientInstanceID string    `json:"client_instance_id"`
	HolderEpoch      *uint64   `json:"holder_epoch"`
	ClaimRevision    *uint64   `json:"claim_revision"`
	Vacant           bool      `json:"vacant"`
	Error            string    `json:"error"`
}

func (p *profileRuntime) readRole(ctx context.Context, address, role string) (profileRoleRead, error) {
	read := profileRoleRead{StartedAt: time.Now().UTC()}
	raw, status, callErr := p.work.call(ctx, http.MethodGet, address+"/v1/roles/"+role, nil)
	read.AnsweredAt, read.Status, read.Response = time.Now().UTC(), status, string(raw)
	var answer struct {
		Holder           string                 `json:"holder"`
		ClientInstanceID string                 `json:"client_instance_id"`
		HolderEpoch      *uint64                `json:"holder_epoch"`
		ClaimRevision    *uint64                `json:"claim_revision"`
		Reason           listenerwire.RoleState `json:"reason"`
	}
	decodeErr := json.Unmarshal(raw, &answer)
	read.Holder, read.ClientInstanceID, read.HolderEpoch, read.ClaimRevision = answer.Holder, answer.ClientInstanceID, answer.HolderEpoch, answer.ClaimRevision
	var refusal *listenerclient.Refusal
	missing := status == http.StatusNotFound && errors.As(callErr, &refusal) && refusal.Status == status && decodeErr == nil
	if missing && answer.Reason == "unclaimed" && answer.Holder == "" && answer.ClaimRevision != nil && *answer.ClaimRevision == 0 {
		read.Vacant = true
		return read, nil
	}
	if missing && answer.Reason == "holder_lapsed" && answer.Holder != "" {
		callErr = nil
	}
	err := errors.Join(callErr, decodeErr)
	if err == nil && (status != http.StatusOK && !missing || answer.Holder == "" || answer.ClientInstanceID == "" ||
		answer.HolderEpoch == nil && !p.work.programBeforeCounters(programListener) || answer.HolderEpoch != nil && *answer.HolderEpoch == 0 ||
		answer.ClaimRevision == nil || *answer.ClaimRevision == 0) {
		err = fmt.Errorf("role %s lookup did not identify its claim and holding process", role)
	}
	if err != nil {
		read.Error = err.Error()
	}
	return read, err
}

func (p *profileRuntime) releaseRoles(ctx context.Context, sessions *workloadSessions, roles []ProfileRole, action string) error {
	for batch := range slices.Chunk(roles, replayLinesPerPart) {
		lines := make([]json.RawMessage, len(batch))
		releaseErr := runBounded(ctx, len(batch), workloadSessionConcurrency, func(i int) error {
			record, err := p.releaseRole(ctx, sessions, batch[i], action)
			lines[i] = workloadRaw(workloadEventLine{time.Now().UTC(), "profile_role_release", record})
			p.work.progress.polled()
			return err
		})
		lines = slices.DeleteFunc(lines, func(line json.RawMessage) bool { return line == nil })
		var evidenceErr error
		if len(lines) > 0 {
			evidence, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerPartBound)
			p.work.partMu.Lock()
			_, evidenceErr = p.work.writePart(evidence, lines)
			p.work.partMu.Unlock()
			cancel()
		}
		if err := errors.Join(releaseErr, evidenceErr); err != nil {
			return err
		}
	}
	return nil
}

func (p *profileRuntime) releaseRole(ctx context.Context, sessions *workloadSessions, owned ProfileRole, action string) (record map[string]any, releaseErr error) {
	role, holder := scheduleRoleID(owned.ID), scheduleSessionID(owned.Session)
	if actual := sessions.roleHolder(role); actual != "" {
		holder = actual
	}
	scope, _ := ctx.Value(answerScopeKey{}).(answerScope)
	record = map[string]any{
		"action": action, "phase": scope.phase, "step": scope.step, "role": role, "holder": holder,
		"started_at": time.Now().UTC(), "vacancy_confirmed": false, "complete": false,
	}
	defer func() {
		record["ended_at"] = time.Now().UTC()
		if releaseErr != nil {
			record["error"] = releaseErr.Error()
		}
	}()
	session, err := sessions.ListenerSessions.running(holder)
	if err != nil {
		for _, replica := range p.work.liveReplicas() {
			client := p.work.clients[replica.InstanceID]
			if client == nil {
				continue
			}
			read, readErr := p.readRole(ctx, client.URL, role)
			record["before"], record["vacancy_confirmed"] = read, read.Vacant
			record["listener_instance"], record["listener_address"] = replica.InstanceID, client.URL
			if readErr == nil && read.Vacant {
				sessions.ListenerSessions.mu.Lock()
				if sessions.ListenerSessions.ledger != nil {
					sessions.ListenerSessions.ledger.released(role, holder, read.AnsweredAt)
				}
				sessions.ListenerSessions.mu.Unlock()
				sessions.mu.Lock()
				if sessions.roles[role] == holder {
					delete(sessions.roles, role)
				}
				sessions.mu.Unlock()
				p.work.ledger.PutRole(RoleRecord{Role: role, Since: time.Now().UTC(), KeptCopy: true})
				record["complete"] = true
				return record, nil
			}
			return record, errors.Join(err, readErr, fmt.Errorf("profile role release %s: its holder is not running and vacancy is unresolved", role))
		}
		return record, fmt.Errorf("profile role release %s: %w", role, err)
	}
	if err := session.takeTurn(ctx); err != nil {
		return record, err
	}
	defer func() { <-session.turn }()
	record["listener_instance"], record["listener_address"], record["client_instance_id"] = session.listener, session.client.URL, session.instance
	before, err := p.readRole(ctx, session.client.URL, role)
	record["before"] = before
	if err != nil {
		return record, fmt.Errorf("profile role release %s: %w", role, err)
	}
	if !before.Vacant && (before.Holder != holder || before.ClientInstanceID != session.instance) {
		return record, fmt.Errorf("profile role release %s: expected %s process %s, found %s process %s", role, holder, session.instance, before.Holder, before.ClientInstanceID)
	}
	topic := contracts.RoleTopicPrefix + role
	session.mu.Lock()
	follows := slices.Contains(session.topics, topic)
	session.mu.Unlock()
	if before.Vacant && !follows && sessions.roleHolder(role) == "" {
		record["vacancy_confirmed"], record["complete"] = true, true
		return record, nil
	}
	request := listenerwire.UnsubscribeRequest{SessionID: holder, Topics: []string{topic}, ClientInstanceID: session.instance}
	if before.HolderEpoch != nil && *before.HolderEpoch != 0 {
		request.HolderEpochs = map[string]uint64{role: *before.HolderEpoch}
	}
	asked := time.Now().UTC()
	record["request"], record["sent_at"] = request, asked
	raw, status, callErr := p.work.call(ctx, http.MethodPost, session.client.URL+"/v1/interests/unsubscribe", request)
	answered := time.Now().UTC()
	record["answered_at"], record["status"], record["response"] = answered, status, string(raw)
	var answer listenerwire.UnsubscribeResponse
	decodeErr := json.Unmarshal(raw, &answer)
	record["removed"], record["role_refusals"] = answer.Removed, answer.RoleRefusals
	releaseErr = errors.Join(callErr, decodeErr)
	if len(answer.RoleRefusals) > 0 {
		releaseErr = errors.Join(releaseErr, fmt.Errorf("role %s release refused: %v", role, answer.RoleRefusals))
	}
	removed := status == http.StatusOK && decodeErr == nil && slices.Contains(answer.Removed, topic)
	if !removed {
		releaseErr = errors.Join(releaseErr, fmt.Errorf("role %s release did not name removal of %s", role, topic))
	}
	if removed {
		session.mu.Lock()
		session.topics = slices.DeleteFunc(session.topics, func(follow string) bool { return follow == topic })
		session.mu.Unlock()
		sessions.mu.Lock()
		spec := sessions.specs[holder]
		spec.Topics = slices.DeleteFunc(slices.Clone(spec.Topics), func(follow string) bool { return follow == topic })
		sessions.specs[holder] = spec
		sessions.mu.Unlock()
		p.work.ledger.PutSession(SessionRecord{SessionID: holder, Topics: spec.Topics, State: SessionLive, ValidRow: true, AskedAt: asked, Since: answered})
	}
	after, readErr := p.readRole(ctx, session.client.URL, role)
	record["after"], record["vacancy_confirmed"] = after, after.Vacant
	releaseErr = errors.Join(releaseErr, readErr)
	if !after.Vacant {
		return record, errors.Join(releaseErr, fmt.Errorf("profile role release %s: vacancy unresolved; holder %s process %s", role, after.Holder, after.ClientInstanceID))
	}
	session.mu.Lock()
	session.roles = slices.DeleteFunc(session.roles, func(held string) bool { return held == role })
	session.mu.Unlock()
	sessions.ListenerSessions.mu.Lock()
	if sessions.ListenerSessions.ledger != nil {
		sessions.ListenerSessions.ledger.released(role, holder, after.AnsweredAt)
	}
	sessions.ListenerSessions.mu.Unlock()
	sessions.mu.Lock()
	if sessions.roles[role] == holder {
		delete(sessions.roles, role)
	}
	sessions.mu.Unlock()
	p.work.ledger.PutRole(RoleRecord{Role: role, AskedAt: asked, Since: answered, KeptCopy: true})
	record["complete"] = releaseErr == nil
	return record, releaseErr
}
