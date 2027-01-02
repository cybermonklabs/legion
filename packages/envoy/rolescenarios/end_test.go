package rolescenarios

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

type diesBefore struct{ roleservice.Notices }

var errDied = errors.New("the replica died")

func (diesBefore) Store(context.Context, string, string, []byte) error { return errDied }

// The first message waits for 72 hours. One replica dies before it can tell the sender, and the other one
// tells it once. The next holder comes an hour later, more than 72 hours after the release and after a
// clean-up of the leases.
func TestAnUnreadMessageEndsInTheOpen(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sender, a := r.agent("ses_sender").by, r.agent("ses_a").holds()
	r.sent(sender, "one")
	r.clock.Pass(time.Hour)
	a.beat()
	if got := a.release(native.RoleReleaseModeRelease); got != native.RoleEndResultDone {
		t.Fatalf("a release hears %s", got)
	}
	r.clock.Pass(time.Hour)
	r.sent(sender, "two")
	dying := r.replica(func(stores roleservice.Stores) roleservice.Stores {
		stores.Notices = diesBefore{stores.Notices}
		return stores
	})
	r.clock.Pass(70*time.Hour - time.Minute)
	r.pass()
	if n := r.inMailbox(); n != 2 {
		t.Fatalf("a minute before the first message is 72 hours old, the mailbox holds %d copies", n)
	}
	r.clock.Pass(2 * time.Minute)
	if err := dying.engine.Pass(t.Context()); err == nil {
		t.Error("a pass that cannot tell a sender counts as whole")
	}
	if n := r.inMailbox(); n != 2 {
		t.Fatalf("a message ended before its sender was told: %d copies are left", n)
	}
	r.pass()
	r.pass()
	if n := r.inMailbox(); n != 1 {
		t.Errorf("%d copies are left, want the younger one", n)
	}
	if notices := r.noticesFor("ses_sender", "one"); len(notices) != 1 {
		t.Errorf("the sender of the first message reads %q", notices)
	}
	if notices := r.noticesFor("ses_sender", "two"); len(notices) != 0 {
		t.Errorf("the sender of the second message reads %q", notices)
	}
	if got := r.send(sender, reviewer, "one", "one"); got.Outcome != rolelease.SendEnded || got.Reason != rolelease.EndExpired {
		t.Errorf("the same send again hears %+v", got)
	}

	r.clock.Pass(time.Hour)
	r.pass()
	b := r.agent("ses_b").holds()
	if b.reads(); b.gapAt == 0 {
		t.Error("the next holder does not hear of the gap")
	}
}

func TestARefusedMessageEndsInTheOpen(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sender, a := r.agent("ses_sender").by, r.agent("ses_a").holds()
	r.sent(sender, "one")
	r.sent(sender, "two")
	copies := a.reads()
	dying := r.replica(func(stores roleservice.Stores) roleservice.Stores {
		stores.Notices = diesBefore{stores.Notices}
		return stores
	})
	r.onlyThrough(dying, func() {
		if got := a.triesToRefuse(copies[0]); got.Result != native.RoleEndResultUnavailable {
			t.Errorf("a refusal whose notice was not stored hears %+v", got)
		}
	})
	if got := a.reads(); len(got) != 1 || got[0].Copy != copies[1].Copy {
		t.Fatalf("then the holder reads %d copies, want only the one that it did not refuse", len(got))
	}
	for range 2 {
		if got := a.refuses(copies[0]); got != native.RoleEndResultDone {
			t.Errorf("a refusal hears %s", got)
		}
	}
	notices := r.noticesFor("ses_sender", "one")
	if len(notices) != 1 || !strings.Contains(notices[0], "refused") && !strings.Contains(notices[0], "did not take") {
		t.Errorf("the sender reads %q", notices)
	}
	if got := r.send(sender, reviewer, "one", "one"); got.Outcome != rolelease.SendEnded || got.Reason != rolelease.EndRefused {
		t.Errorf("the same send again hears %+v", got)
	}
	if got := a.handles(); len(got) != 1 || got[0] != "two" {
		t.Errorf("the holder handles %q", got)
	}
	r.sent(r.agent("ses_outside", "CORE").by, "three")
	if got := a.refuses(a.reads()[0]); got != native.RoleEndResultDone {
		t.Errorf("a refusal of the message from outside the project hears %s", got)
	}
	if got := r.noticesFor("ses_outside", "three"); len(got) != 1 || len(r.stored("notifications.envoy.notice._.ses_outside")) != 1 {
		t.Errorf("a sender from outside the role's project, a public one, reads %q, want one notice, of no project", got)
	}
}
