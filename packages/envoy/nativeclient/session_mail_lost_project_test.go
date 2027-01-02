package nativeclient_test

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

func ofOps(c *native.SessionMailCopy) {
	c.OriginSubject, c.OriginProject = "notifications.ops.one", "OPS"
}

func isTakenAway(c *native.SessionMailCopy) {
	*c = native.SessionMailCopy{
		Session: c.Session, Seq: c.Seq, Before: c.Before, LogID: c.LogID, LogSeq: c.LogSeq, ListSeq: c.ListSeq, MessageID: c.MessageID,
		Kind: native.SessionMailCopyKindProjectRemoved, FirstAt: c.FirstAt, OriginProject: "OPS",
	}
}

func rightsTo(name string, projects ...string) nativeclient.Rights {
	r := rights(name)
	r.Projects, r.NamesProjects = projects, true
	return r
}

func (r *mailRig) hearsOfProjects() (gone []string, missing []nativeclient.MissingMail) {
	for _, w := range r.host.hears(nativeclient.WordProjectGone) {
		gone = append(gone, w.Project)
	}
	_, news := r.host.stored()
	for _, n := range news {
		missing = append(missing, n.Missing...)
	}
	return gone, missing
}

func (r *mailRig) losesOps(renewed nativeclient.Rights) (since time.Time) {
	r.t.Helper()
	both := rightsTo("full", "ACME", "OPS")
	r.config.Rights = both
	r.host.renews = func() { time.AfterFunc(2*time.Second, func() { r.SetRights(renewed) }) }
	isGone := false
	r.host.answersWith(func(g *mailItem) *nativeclient.Answer {
		if g.Text == "one" || g.Text == "two" && !isGone {
			return nil
		}
		return &nativeclient.Handled
	})
	r.svc.with(func() { r.svc.lists, r.svc.hides = 1, true })
	r.signedIn(topicOne)
	r.svc.stores("one")
	r.svc.stores("two", ofOps)
	after(time.Second)
	since = time.Now().Truncate(time.Millisecond).UTC()
	r.svc.stores("", isTakenAway)
	after(100 * time.Millisecond)
	if gone, _ := r.hearsOfProjects(); !slices.Equal(gone, []string{"OPS"}) {
		r.t.Fatalf("the host hears at once that %q are gone, want OPS", gone)
	}
	isGone = true
	r.svc.stores("three", ofOps)
	r.svc.stores("four")
	r.host.nth(2).answer(nativeclient.NotNow)
	after(time.Second)
	r.host.got("one", "two", "four")
	return since
}

func TestSessionMail_RI3_ALostProjectShowsNothingMore(t *testing.T) {
	t.Parallel()
	playsMail(t, "the fresh token lacks it, the program starts anew, and it comes back after an hour", func(t *testing.T, r *mailRig) {
		since := r.losesOps(rightsTo("narrow", "ACME"))
		after(time.Minute)
		r.host.got("one", "two", "four")
		if words := r.host.hears(nativeclient.WordRightsWanted); len(words) != 1 {
			t.Errorf("the host hears %d times that new rights are wanted, want once", len(words))
		}
		r.Session.Close()
		r.start()
		after(time.Hour)
		r.host.answersWith(handlesMail)
		r.host.nth(4).answer(nativeclient.Handled)
		after(time.Minute)
		r.host.got("one", "two", "four", "one")
		lost := nativeclient.MissingMail{Project: "OPS", Since: since}
		gone, missing := r.hearsOfProjects()
		if !slices.Equal(gone, []string{"OPS"}) || !slices.Equal(missing, []nativeclient.MissingMail{lost}) {
			t.Fatalf("the host hears that %q are gone and saves %+v, want OPS and %+v", gone, missing, lost)
		}
		until := time.Now()
		r.SetRights(rightsTo("full", "ACME", "OPS"))
		after(10 * time.Second)
		r.svc.stores("five", ofOps)
		after(time.Second)
		r.host.got("one", "two", "four", "one", "five")
		_, missing = r.hearsOfProjects()
		if last := missing[len(missing)-1]; len(missing) != 2 || last.Project != "OPS" || last.Since != since || last.Until.Before(until) || last.Until.After(until.Add(10*time.Second)) {
			t.Fatalf("the host saves %+v, want the return of OPS once, from %s to %s", missing, since, until)
		}
		r.svc.placeIs(6)
	})
	playsMail(t, "the fresh token has it again", func(t *testing.T, r *mailRig) {
		since := r.losesOps(rightsTo("full", "ACME", "OPS"))
		after(time.Minute)
		r.host.got("one", "two", "four", "two", "three")
		_, missing := r.hearsOfProjects()
		if len(missing) != 2 || missing[0] != (nativeclient.MissingMail{Project: "OPS", Since: since}) || missing[1].Since != since || missing[1].Until.IsZero() {
			t.Fatalf("the host saves %+v, want the loss and the return of OPS, each once", missing)
		}
		if words := r.host.hears(nativeclient.WordRightsWanted); len(words) != 1 {
			t.Errorf("the host hears %d times that new rights are wanted, want once", len(words))
		}
		r.host.nth(1).answer(nativeclient.Handled)
		after(time.Minute)
		r.svc.placeIs(5)
	})
}

func TestSessionMail_RI3_TheOnlyProjectIsToldToo(t *testing.T) {
	t.Parallel()
	playsMail(t, "the fresh token names none any more", func(t *testing.T, r *mailRig) {
		r.config.Rights = rightsTo("full", "OPS")
		r.svc.with(func() { r.svc.lists, r.svc.hides = 1, true })
		r.signedIn(topicOne)
		r.svc.stores("one", ofOps)
		after(time.Second)
		since := time.Now()
		r.SetRights(rightsTo("narrow"))
		after(10 * time.Second)
		r.svc.stores("two", ofOps)
		after(time.Minute)
		r.host.got("one")
		gone, missing := r.hearsOfProjects()
		if !slices.Equal(gone, []string{"OPS"}) || len(missing) != 1 || missing[0].Project != "OPS" || missing[0].Since.Before(since) || !missing[0].Until.IsZero() {
			t.Fatalf("the host hears that %q are gone and saves %+v, want OPS alone, lost from %s on", gone, missing, since)
		}
	})
}
