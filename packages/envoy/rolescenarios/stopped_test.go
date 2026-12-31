package rolescenarios

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

// An agent that is stopped with mail is woken by the report that the Legion daemons read: once an hour
// while the mail waits, and again when it woke and crashed.
func TestAStoppedHolderIsWoken(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	a, sender := r.agent("ses_a"), r.agent("ses_sender").by
	a.role = rolelease.Role{Project: "ACME", Name: "legion-acme-acme-12-architect"}
	a.holds()
	r.clock.Pass(301 * time.Second)
	if got := r.send(sender, a.role, "one", "one"); got.Outcome != rolelease.SendStored {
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
	testwait.Until(t, "the report of the send", func() ([]string, bool) {
		got := reports()
		return got, len(got) == 1
	})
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
