package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type profileTransitionRig struct {
	ctx     context.Context
	work    *loadWorkload
	run     *workloadTestRun
	phase   EffectivePhase
	profile ResolvedProfile
}

func newProfileTransitionRig(t *testing.T, shape ...func(*EffectiveRun)) profileTransitionRig {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Dir: filepath.Join("..", ".."), Target: "./cmd/dispatch"})
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	t.Cleanup(cancel)
	run := newWorkloadTestRun(ctx, t, nil)
	profile := ResolvedProfile{Version: "causal-transition-fixture", Scale: "1", Axes: ProfileAxes{LiveSessions: ScalarAxis{Value: 4}}}
	phase := EffectivePhase{Name: "live_sessions", Duration: time.Second, Profiles: []ResolvedProfile{profile}}
	run.effective.Phases = []EffectivePhase{phase}
	run.effective.Run.Phases = []RunPhase{{Name: phase.Name, Profile: profile.Version, Scale: profile.Scale}}
	run.effective.Dispatch, run.effective.Run.Dispatch = true, "on"
	run.options.ProgressBound = progressBound
	host, ports, err := testport.LoopbackPorts(2)
	if err != nil {
		t.Fatal(err)
	}
	listener := run.effective.Run.Programs[0]
	listener.Generations[0].Address = net.JoinHostPort(host, strconv.Itoa(ports[0]))
	dispatch := RunProgram{Program: programDispatch, Generations: []RunGeneration{{
		InstanceID: "transition-dispatch", Address: net.JoinHostPort(host, strconv.Itoa(ports[1])),
		NATSUser: "dispatch-transition", InboxPrefix: "_INBOX.transition-dispatch",
	}}}
	run.effective.Run.Programs = []RunProgram{listener, dispatch}
	run.effective.Run.Sessions = []SessionShare{{MachineID: listener.MachineID, Share: 1}}
	for _, change := range shape {
		change(run.effective)
	}
	w, _ := startWorkloadTestListeners(ctx, t, run, "profile-transition", listener)
	database := storetest.Open(t)
	w.dsn = database.Pool.Config().ConnString()
	database.Pool.Close()
	w.oc.Driver = newLoadDriver(run.effective)
	w.oc.Driver.watched = true
	w.labels = newStepLabels()
	w.opts.Command = func(_ context.Context, name string, args ...string) *exec.Cmd {
		if filepath.Base(name) == programDispatch {
			return exec.Command(binary, args...)
		}
		return exec.Command(name, args...)
	}
	t.Cleanup(func() {
		if child := w.children[dispatch.Generations[0].InstanceID]; child != nil {
			_ = child.Signal(os.Kill)
			testwait.Receive(t, "transition Dispatch to end", child.Done())
		}
	})
	t.Cleanup(w.abandonSessions)
	if _, err := w.startProgram(ctx, dispatch, dispatch.Generations[0]); err != nil {
		var output []byte
		if child := w.children[dispatch.Generations[0].InstanceID]; child != nil {
			output, _ = child.Snapshot(ctx, run.store)
		}
		t.Fatalf("start real Dispatch: %v\n%s", err, output)
	}
	if w.questionURL != "" {
		t.Fatalf("a Dispatch whose routes no probe has read is asked for a question map at %s", w.questionURL)
	}
	return profileTransitionRig{ctx: ctx, work: w, run: run, phase: phase, profile: profile}
}

