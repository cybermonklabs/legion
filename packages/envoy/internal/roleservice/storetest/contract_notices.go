package storetest

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// NoticeSubject is a subject whose messages the store keeps.
	NoticeSubject = "notifications.agent.ses_1"
	// PushSubject is a subject whose messages nobody keeps.
	PushSubject = "envoy.live.session.ses_1.c1"
)

// NoticeRig is an empty store of notices with what its readers have.
type NoticeRig struct {
	Store roleservice.Notices
	// Stored are the kept messages in order, and Pushed what came on PushSubject.
	Stored, Pushed func() []Notice
}

// TestNotices runs the cases of the notices.
func TestNotices(t *testing.T, open func(t *testing.T) NoticeRig) {
	r := open(t)
	first := Notice{Subject: NoticeSubject, ID: "notice.role.1", Body: []byte("one")}
	second := Notice{Subject: NoticeSubject, ID: "notice.role.2", Body: []byte("one")}
	for _, n := range []Notice{first, second, first, {Subject: NoticeSubject, ID: first.ID, Body: []byte("another text")}} {
		if err := r.Store.Store(t.Context(), n.Subject, n.ID, n.Body); err != nil {
			t.Errorf("store %s: %v", n.ID, err)
		}
	}
	push := Notice{Subject: PushSubject, Body: []byte("there is mail")}
	if err := r.Store.Push(t.Context(), push.Subject, push.Body); err != nil {
		t.Errorf("push: %v", err)
	}
	testwait.Until(t, "the push to arrive as it was sent", func() ([]Notice, bool) {
		got := r.Pushed()
		return got, reflect.DeepEqual(got, []Notice{push})
	})
	if got := r.Stored(); !reflect.DeepEqual(got, []Notice{first, second}) {
		t.Errorf("the store keeps %q, want each id once and no push", got)
	}
}
