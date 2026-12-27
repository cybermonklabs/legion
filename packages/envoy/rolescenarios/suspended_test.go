package rolescenarios

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestASuspendedHolderKeepsItsRoles(t *testing.T) {
	r := newRig(t)
	a, b := r.agent("ses_a").holds(), r.agent("ses_b")
	epoch := a.epoch
	rolestoretest.Mark(t, r.admin, "ses_a", "actor-1", 1, 1, []string{"ACME"})
	for _, age := range []time.Duration{0, 299 * time.Second, 2 * time.Second, time.Hour, 48 * time.Hour} {
		r.clock.Pass(age)
		b.beat()
		r.pass()
		if got := b.claim(native.RoleClaimModeSoft); got.Result != native.RoleClaimResultRefused || got.Holder == nil || got.Holder.Session != "ses_a" {
			t.Errorf("%v later a soft claim hears %+v", age, got)
		}
	}
	away := native.HolderUnresponsive
	if got := b.claim(native.RoleClaimModeSoft); got.Holder == nil || got.Holder.HolderState != away {
		t.Errorf("a claim names the suspended agent as %+v", got.Holder)
	}
	if got := b.asks(); got.Holder == nil || got.Holder.HolderState != away {
		t.Errorf("the question who holds the role names it as %+v", got.Holder)
	}
	if got := r.send(daemon, reviewer, "from a daemon", "from a daemon"); got.Reason != rolelease.SendHolderLapsed || got.Holder == nil || got.Holder.State != away {
		t.Errorf("a refused send names it as %+v", got.Holder)
	}
	rolestoretest.Put(t, r.admin, native.MarksBucket, native.MarkRecordKeyPrefix+"ses_a", []byte("{}"))
	claim := native.RoleClaimRequest{Role: reviewer.Name, Project: reviewer.Project, ClientInstanceID: b.process, Mode: native.RoleClaimModeSoft}
	if got := r.engine().Claim(testwait.Context(t), b.by, claim); got.Result != native.RoleClaimResultUnavailable {
		t.Errorf("while the mark cannot be read a soft claim hears %+v", got)
	}
	question := native.RoleLeaseReadRequest{Role: reviewer.Name, Project: reviewer.Project}
	if got, err := r.engine().ReadHolder(testwait.Context(t), b.by, question); err != nil || got.Result != native.LeaseResultUnavailable {
		t.Errorf("while the mark cannot be read the question who holds the role hears %+v, %v", got, err)
	}
	rolestoretest.Mark(t, r.admin, "ses_a", "actor-1", 1, 1, []string{"ACME"})
	a.beat()
	if got := a.asks(); got.Holder == nil || got.Holder.Session != "ses_a" || got.HolderEpoch != epoch {
		t.Errorf("the resumed agent asks who holds the role and hears %+v", got)
	}
	if got := b.claim(native.RoleClaimModeHard); got.Result != native.RoleClaimResultHeld || got.HolderEpoch <= epoch {
		t.Errorf("a hard claim hears %+v", got)
	}
}

// The owner of the session learns of mail and of its absence. A message that the mark may not see does
// neither.
func TestASuspendedHolderIsWoken(t *testing.T) {
	r := newRig(t)
	r.privateProjects("CORE")
	a, sender := r.agent("ses_a").holds(), r.agent("ses_sender", "ACME", "CORE").by
	r.sent(sender, "before the mark")
	rolestoretest.Mark(t, r.admin, "ses_a", "actor-1", 1, 1, []string{"ACME"})

	r.sent(sender, "after the mark, while the agent is present")
	if wakes := r.ownerHears("marked_mail"); len(wakes) != 1 {
		t.Fatalf("the owner hears of a message while the agent is still present in %q", wakes)
	}
	r.pass()
	before := len(r.ownerHears("marked_mail"))
	if got := r.ownerHears("nonewaits"); len(got) != 0 {
		t.Errorf("with mail in the mailbox the owner hears that none waits: %q", got)
	}
	if got := a.handles(); len(got) != 2 {
		t.Fatalf("the agent handles %q before it stops", got)
	}
	r.pass()
	r.pass()
	if got := r.ownerHears("nonewaits"); len(got) != 1 || !strings.Contains(got[0], `"ses_a"`) || !strings.Contains(got[0], `"actor-1"`) {
		t.Errorf("the owner hears that none waits in %q, want once", got)
	}

	r.clock.Pass(2 * time.Hour)
	r.dispatches("a secret of CORE", issueEvent(t, "CORE", "a secret of CORE"))
	r.pass()
	if got := r.ownerHears("marked_mail"); len(got) != before {
		t.Errorf("a message that the mark may not see wakes the owner: %q", got)
	}
	r.sent(sender, "for the suspended agent")
	wakes := r.ownerHears("marked_mail")
	if len(wakes) != before+1 {
		t.Fatalf("the owner hears of the mail in %q, want one more wake", wakes)
	}
	for range 2 {
		r.pass()
	}
	if got := r.ownerHears("marked_mail"); len(got) != before+1 {
		t.Errorf("in the same hour the owner hears %d wakes", len(got))
	}
	r.clock.Pass(time.Hour)
	r.pass()
	if got := r.ownerHears("marked_mail"); len(got) != before+2 {
		t.Errorf("in the next hour the owner has %d wakes, want one more", len(got))
	}
	for _, wake := range wakes {
		var fields map[string]map[string]any
		if err := json.Unmarshal([]byte(strings.Replace(wake, `"v":1,`, "", 1)), &fields); err != nil {
			t.Fatal(err)
		}
		if keys := fields["marked_mail"]; len(keys) != 2 || keys["session"] != "ses_a" || strings.Contains(wake, "reviewer") || strings.Contains(wake, "ACME") {
			t.Errorf("a wake holds %s", wake)
		}
	}
	r.wakesInTime(sender)
}