func profileTransitionSchedule(ids []int, roles []ProfileRole) Schedule {
	resolved := &resolvedSchedule{
		sessionTopics: map[int][]string{}, serviceFilters: map[int][]string{0: {"notifications.load.transition-unused"}},
		profile: &peakConstruction{
			projects: 1, serviceFactor: 1, lastPublication: 500 * time.Millisecond,
			serviceRoles:   []peakServiceRole{{name: "transition-reader", filters: []string{"notifications.load.transition-unused"}}},
			serviceReaders: map[int]peakServiceReader{0: {role: 0, replica: 0}},
		},
	}
	schedule := Schedule{Version: "causal-transition-fixture", Scale: "1", Seed: 731, Duration: 3 * time.Second, Roles: roles, resolved: resolved}
	for _, id := range ids {
		topics := []string{contracts.LegacyAgentSubject(scheduleSessionID(id)), "notifications.load.transition-unused"}
		for _, role := range roles {
			if role.Session == id {
				topics = append(topics, contracts.RoleTopicPrefix+scheduleRoleID(role.ID))
			}
		}
		resolved.sessionTopics[id] = topics
		schedule.Sessions = append(schedule.Sessions, ProfileSession{ID: id, Topics: len(topics), RegistrationInterval: time.Hour})
	}
	for _, role := range roles {
		holder := scheduleSessionID(role.Session)
		schedule.Messages = append(schedule.Messages, ProfileMessage{At: 100 * time.Millisecond, Family: "agent",
			Recipients: []ProfileRecipients{{Kind: RecipientRole, IDs: []int{role.ID}}}})
		resolved.messages = append(resolved.messages, resolvedPublication{path: publicationRole,
			subject: contracts.LegacyAgentSubject(holder), sender: scheduleSessionID(0), target: scheduleRoleID(role.ID), recipientKind: RecipientRole,
			identity: fmt.Sprintf("profile-%d-%d", schedule.Seed, len(resolved.messages))})
	}
	return schedule
}

func (r profileTransitionRig) step(t *testing.T, schedule Schedule, last bool) error {
	t.Helper()
	return r.work.runStep(r.ctx, r.phase, len(r.work.phases), r.profile, schedule, last)
}

func (r profileTransitionRig) claim(t *testing.T, role int) *RoleClaimRead {
	t.Helper()
	read, err := r.work.readRoleClaim(r.ctx, scheduleRoleID(role))
	if err != nil {
		t.Fatal(err)
	}
	return read
}

func (r profileTransitionRig) releaseEvents(t *testing.T) []map[string]json.RawMessage {
	t.Helper()
	var events []map[string]json.RawMessage
	for _, name := range r.run.store.names() {
		if !strings.HasPrefix(name, "events-") {
			continue
		}
		raw, err := r.run.store.ReadObject(r.ctx, name, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var event struct {
				Kind  string          `json:"kind"`
				Value json.RawMessage `json:"value"`
			}
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatal(err)
			}
			if event.Kind == "profile_role_release" {
				var release map[string]json.RawMessage
				if err := json.Unmarshal(event.Value, &release); err != nil {
					t.Fatal(err)
				}
				events = append(events, release)
			}
		}
	}
	return events
}

