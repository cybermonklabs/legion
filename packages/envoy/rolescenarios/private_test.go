package rolescenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

func issueEvent(t *testing.T, project, title string, blockedBy ...string) string {
	t.Helper()
	data, err := os.ReadFile("../cmd/listener/testdata/dispatch-frames.json")
	if err != nil {
		t.Fatal(err)
	}
	var written struct {
		Events map[string]string `json:"events"`
	}
	if err := json.Unmarshal(data, &written); err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(written.Events["an issue's change, as the outbox publishes it"]), &event); err != nil {
		t.Fatal(err)
	}
	key, issue := project+"-1", event["payload"].(map[string]any)
	event["project"], event["issue_key"] = project, key
	issue["key"], issue["title"], issue["blocked_by"] = key, title, blockedBy
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return string(payload)
}

func (r *rig) dispatches(id, payload string) {
	r.t.Helper()
	if got := r.send(r.dispatch, reviewer, id, payload); got.Outcome != rolelease.SendDelivered && got.Outcome != rolelease.SendStored {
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

// TestALimitedMemberSeesTheProjectsOfItsTokenAlone has no private project: what a limited member does not see here,
// a full one does.
func TestALimitedMemberSeesTheProjectsOfItsTokenAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a := r.agentOfMember(native.TokenMemberLimited, lovelace, "ses_a", "ACME").holds()
	pushed := r.pushesTo(a)

	r.dispatches("event-1", issueEvent(t, "CORE", "of another project"))
	r.dispatches("event-2", issueEvent(t, "ACME", "of its own", "CORE-2", "ACME-3"))
	testwait.Receive(t, "the push of its own project's event", pushed)
	copies := a.reads()
	if len(copies) != 1 || !strings.Contains(copies[0].Body, "of its own") || !strings.Contains(copies[0].Body, "ACME-3") || strings.Contains(copies[0].Body, "CORE") {
		t.Errorf("a limited holder reads %+v, want the event of its own project without the issue of the other", copies)
	}
	for _, c := range copies {
		a.receipt(c)
	}
	a.takes(pushed)
	r.pass()
	if n := a.takes(pushed); n != 0 {
		t.Errorf("%d more pushes tell the holder of a message that it does not see", n)
	}

	neighbour := r.agentOfMember(native.TokenMemberLimited, lovelace, "ses_neighbour", "ACME")
	neighbour.beat()
	if got := neighbour.asks(); got.Result != native.LeaseResultNoLease {
		t.Errorf("another limited session of the role's project asks who holds the role and hears %+v", got)
	}
	if got := neighbour.claim(native.RoleClaimModeSoft); got.Reason != native.RoleClaimRefusalHeldByOther || got.Holder != nil {
		t.Errorf("it claims the role and hears %+v, want that another session holds it", got)
	}
	if got := r.send(neighbour.by, reviewer, "of-a-neighbour", "a word"); got.Outcome != rolelease.SendDelivered || got.Holder != nil {
		t.Errorf("it writes to the role and hears %+v, want a delivery that names no holder", got)
	}
	if got := a.asks(); got.Holder == nil || got.Holder.Session != "ses_a" {
		t.Errorf("the holder asks who holds the role and hears %+v, want itself", got)
	}

	for member, want := range map[string]native.LeaseResult{native.TokenMemberLimited: native.LeaseResultNotAllowed, native.TokenMemberFull: native.LeaseResultLease} {
		wantSent := native.RoleSendAnswer{Outcome: rolelease.SendRefused, Reason: rolelease.SendNotInProject}
		if member == native.TokenMemberFull {
			wantSent = native.RoleSendAnswer{Outcome: rolelease.SendDelivered}
		}
		outsider := r.agentOfMember(member, lovelace, "ses_"+member, "CORE")
		outsider.beat()
		if got := outsider.asks(); got.Result != want || (got.Holder != nil) != (want == native.LeaseResultLease) {
			t.Errorf("a %s member of another project asks who holds the role and hears %+v, want %s", member, got, want)
		}
		if got := outsider.claim(native.RoleClaimModeSoft); (got.Reason == native.RoleClaimRefusalNotAllowed) != (member == native.TokenMemberLimited) {
			t.Errorf("a %s member of another project claims the role and hears %+v", member, got)
		}
		if got := r.send(outsider.by, reviewer, "of-a-"+member+"-member", "a word"); got.Outcome != wantSent.Outcome || got.Reason != wantSent.Reason {
			t.Errorf("a %s member of another project writes to the role and hears %+v, want %+v", member, got, wantSent)
		}
	}

	if got := a.release(native.RoleReleaseModeHandBack); got != native.RoleEndResultDone {
		t.Errorf("a hand-back hears %s", got)
	}
	if got := neighbour.triesToClaim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultUnavailable || got.Holder != nil {
		t.Errorf("another limited session claims the role that was handed back and hears %+v, want to try again", got)
	}
	r.clock.Pass(301 * time.Second)
	a.beat()
	if got := neighbour.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultHeld {
		t.Errorf("it claims the role once that is free and hears %+v", got)
	}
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
	for _, row := range []struct{ id, marks, hears string }{
		{"the lane is public and the mark is not", `,"role":"PRIV.reviewer"`, "the envelope's role is not role"},
		{"the mark stands twice, the private one last", `,"role":"ACME.reviewer","role":"PRIV.reviewer"`, "the envelope's role is not role"},
		{"the mark stands twice, the private one first", `,"role":"PRIV.reviewer","role":"ACME.reviewer"`, "the envelope states a field in two ways"},
	} {
		refused := r.asksToSend(r.dispatch, r.request(r.dispatch, reviewer, row.id, row.id, marked(row.marks)))
		if refused.Header.Get(micro.ErrorCodeHeader) != "400" || !strings.HasPrefix(refused.Header.Get(micro.ErrorHeader), row.hears) || r.inMailbox() != 2 {
			t.Errorf("a send whose envelope names another project's role (%s) hears %v %q and leaves %d copies, want a 400 with %q and 2", row.id, refused.Header, refused.Data, r.inMailbox(), row.hears)
		}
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
	if got := insider.receipt(native.RoleMailCopy{Copy: hidden[0], Seq: copies[0].Seq + 1}); got != native.RoleEndResultSuperseded || r.inMailbox() != 2 {
		t.Errorf("its receipt hears %s and leaves %d copies, want 2", got, r.inMailbox())
	}
	if got, err := insider.asksForAll(); err == nil {
		t.Errorf("a session asks for the list of all holders and hears %s", got.Data)
	}
	if got := insider.claim(native.RoleClaimModeHard); got.Result != native.RoleClaimResultHeld {
		t.Fatalf("a session of both projects claims the role and hears %+v", got)
	}
	if got := holdsWord(insider.reads(), "secret"); !slices.Equal(got, []bool{true, true}) || r.inMailbox() != 2 {
		t.Errorf("a holder that sees PRIV reads %v, and the mailbox holds %d copies", got, r.inMailbox())
	}

	r.clock.Pass(301 * time.Second)
	r.pass()
	for _, lane := range []string{bus.LegionWakeTopic, contracts.LegionWakeSubject("*")} {
		if got := r.stored(lane); len(got) != 0 {
			t.Errorf("mail of a private role leaves %d messages on %s", len(got), lane)
		}
	}
	wakes := r.stored("private.ACME." + bus.LegionWakeTopic)
	if len(wakes) != 1 || strings.Contains(string(wakes[0].Data), "secret") || strings.Contains(string(wakes[0].Data), "PRIV") {
		t.Errorf("the project's own lane holds %d wakes, or one with too much in it", len(wakes))
	}
}

func nobodySeesWhatNobodyCanPlace(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.dispatches("event-1", strings.Replace(issueEvent(t, "ACME", "secret"), `"project":"ACME"`, `"project":"PRIV"`, 1))
	r.pass()
	if n := r.wakes(reviewer); n != 0 {
		t.Errorf("a role without a holder is woken %d times for it", n)
	}

	a := r.agent("ses_a", "ACME", "PRIV").holds()
	pushed := r.pushesTo(a)
	r.pass()
	if n := a.takes(pushed); n != 0 {
		t.Errorf("%d pushes tell the holder of it", n)
	}
	r.dispatches("event-2", issueEvent(t, "ACME", "public"))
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
	notices := r.stored(bus.KeptExpiredSubject(reviewer.Key()))
	if len(notices) != 1 || !strings.Contains(string(notices[0].Data), `"event_id":"event-1"`) {
		t.Errorf("Dispatch is told %d times, or of another event", len(notices))
	}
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
	if len(page.Copies) != 1 || !page.More || !strings.Contains(page.Copies[0].Body, "first") {
		t.Fatalf("without the list of private projects the holder reads %+v", page)
	}
	if got := a.triesToRead(page.Next); got.Result != native.RoleCatchupResultUnavailable {
		t.Errorf("the holder reads on and hears %+v, want unavailable", got)
	}
	stranger := r.agent("ses_a", "CORE")
	stranger.epoch = a.epoch
	if got := stranger.triesToRead(0); got.Result != native.RoleCatchupResultUnavailable {
		t.Errorf("a holder whose own project needs the list hears %+v", got)
	}
	r.privateProjects()
	if rest := a.readsAfter(page.Next); len(rest) != 2 || !strings.Contains(rest[0].Body, "second") || !strings.Contains(rest[1].Body, "third") {
		t.Errorf("then the holder reads on and gets %+v, want the second message and the third", rest)
	}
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
		Header:  nats.Header{rolecaller.AuthorityHeader: {string(authority)}}, Data: request,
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