// wakesInTime sends 1,000 messages to the suspended agent, eight at a time, and compares when each was
// stored with when its wake was.
func (r *rig) wakesInTime(sender rolelease.Caller) {
	r.t.Helper()
	const messages, atOnce = 1000, 8
	before := len(r.stored(rolestoretest.MarkLane))
	var senders sync.WaitGroup
	for first := range atOnce {
		senders.Go(func() {
			for i := first; i < messages; i += atOnce {
				r.sent(sender, fmt.Sprintf("in time %04d", i))
			}
		})
	}
	senders.Wait()
	var late []time.Duration
	for _, m := range r.stored(rolestoretest.MarkLane)[before:] {
		meta, err := m.Metadata()
		if err != nil {
			r.t.Fatal(err)
		}
		wake, err := native.DecodeLaneMessage(m.Data)
		if err != nil || wake.MarkedMail == nil {
			r.t.Fatalf("the owner's lane holds %s, %v", m.Data, err)
		}
		late = append(late, r.clock.of(meta.Timestamp).Sub(wake.MarkedMail.OldestWaitingAt))
	}
	if len(late) != messages {
		r.t.Fatalf("%d messages leave %d wakes", messages, len(late))
	}
	slices.Sort(late)
	if p99 := late[messages*99/100]; p99 > 2*time.Second {
		r.t.Errorf("a wake is stored %v after its message at the 99th percentile, want 2s at most", p99)
	}
}

// ownerHears gives the messages of this kind on the owner's lane.
func (r *rig) ownerHears(kind string) []string {
	r.t.Helper()
	var bodies []string
	for _, m := range r.stored(rolestoretest.MarkLane) {
		if strings.Contains(string(m.Data), `"`+kind+`"`) {
			bodies = append(bodies, string(m.Data))
		}
	}
	return bodies
}

// An agent that is stopped with mail is woken by the report that the Legion daemons read: once an hour
// while the mail waits, and again when it woke and crashed.
func TestAStoppedHolderIsWoken(t *testing.T) {
	r := newRig(t)
	a, sender := r.agent("ses_a"), r.agent("ses_sender").by
	a.role = rolelease.Role{Project: "ACME", Name: "legion-acme-acme-12-architect"}
	a.holds()
	r.clock.Pass(301 * time.Second)
	if got := r.send(sender, a.role, "one", "one"); got.Result != rolelease.SendStored {
		t.Fatalf("the send hears %+v", got)
	}
	reports := func() []string {
		var ids []string
		for _, m := range r.stored(bus.LegionWakeTopic) {
			if !strings.Contains(string(m.Data), a.role.Key()) || strings.Contains(string(m.Data), `"one"`) {
				t.Errorf("a report holds %s", m.Data)
			}
			ids = append(ids, m.Header.Get("Nats-Msg-Id"))
		}
		return ids
	}
	if got := reports(); len(got) != 1 {
		t.Fatalf("the send leaves %d reports", len(got))
	}
	r.pass()
	r.clock.Pass(time.Hour)
	r.pass()
	if got := reports(); len(got) != 2 {
		t.Errorf("an hour later there are %d reports, want 2", len(got))
	}
	a.beat()
	r.clock.Pass(301 * time.Second)
	r.pass()
	got := reports()
	if len(got) != 3 || len(slices.Compact(slices.Sorted(slices.Values(got)))) != 3 {
		t.Errorf("after the agent woke and crashed the reports are %q", got)
	}
}