func TestCausalProfileTransitionReclaimsMovedRolesWithoutRestartingSharedSessions(t *testing.T) {
	t.Parallel()
	rig := newProfileTransitionRig(t)
	addStateAndPublication := func(schedule *Schedule) {
		schedule.resolved.profile.stateMessages = 1
		schedule.Messages = append(schedule.Messages,
			ProfileMessage{At: 200 * time.Millisecond, Family: "legion"},
			ProfileMessage{At: 250 * time.Millisecond, Family: "other"})
		schedule.resolved.messages = append(schedule.resolved.messages,
			resolvedPublication{path: publicationState, subject: contracts.LegionStateSubject(profileStateProject), sequence: 2},
			resolvedPublication{path: publicationTopic, subject: "notifications.load.transition-synthetic", identity: "same-scheduled-identity"})
	}
	first := profileTransitionSchedule([]int{0, 1, 2, 3}, []ProfileRole{{ID: 0, Session: 2}, {ID: 1, Session: 3}})
	addStateAndPublication(&first)
	if err := rig.step(t, first, false); err != nil {
		t.Fatal(err)
	}
	for _, role := range []int{0, 1} {
		if claim := rig.claim(t, role); claim.Found {
			t.Fatalf("between-window release left initial role %d held: %+v", role, claim)
		}
	}
	var shared []*listenerSession
	for _, id := range []int{0, 1, 2} {
		session, err := rig.work.sessions.running(scheduleSessionID(id))
		if err != nil {
			t.Fatal(err)
		}
		shared = append(shared, session)
	}
	if len(rig.releaseEvents(t)) != 2 {
		t.Fatal("the first causal window did not retain both owned release operations")
	}
	for _, span := range rig.work.sessions.driverLedger().Roles {
		if span.To == nil || span.To.Before(rig.work.phases[0].ComparisonCutAt) {
			t.Fatalf("role ownership ended before the original comparison was frozen: %+v", span)
		}
	}
	rig.phase.Name = "roles_held"
	second := profileTransitionSchedule([]int{0, 1, 2}, []ProfileRole{{ID: 0, Session: 1}, {ID: 1, Session: 2}})
	addStateAndPublication(&second)
	if err := rig.step(t, second, true); err != nil {
		t.Fatal(err)
	}
	if counts := rig.work.phases[1].Counts; counts.Eligible != len(second.Roles) || counts.Lost != 0 {
		t.Fatalf("the successor did not deliver its own role publications: %+v", counts)
	}
	if got := rig.work.profileState.committed(); got != 3 {
		t.Fatalf("successor state sequence = %d, want three contiguous states in the same store", got)
	}
	var synthetic []StoredMessage
	for _, stored := range rig.work.tracker.StoredAfter(0) {
		if stored.Subject == "notifications.load.transition-synthetic" {
			synthetic = append(synthetic, stored)
		}
	}
	if len(synthetic) != 2 || synthetic[0].EventID == synthetic[1].EventID {
		t.Fatalf("phase-local publication identities did not produce two distinct actual stores: %+v", synthetic)
	}
	for i, previous := range shared {
		current, err := rig.work.sessions.running(scheduleSessionID(i))
		if err != nil || current != previous || current.instance != previous.instance {
			t.Fatalf("shared session %d was restarted: %v", i, err)
		}
	}
	for _, role := range second.Roles {
		if claim := rig.claim(t, role.ID); !claim.Found || claim.Holder != scheduleSessionID(role.Session) {
			t.Fatalf("successor did not claim moved role %d for its own holder: %+v", role.ID, claim)
		}
		if !slices.ContainsFunc(rig.work.sessions.Transcripts(), func(frame FrameTranscript) bool {
			return frame.SessionID == scheduleSessionID(role.Session) && frame.ReceiptAt != nil &&
				frame.AnswerWord == bus.RelayReplyDone && frame.AnswerErr == ""
		}) {
			t.Fatalf("moved role %d delivered no completed frame to its new holder", role.ID)
		}
	}
	for _, id := range []int{0, 1, 2} {
		spec, _ := rig.work.sessions.spec(scheduleSessionID(id))
		if !slices.Equal(spec.Topics, second.resolved.sessionTopics[id]) {
			t.Fatalf("carried session %d retained old follows: %v", id, spec.Topics)
		}
	}
	stops := rig.work.phases[1].Stops
	if len(stops) != 1 || stops[0].SessionID != scheduleSessionID(3) || len(stops[0].RoleHandBacks) != 0 {
		t.Fatalf("handover stopped shared sessions or repeated role hand-back: %+v", stops)
	}
}

// The release of a kept role's claim lets the next step drop the role. Where the system refused the
// kept send, the claim that depended on it is not made and is on record with the send's status and
// the send as its cause, and the step, its cleanup and the next step go on to their ends.
func TestCausalProfileTransitionAllowsAnOwnedRoleDrop(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("kept send refused %t", refused), func(t *testing.T) { testCausalProfileKeptRoleDrop(t, refused) })
	}
}

