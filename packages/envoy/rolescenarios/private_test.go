package rolescenarios

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

func issueEvent(t *testing.T, project, title string, blockedBy ...string) string {
	t.Helper()
	key := project + "-1"
	event := model.Event{
		ID: 41, IssueKey: &key, Project: project, Seq: 7, Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Notify: true, CreatedAt: time.Now().UTC(),
		Payload: model.IssueEventPayload{Issue: model.Issue{Key: key, Title: title, Status: "todo", BlockedBy: blockedBy}},
	}
	payload, err := json.Marshal(struct {
		model.Event
		Quiet bool `json:"quiet"`
	}{Event: event})
	if err != nil {
		t.Fatal(err)
	}
	return string(payload)
}

func (r *rig) dispatches(id, payload string) {
	r.t.Helper()
	r.dispatchesTo(reviewer, id, payload)
}

func (r *rig) dispatchesTo(role rolelease.Role, id, payload string) {
	r.t.Helper()
	if got := r.send(r.dispatch, role, id, payload); got.Outcome != rolelease.SendDelivered && got.Outcome != rolelease.SendStored {
		r.t.Fatalf("Dispatch sends %s and hears %+v", id, got)
	}
}

func holdsWord(copies []native.RoleMailCopy, word string) []bool {
	var holds []bool
	for _, c := range copies {
		holds = append(holds, strings.Contains(c.Body, word))
	}
	return holds
}

