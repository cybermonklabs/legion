//go:build testhooks

package inbox_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type lostProjectWorld struct {
	seenRig
	privateIssue string
	kept         string
	open         string
	public       string
	shown        string
}

func replyRow(thread string) string { return inbox.InboxDismissReplyPrefixForTest + thread }

// newLostProjectWorld gives the reader four Reply threads: in the private project, kept, which they
// muted while they could read it, and open, which they did not; in the public one, public, which
// they muted, and shown, which waits unread in their Inbox.
func newLostProjectWorld(t *testing.T) lostProjectWorld {
	t.Helper()
	rig := newSeenRig(t)
	public, private := rig.issue(t, countsPublicProject), rig.issue(t, countsPrivateProject)
	thread := func(issue string) string {
		return rig.comments(t, "/api/v1/issues/"+issue+"/comments", seenWords[countsPublicProject], map[string]any{})
	}
	world := lostProjectWorld{
		seenRig: rig, privateIssue: private,
		kept: thread(private), open: thread(private), public: thread(public), shown: thread(public),
	}
	rig.makePrivate(t)
	apitest.RequireMuteCount(t, rig.handler, seenReader, testserver.MuteBodyV2(t, rig.database, seenReader, world.kept, world.public), 2)
	return world
}

// loseTheProject takes the reader off the private project's list, then writes in both private
// threads, so that each would come back to an Inbox that still read it.
func (world lostProjectWorld) loseTheProject(t *testing.T) {
	t.Helper()
	world.revoke(t)
	for _, thread := range []string{world.kept, world.open} {
		apitest.CreateThreadComment(t, world.handler, world.privateIssue, map[string]any{"body": "One more thing.", "reply_to": thread}, "alice")
	}
}

// forget deletes the reader's rows of the private threads: the reads that follow answer for a
// reader who never took part in them.
func (world lostProjectWorld) forget(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, world.database, "forget the reader's threads of the private project",
		`delete from user_threads where login = $1 and thread_id = any($2::uuid[])`, seenReader, []string{world.kept, world.open})
}

func (world lostProjectWorld) read(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	answer := apitest.DispatchRequest(t, world.handler, http.MethodGet, path, nil, seenReader)
	if answer.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s, want 200", path, answer.Code, answer.Body.String())
	}
	return answer
}

func doneRows(t *testing.T, answer *httptest.ResponseRecorder) map[string]bool {
	t.Helper()
	rows := map[string]bool{}
	for _, row := range apitest.DecodeBody[displaymodel.MyRepliesResponse](t, answer).Rows {
		rows[row.ThreadID] = apitest.Muted(row.Muted)
	}
	return rows
}

// requireOneRead compares each read of a reader who lost the private project with the same read
// once the reader has no row of its threads: the two answers must be one, as_of aside.
func (world lostProjectWorld) requireOneRead(t *testing.T, paths []string) {
	t.Helper()
	lost := map[string]string{}
	for _, path := range paths {
		lost[path] = apitest.ReadTimeField.ReplaceAllString(world.read(t, path).Body.String(), "")
	}
	world.forget(t)
	for _, path := range paths {
		if never := apitest.ReadTimeField.ReplaceAllString(world.read(t, path).Body.String(), ""); lost[path] != never {
			t.Errorf("GET %s after the reader lost the private project answers\n%s\nand for a reader with no thread there\n%s\nwant one answer", path, lost[path], never)
		}
	}
}

// TestTheInboxOfAReaderWhoLostAPrivateProjectHoldsNothingOfItsThreads holds GET /api/v2/me/inbox, its
// unread state and its counts shape to one answer for a reader who lost a private project and for
// the same reader with no row of its threads, so no entry, count or total tells them of a thread
// there, muted or not. The read before the loss shows the private thread, and the public one after.
func TestTheInboxOfAReaderWhoLostAPrivateProjectHoldsNothingOfItsThreads(t *testing.T) {
	t.Parallel()
	world := newLostProjectWorld(t)
	if body := world.read(t, "/api/v2/me/inbox").Body.String(); !strings.Contains(body, world.open) {
		t.Fatalf("the reader's Inbox before the loss: %s, want the private thread %s", body, world.open)
	}
	world.loseTheProject(t)
	if body := world.read(t, "/api/v2/me/inbox").Body.String(); !strings.Contains(body, world.shown) {
		t.Fatalf("the reader's Inbox after the loss: %s, want the public thread %s", body, world.shown)
	}
	world.requireOneRead(t, []string{"/api/v2/me/inbox", "/api/v2/me/inbox?state=unread", "/api/v2/me/inbox?shape=counts"})
}

// TestDoneOfAReaderWhoLostAPrivateProjectHoldsNoThreadTheyMutedThere holds Done, GET
// /api/v1/me/replies?state=dismissed and GET /api/v2/me/threads?state=dismissed, to one answer for a
// reader who lost a private project and for the same reader with no row of its threads: no row, total
// or cursor tells them of the thread they muted there. Done lists it, muted, before the loss, and the
// public mute after.
func TestDoneOfAReaderWhoLostAPrivateProjectHoldsNoThreadTheyMutedThere(t *testing.T) {
	t.Parallel()
	world := newLostProjectWorld(t)
	if rows := doneRows(t, world.read(t, "/api/v1/me/replies?state=dismissed")); !rows[world.kept] || !rows[world.public] {
		t.Fatalf("Done before the loss: %v, want the muted threads %s and %s", rows, world.kept, world.public)
	}
	world.loseTheProject(t)
	if rows := doneRows(t, world.read(t, "/api/v1/me/replies?state=dismissed")); !maps.Equal(rows, map[string]bool{world.public: true}) {
		t.Errorf("Done after the loss: %v, want the public mute %s alone", rows, world.public)
	}
	world.requireOneRead(t, []string{
		"/api/v1/me/replies?state=dismissed", "/api/v1/me/replies?state=dismissed&kind=reply,agent", "/api/v2/me/threads?state=dismissed",
	})
}