func testCausalProfileKeptRoleDrop(t *testing.T, refused bool) {
	rig := newProfileTransitionRig(t)
	first := profileTransitionSchedule([]int{0, 1, 2}, []ProfileRole{{ID: 0, Session: 1}, {ID: 1, Session: 2}})
	first.Duration = 3 * time.Second
	first.resolved.profile.lastPublication = 2500 * time.Millisecond
	before := first.resolved.sessionTopics[0]
	after := []string{contracts.LegacyAgentSubject(scheduleSessionID(0)), contracts.RoleTopicPrefix + scheduleRoleID(2)}
	first.resolved.profile.keeps = []peakKeep{{role: 2, holder: 0, sender: 1, at: 50 * time.Millisecond,
		exchangeAt: 600 * time.Millisecond, claimAt: 610 * time.Millisecond, completedBy: 2 * time.Second,
		beforeTopics: slices.Clone(before), afterTopics: after}}
	first.Messages = append(first.Messages, ProfileMessage{At: 50 * time.Millisecond, Family: "envoy_kept"})
	first.resolved.messages = append(first.resolved.messages, resolvedPublication{path: publicationKeep,
		subject: bus.KeptRoleSubject(scheduleRoleID(2)), sender: scheduleSessionID(1), target: scheduleRoleID(2), identity: "transition-kept"})
	if refused {
		rig.work.opts.HTTP = &http.Client{Transport: replayTestTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path != "/v1/messages/publish" {
				return http.DefaultTransport.RoundTrip(req)
			}
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":"the message bus did not answer"}`)), Request: req}, nil
		})}
	}
	if err := rig.step(t, first, false); err != nil {
		t.Fatal(err)
	}
	load := rig.work.phases[0].Load
	if refused != (load.RefusedActions[actionMessage].Unexplained["503"] == 1) || refused != (load.RefusedActions[actionKeepClaim].Unexplained["503"] == 1) || !refused && len(load.RefusedActions) != 0 {
		t.Errorf("the step records %+v refused, want the kept send and its claim: %t", load.RefusedActions, refused)
	}
	if got := load.Steady["live_sessions"]; got != (LoadCounts{Planned: 3, Sent: 3, Accepted: 3}) {
		t.Errorf("the listener's rows give the step %+v live sessions, want the schedule's 3", got)
	}
	if got := load.Steady["roles_held"]; got.Accepted < 2 || math.Abs(got.Accepted-got.Sent) > 0.5 {
		t.Errorf("the listener's rows give the step %+v held roles, want the two the harness claimed first and the kept one from its claim on", got)
	}
	var parts []string
	for _, part := range rig.work.oc.Recorder.eventParts {
		parts = append(parts, part.Object)
	}
	claims := 0
	for _, line := range timingTestLines(t, rig.run.store, parts) {
		var failed LoadError
		if line.Kind != "load_error" || json.Unmarshal(line.Value, &failed) != nil || failed.Action != actionKeepClaim {
			continue
		}
		claims++
		if err := eventPartLineSchemaError(resultsSchema(t, "#/$defs/event_part_line"), line); err != nil {
			t.Errorf("the claim's line %s violates its schema: %v", line.Value, err)
		}
		if failed.Cause == nil || failed.Cause.Action != actionMessage || !failed.Cause.EndedAt.Before(failed.StartedAt) {
			t.Errorf("the claim not made is on record as %s, want the refused send as its cause", line.Value)
		}
	}
	if (claims == 1) != refused {
		t.Errorf("the record holds %d claims that were not made, want one: %t", claims, refused)
	}
	if claim := rig.claim(t, 2); claim.Found {
		t.Fatalf("fresh kept role was not released: %+v", claim)
	}
	second := profileTransitionSchedule([]int{0, 1, 2}, []ProfileRole{{ID: 0, Session: 1}})
	if err := rig.step(t, second, true); err != nil {
		t.Fatalf("causal successor could not drop a released role: %v", err)
	}
	if claim := rig.claim(t, 1); claim.Found {
		t.Fatalf("dropped role remains claimed: %+v", claim)
	}
	if len(rig.work.phases) != 2 || len(rig.work.sessions.Stops()) != 0 {
		t.Fatalf("role-only drop stopped a session or omitted a measurement: phases=%d stops=%+v", len(rig.work.phases), rig.work.sessions.Stops())
	}
}