func TestARoleMessageOfAPrivateProjectStaysPrivate(t *testing.T) {
	t.Parallel()
	t.Run("its projects cannot be read", nobodySeesWhatNobodyCanPlace)
	r := newRig(t)
	r.privateProjects("PRIV")
	a, insider := r.agent("ses_a").holds(), r.agent("ses_insider", "ACME", "LATE", "PRIV")
	pushed := r.pushesTo(a)

	r.dispatches("event-1", issueEvent(t, "ACME", "public one"))
	testwait.Receive(t, "the push of a public event", pushed)
	r.dispatches("event-2", issueEvent(t, "PRIV", "secret one"))
	r.dispatches("event-3", issueEvent(t, "ACME", "public two", "PRIV-2", "ACME-3"))
	copies := a.reads()
	if got := holdsWord(copies, "public"); !slices.Equal(got, []bool{true, true}) {
		t.Fatalf("a holder outside PRIV reads %d copies: %v", len(copies), got)
	}
	if body := copies[1].Body; strings.Contains(body, "PRIV") || !strings.Contains(body, "ACME-3") {
		t.Errorf("a public event that names a private issue reads %s", body)
	}
	for _, c := range copies {
		a.receipt(c)
	}
	hidden := r.copyIDs()
	if len(hidden) != 1 {
		t.Fatalf("%d copies are left, want the private one", len(hidden))
	}
	if got := a.receipt(native.RoleMailCopy{Copy: hidden[0], Seq: copies[0].Seq + 1}); got != native.RoleEndResultDone || r.inMailbox() != 1 {
		t.Errorf("a receipt for a copy that its holder may not see hears %s and leaves %d copies", got, r.inMailbox())
	}
	a.takes(pushed)
	r.pass()
	if n := a.takes(pushed); n != 0 {
		t.Errorf("%d pushes tell the holder of a message that it may not see", n)
	}

	r.dispatches("event-4", issueEvent(t, "LATE", "secret three"))
	testwait.Receive(t, "the push of a project that is still public", pushed)
	if got := a.reads(); len(got) != 1 {
		t.Errorf("the holder reads %d copies of a project that is still public, want 1", len(got))
	}
	r.privateProjects("PRIV", "LATE")
	a.takes(pushed)
	if got := a.reads(); len(got) != 0 {
		t.Errorf("after the project turned private the holder reads %+v", got)
	}
	r.pass()
	if n := a.takes(pushed); n != 0 {
		t.Errorf("after the project turned private %d pushes tell the holder of its message", n)
	}

	event := issueEvent(t, "ACME", "secret two")
	marked := func(role string) func(*native.RoleSendRequest) {
		return func(ask *native.RoleSendRequest) {
			ask.Envelope = fmt.Appendf(nil, `{"event_id":%q,"source":"dispatch","source_event_id":"41","topic":"notifications.role.ACME.reviewer","dedupe_key":%[1]q,"issued_at":1,"payload_summary":"s","trace_id":"t","payload":%q%s}`, ask.PublicationID, event, role)
		}
	}
	r.sent(r.dispatch, "the lane is public and the mark is not", marked(`,"role":"PRIV.reviewer"`))
	r.sent(r.dispatch, "nobody can say", marked(`,"role":"ACME.reviewer","role":"PRIV.reviewer"`))
	if got := a.reads(); len(got) != 0 {
		t.Errorf("a holder outside PRIV reads %+v", got)
	}

	outsider := r.agent("ses_outsider", "CORE")
	outsider.beat()
	outsider.asks()
	rolestoretest.Private(t, r.admin, "PRIV", "LATE", "ACME")
	r.onlyThrough(r.replica(), func() {
		if got := outsider.triesToAsk(); got.Result != native.LeaseResultNotAllowed {
			t.Errorf("on a new connection, which knows no list from before, it hears %+v", got)
		}
	})
	r.forgetProjects()
	if got := outsider.claim(native.RoleClaimModeHard); got.Reason != native.RoleClaimRefusalNotAllowed || got.Holder != nil {
		t.Errorf("a session outside the role's project claims it and hears %+v", got)
	}
	outsider.epoch = a.epoch
	if got := outsider.page(0); got.Result != native.RoleCatchupResultNotAllowed {
		t.Errorf("it reads and hears %+v", got)
	}
	if got := outsider.asks(); got.Result != native.LeaseResultNotAllowed || got.Holder != nil {
		t.Errorf("it asks who holds the role and hears %+v", got)
	}
	insider.beat()
	insider.epoch = a.epoch
	if got := insider.page(0); got.Result != native.RoleCatchupResultSuperseded {
		t.Errorf("a session that states another one's epoch reads and hears %+v", got)
	}
	if got := insider.receipt(native.RoleMailCopy{Copy: hidden[0], Seq: copies[0].Seq + 1}); got != native.RoleEndResultSuperseded || r.inMailbox() != 4 {
		t.Errorf("its receipt hears %s and leaves %d copies, want 4", got, r.inMailbox())
	}
	if got, err := insider.asksForAll(); err == nil {
		t.Errorf("a session asks for the list of all holders and hears %s", got.Data)
	}
	if got := insider.claim(native.RoleClaimModeHard); got.Result != native.RoleClaimResultHeld {
		t.Fatalf("a session of both projects claims the role and hears %+v", got)
	}
	if got := holdsWord(insider.reads(), "secret"); !slices.Equal(got, []bool{true, true, true}) || r.inMailbox() != 4 {
		t.Errorf("a holder that sees PRIV reads %v, and the mailbox holds %d copies", got, r.inMailbox())
	}

	r.clock.Pass(301 * time.Second)
	r.pass()
	for _, lane := range []string{bus.LegionWakeTopic, contracts.LegionWakeSubject("*")} {
		if got := r.stored(lane); len(got) != 0 {
			t.Errorf("mail of a private role leaves %d messages on %s", len(got), lane)
		}
	}
	wakes := r.stored("private.ACME." + contracts.LegionWakeSubject("acme"))
	if len(wakes) != 1 || strings.Contains(string(wakes[0].Data), "secret") || strings.Contains(string(wakes[0].Data), "PRIV") {
		t.Errorf("the project's own lane holds %d wakes, or one with too much in it", len(wakes))
	}

	before, after := r.agent("ses_late", "ACME"), r.agent("ses_late", "CORE")
	for _, late := range []*agent{before, after, insider, outsider} {
		late.role.Name = "planner"
	}
	before.holds()
	if got := after.claim(native.RoleClaimModeSoft); got.Reason != native.RoleClaimRefusalNotAllowed || got.Holder != nil {
		t.Errorf("a holder whose token lost the project claims again and hears %+v", got)
	}
	got := after.asks()
	if got.Holder == nil || got.Holder.Session != "ses_late" || got.HolderEpoch != before.epoch {
		t.Fatalf("it asks who holds the role and hears %+v with %+v", got, got.Holder)
	}
	after.epoch = got.HolderEpoch
	if got := after.page(0); got.Result != native.RoleCatchupResultNotAllowed {
		t.Errorf("it reads and hears %+v", got)
	}
	if got := outsider.asks(); got.Result != native.LeaseResultNotAllowed || got.Holder != nil {
		t.Errorf("another session without the project asks and hears %+v", got)
	}
	if got := after.release(native.RoleReleaseModeRelease); got != native.RoleEndResultDone {
		t.Errorf("it releases the role and hears %s", got)
	}
	if got := insider.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld {
		t.Errorf("then a soft claim of another session hears %+v", got)
	}
}

func nobodySeesWhatNobodyCanPlace(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	architect := rolelease.Role{Project: "ACME", Name: "legion-acme-acme-12-architect"}
	r.dispatchesTo(architect, "event-1", strings.Replace(issueEvent(t, "ACME", "secret"), `"project":"ACME"`, `"project":"PRIV"`, 1))
	r.pass()
	if n := r.wakes(architect); n != 0 {
		t.Errorf("a role without a holder is woken %d times for it", n)
	}

	a := r.agent("ses_a", "ACME", "PRIV")
	a.role = architect
	a.holds()
	pushed := r.pushesTo(a)
	r.pass()
	if n := a.takes(pushed); n != 0 {
		t.Errorf("%d pushes tell the holder of it", n)
	}
	r.dispatchesTo(architect, "event-2", issueEvent(t, "ACME", "public"))
	copies := a.reads()
	if got := holdsWord(copies, "public"); !slices.Equal(got, []bool{true}) {
		t.Fatalf("a holder that sees both projects reads %v, want the event after it alone", got)
	}
	a.receipt(copies[0])

	r.clock.Pass(72*time.Hour + time.Minute)
	r.pass()
	if n := r.inMailbox(); n != 0 {
		t.Errorf("after 72 hours the mailbox holds %d copies", n)
	}
	if told := r.dispatchTakes(); !slices.Equal(told, []string{"event-1 to " + architect.Name + ": expired"}) {
		t.Errorf("Dispatch is told %q", told)
	}

	rolestoretest.Delete(t, r.admin, topology.KeptNoticesStream)
	r.dispatchesTo(architect, "event-3", issueEvent(t, "ACME", "public"))
	r.clock.Pass(72*time.Hour + time.Minute)
	for i, p := range r.replicas {
		before := string(p.series.Text(wholePass))
		if err := p.engine.Pass(testwait.Context(t)); err == nil || string(p.series.Text(wholePass)) != before {
			t.Errorf("a pass of replica %d that cannot tell Dispatch counts as whole (%v)", i, err)
		}
	}
	if n := r.inMailbox(); n != 1 {
		t.Errorf("a message ended before Dispatch was told: %d copies are left", n)
	}
	rolestoretest.MakeKeptNotices(t, r.cluster, r.admin)
	r.pass()
	if told := r.dispatchTakes(); !slices.Equal(told, []string{"event-3 to " + architect.Name + ": expired"}) || r.inMailbox() != 0 {
		t.Errorf("once its stream is back, Dispatch is told %q, and %d copies are left", told, r.inMailbox())
	}
}

const wholePass = "envoy_role_service_pass_completed_timestamp_seconds"