func TestCausalProfileTransitionPreservesLossAtItsOriginalComparisonCut(t *testing.T) {
	t.Parallel()
	rig := newProfileTransitionRig(t)
	rig.work.oc.Run.Settle = 20 * time.Millisecond
	var once sync.Once
	var disconnectErr error
	client := &http.Client{Transport: profileTransitionTransport{
		base: http.DefaultTransport,
		before: func(req *http.Request) error {
			if req.URL.Path == "/v1/messages/publish" {
				once.Do(func() {
					disconnectErr = rig.work.sessions.DisconnectSession(rig.ctx, scheduleSessionID(1))
				})
				return disconnectErr
			}
			return nil
		},
	}}
	for _, listener := range rig.work.clients {
		listener.HTTP = client
	}
	first := profileTransitionSchedule([]int{0, 1, 2}, []ProfileRole{{ID: 0, Session: 1}})
	if err := rig.step(t, first, false); err != nil {
		t.Fatal(err)
	}
	if disconnectErr != nil {
		t.Fatal(disconnectErr)
	}
	phase := rig.work.phases[0]
	counts := *phase.Counts
	lost := phase.LostDeliveries
	if counts.Eligible != 1 || counts.Lost != 1 || len(lost) != 1 || lost[0].SessionID != scheduleSessionID(1) ||
		lost[0].StreamSeq == 0 || phase.SettledAt == nil {
		t.Fatalf("transition erased the original settle-timeout evidence: counts=%+v lost=%+v settled=%v", counts, lost, phase.SettledAt)
	}
	if claim := rig.claim(t, 0); claim.Found {
		t.Fatalf("settle timeout prevented the separate role release: %+v", claim)
	}
	if got := phase.Counts; got.Lost != 1 {
		t.Fatalf("vacancy changed the frozen comparison: %+v", got)
	}
}

type profileTransitionTransport struct {
	base   http.RoundTripper
	before func(*http.Request) error
	after  func(*http.Request, *http.Response) error
}

func (tr profileTransitionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if tr.before != nil {
		if err := tr.before(req); err != nil {
			return nil, err
		}
	}
	response, err := tr.base.RoundTrip(req)
	if err == nil && tr.after != nil {
		if afterErr := tr.after(req, response); afterErr != nil {
			_ = response.Body.Close()
			return nil, afterErr
		}
	}
	return response, err
}

func TestCausalProfileTransitionRejectsARealSupersededRelease(t *testing.T) {
	t.Parallel()
	testCausalProfileUnresolvedRelease(t, false)
}

func TestCausalProfileTransitionRejectsRemovalWithoutVacancy(t *testing.T) {
	t.Parallel()
	testCausalProfileUnresolvedRelease(t, true)
}