// dispatchTakes takes every notice of the stream by Dispatch's own client and durable.
func (r *rig) dispatchTakes() (told []string) {
	r.t.Helper()
	js, err := r.admin.JetStream()
	if err != nil {
		r.t.Fatal(err)
	}
	info, err := js.StreamInfo(topology.KeptNoticesStream)
	if err != nil {
		r.t.Fatal(err)
	}
	client, err := bus.Connect(r.cluster.URLs())
	if err != nil {
		r.t.Fatal(err)
	}
	defer client.Close()
	testwait.Eventually(r.t, "Dispatch takes every notice", func() bool {
		taken, _ := client.TakeKeptNotices(testwait.Context(r.t), 20)
		for _, m := range taken {
			var notice struct {
				bus.KeptCopyExpiry
				FinalReason string `json:"final_reason"`
			}
			if err := json.Unmarshal(m.Data, &notice); err != nil {
				r.t.Fatalf("Dispatch takes %s: %v", m.Data, err)
			}
			if !roles.Valid(notice.Role) || m.Subject != bus.KeptNoticeExpiredSubject(notice.Role) {
				r.t.Errorf("Dispatch passes over a notice of role %q on %s", notice.Role, m.Subject)
			}
			told = append(told, notice.EventID+" to "+notice.Role+": "+notice.FinalReason)
		}
		return len(told) >= int(info.State.Msgs)
	})
	return told
}

// While nobody can say whether a project is public, a message that needs the answer waits, and the later
// ones wait behind it.
func TestAMessageWaitsUntilSomebodyKnowsItsProject(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a := r.agent("ses_a").holds()
	r.dispatches("event-1", issueEvent(t, "ACME", "first"))
	r.dispatches("event-2", issueEvent(t, "CORE", "second"))
	r.dispatches("event-3", issueEvent(t, "ACME", "third"))
	rolestoretest.Drop(t, r.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey)
	r.forgetProjects()
	page := a.page(0)
	if len(page.Copies) != 1 || page.More || !strings.Contains(page.Copies[0].Body, "first") {
		t.Fatalf("without the list of private projects the holder reads %+v", page)
	}
	stranger := r.agent("ses_a", "CORE")
	stranger.epoch = a.epoch
	if got := stranger.triesToRead(0); got.Result != native.RoleCatchupResultUnavailable {
		t.Errorf("a holder whose own project needs the list hears %+v", got)
	}
	r.privateProjects()
	for _, holder := range []*agent{a, stranger} {
		if got := holder.reads(); len(got) != 3 {
			t.Errorf("then a session of %s reads %d copies, want 3", holder.by.scope.Projects, len(got))
		}
	}
}

func (a *agent) asksForAll() (*nats.Msg, error) {
	a.r.t.Helper()
	request, err := native.EncodeRoleHoldersRequest(native.RoleHoldersRequest{})
	if err != nil {
		a.r.t.Fatal(err)
	}
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &a.by.scope})
	if err != nil {
		a.r.t.Fatal(err)
	}
	return a.by.conn.RequestMsg(&nats.Msg{
		Subject: native.RoleServicePrefix + "holders.session." + a.by.identity + "." + a.by.context,
		Header:  nats.Header{native.RoleAuthorityHeader: {string(authority)}}, Data: request,
	}, answerWait)
}

func (r *rig) copyIDs() []string {
	r.t.Helper()
	js, err := r.admin.JetStream()
	if err != nil {
		r.t.Fatal(err)
	}
	var ids []string
	for n := range topology.RoleMailStreams {
		info, err := js.StreamInfo(n.Name(), &nats.StreamInfoRequest{SubjectsFilter: ">"})
		if err != nil {
			r.t.Fatal(err)
		}
		for subject := range info.State.Subjects {
			ids = append(ids, subject[strings.LastIndex(subject, ".")+1:])
		}
	}
	return ids
}