func testCausalProfileUnresolvedRelease(t *testing.T, reclaimAfter bool) {
	t.Helper()
	rig := newProfileTransitionRig(t)
	var once sync.Once
	var response listenerwire.UnsubscribeResponse
	var injected error
	transfer := func() {
		session, err := rig.work.sessions.running(scheduleSessionID(0))
		if err == nil {
			err = session.client.SetRole(rig.ctx, session.id, scheduleRoleID(0), session.instance)
		}
		injected = err
	}
	unsubscribe := func(req *http.Request) bool {
		return req.URL.Path == "/v1/interests/unsubscribe"
	}
	transport := profileTransitionTransport{base: http.DefaultTransport}
	transport.before = func(req *http.Request) error {
		if !reclaimAfter && unsubscribe(req) {
			once.Do(transfer)
		}
		return injected
	}
	transport.after = func(req *http.Request, answer *http.Response) error {
		if !unsubscribe(req) {
			return nil
		}
		raw, err := io.ReadAll(answer.Body)
		_ = answer.Body.Close()
		answer.Body = io.NopCloser(strings.NewReader(string(raw)))
		if err == nil {
			err = json.Unmarshal(raw, &response)
		}
		if reclaimAfter {
			once.Do(transfer)
		}
		return errors.Join(err, injected)
	}
	rig.work.opts.HTTP = &http.Client{Transport: transport}
	first := profileTransitionSchedule([]int{0, 1, 2}, []ProfileRole{{ID: 0, Session: 1}})
	if err := rig.step(t, first, false); err == nil {
		t.Fatal("an unresolved real role release allowed the causal step to succeed")
	}
	if injected != nil {
		t.Fatalf("real competing claim failed: %v", injected)
	}
	if reclaimAfter {
		if !slices.Contains(response.Removed, contracts.RoleTopicPrefix+scheduleRoleID(0)) {
			t.Fatalf("the real release did not name topic removal: %+v", response)
		}
	} else if !slices.ContainsFunc(response.RoleRefusals, func(refusal listenerwire.RoleEffectRefusal) bool {
		return refusal.Role == scheduleRoleID(0) && refusal.Reason == listenerwire.RoleEffectSuperseded
	}) {
		t.Fatalf("the real listener did not return its named superseded refusal: %+v", response)
	}
	if claim := rig.claim(t, 0); !claim.Found || claim.Holder != scheduleSessionID(0) {
		t.Fatalf("the transition released the unrelated holder's claim: %+v", claim)
	}
	if len(rig.work.phases) != 1 || rig.work.sessions.roleHolder(scheduleRoleID(0)) == "" {
		t.Fatalf("unresolved release erased ownership or entered another measurement: roles=%v phases=%d", rig.work.sessions.roles, len(rig.work.phases))
	}
	for _, span := range rig.work.sessions.driverLedger().Roles {
		if span.Role == scheduleRoleID(0) && span.To != nil {
			t.Fatalf("unresolved release invented an ownership end: %+v", span)
		}
	}
	if events := rig.releaseEvents(t); len(events) != 1 || string(events[0]["vacancy_confirmed"]) != "false" ||
		string(events[0]["complete"]) != "false" || len(events[0]["error"]) == 0 || string(events[0]["error"]) == `""` {
		t.Fatalf("unresolved release lost its operation evidence: %s", workloadRaw(events))
	}
	second := profileTransitionSchedule([]int{0, 1, 2}, nil)
	if err := rig.step(t, second, true); err == nil || len(rig.work.phases) != 1 {
		t.Fatalf("next setup or measurement crossed the unresolved release: %v, phases=%d", err, len(rig.work.phases))
	}
}

func TestCausalProfileFinalStepPreservesInitialRolesForFinalHooks(t *testing.T) {
	t.Parallel()
	rig := newProfileTransitionRig(t)
	var moments []DriverMoment
	driver := rig.work.oc.Driver
	driver.prepare("transition-final-population")
	for _, moment := range []DriverMoment{MomentProducersStopped, MomentBeforeEndStop} {
		driver.On(moment, func(ctx context.Context, view *DriverView) error {
			moments = append(moments, view.Moment)
			sessions := view.w.currentSessions()
			if sessions == nil {
				return fmt.Errorf("%s did not retain the final live population", view.Moment)
			}
			sessions.mu.Lock()
			live := len(sessions.specs)
			sessions.mu.Unlock()
			if live != 3 {
				return fmt.Errorf("%s retained %d live sessions, want three", view.Moment, live)
			}
			claim, err := view.w.readRoleClaim(ctx, scheduleRoleID(0))
			if err != nil || !claim.Found || claim.Holder != scheduleSessionID(1) {
				return fmt.Errorf("%s lost the final initial claim: %+v (%v)", view.Moment, claim, err)
			}
			return nil
		})
	}
	if err := driver.prepared(); err != nil {
		t.Fatal(err)
	}
	schedule := profileTransitionSchedule([]int{0, 1, 2}, []ProfileRole{{ID: 0, Session: 1}})
	if err := rig.step(t, schedule, true); err != nil {
		t.Fatal(err)
	}
	rig.work.publishSettle()
	for _, moment := range []DriverMoment{MomentProducersStopped, MomentBeforeEndStop} {
		if err := rig.work.moment(rig.ctx, moment, ""); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(moments, []DriverMoment{MomentProducersStopped, MomentBeforeEndStop}) || len(rig.releaseEvents(t)) != 0 {
		t.Fatalf("final hooks=%v, initial role was released early", moments)
	}
}
