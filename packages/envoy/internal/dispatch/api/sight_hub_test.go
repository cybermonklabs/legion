package api

// sight_hub_test.go holds the delivery hub's views on the live socket to what each subscriber's
// viewer sees, as the GET route each view mirrors holds its caller (deliveryLiveSpec.sighted).

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// newHubSightRig is the sight fixture (sightFixtureOn) on a server that serves GET /ws/live behind
// a real listener, with HIDDEN's and SEEN's Legion daemons named while HIDDEN is public, so each
// project's board and issue state exist.
func newHubSightRig(t *testing.T) (*sightFixture, *liveSocketRig) {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	listener := httptest.NewServer(rig.handler)
	testcleanup.Add(t, listener.Close)
	host := strings.TrimPrefix(listener.URL, "http://")
	sockets := &liveSocketRig{handler: rig.handler, database: rig.database, served: rig.served, host: host, url: "ws://" + host + "/ws/live"}
	fixture := sightFixtureOn(t, rig, func(f *sightFixture) {
		nameLegionDaemon(t, f.rig.handler, sightHidden, "http://legion-hidden.internal.example:13370")
		nameLegionDaemon(t, f.rig.handler, sightSeen, "http://legion-seen.internal.example:13370")
	})
	return fixture, sockets
}

// hubSightAnswer reads client's frames until the first answer of sub, its snapshot or its refusal,
// passing over every other frame, and fails on a frame that holds leak, where leak is not empty.
func hubSightAnswer(t *testing.T, client *socketClient, sub, leak string) any {
	t.Helper()
	for {
		raw := client.take(t, "the first answer of "+sub)
		if leak != "" && bytes.Contains(raw, []byte(leak)) {
			t.Fatalf("waiting for the answer of %s, the socket was sent a frame naming %s: %s", sub, leak, raw)
		}
		switch frame := decodeSocketFrame(t, raw).(type) {
		case DeliveryLiveSnapshot:
			if frame.Sub == sub {
				return frame
			}
		case LiveError:
			if frame.Sub == sub {
				return frame
			}
		}
	}
}

// hubSightSnapshot is sub's first answer, which must be a snapshot.
func hubSightSnapshot(t *testing.T, client *socketClient, sub, leak string) DeliveryLiveSnapshot {
	t.Helper()
	answer := hubSightAnswer(t, client, sub, leak)
	snapshot, ok := answer.(DeliveryLiveSnapshot)
	if !ok {
		t.Fatalf("the first answer of %s = %+v, want its snapshot", sub, answer)
	}
	return snapshot
}

// hubSightRefusal is sub's first answer, which must be a refusal.
func hubSightRefusal(t *testing.T, client *socketClient, sub, leak string) LiveError {
	t.Helper()
	answer := hubSightAnswer(t, client, sub, leak)
	refusal, ok := answer.(LiveError)
	if !ok {
		t.Fatalf("the first answer of %s = %+v, want its refusal", sub, answer)
	}
	return refusal
}

// hubSightGET is the body GET target answers login, which must be 200.
func hubSightGET(t *testing.T, handler http.Handler, target, login string) []byte {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	return response.Body.Bytes()
}

// seedSeenIssueWaitingOnHidden records SEEN's issue as a read of SEEN's daemon would: waiting on a
// person for HIDDEN's ask, and blocked in the admission block on HIDDEN's issue, since a daemon runs
// issues of more than one project and names them alike.
func seedSeenIssueWaitingOnHidden(t *testing.T, f *sightFixture) {
	t.Helper()
	at := time.Now().UTC().Add(-30 * time.Minute)
	seedLegionObservation(t, f.rig.database, sightSeen, f.seen.issue, legion.FieldPhase, `"awaiting_person"`, at)
	seedLegionObservation(t, f.rig.database, sightSeen, f.seen.issue, legion.FieldWaitingOn,
		`{"kind":"ask","ask":`+strconv.Quote(f.hidden.ask)+`,"since":"2026-11-20T08:30:00Z"}`, at)
	seedLegionObservation(t, f.rig.database, sightSeen, legion.AdmissionKey, legion.FieldAdmission,
		`{"cap": 4, "active": [], "waiting": [], "blocked": [{"issue": `+strconv.Quote(f.seen.issue)+
			`, "blockedBy": [`+strconv.Quote(f.hidden.issue)+`]}]}`, at)
}

// TestADeliveryViewHoldsItsSubscriberToWhatItSees: while HIDDEN is private, sightRestricted is
// refused each delivery view whose GET route serves no restricted member, in that route's code and
// words. sightOutsider's view of HIDDEN's Legion board is refused as the board's GET route refuses
// it, and as a view of a project nobody holds is; its view of HIDDEN's issue's Legion state is
// refused as a view of an issue nobody holds is; its timeline of a pull request of HIDDEN's issue
// is the timeline its GET route answers it, which names no HIDDEN issue; and its view of SEEN's
// issue's Legion state, which SEEN's daemon recorded blocked on HIDDEN's issue and waiting on
// HIDDEN's ask, is the state its GET route answers it, which names neither: no frame on its socket
// names HIDDEN at all. sightControl, on HIDDEN's list, is sent HIDDEN's board and issue, a timeline
// that names HIDDEN's issue, and SEEN's issue's state naming HIDDEN's issue and ask, each body its
// GET route answers it too.
//
// Controls, each a scratch change that fails the test: in deliveryHub.read, hand the kind's read
// ctx rather than viewed, and the outsider's view of SEEN's issue's state names HIDDEN's issue;
// make sighted return spec as it is, and the outsider's timeline names HIDDEN's issue.
func TestADeliveryViewHoldsItsSubscriberToWhatItSees(t *testing.T) {
	t.Parallel()
	f, sockets := newHubSightRig(t)
	handler := f.rig.handler
	seedHubSettings(t, f.rig.database)
	now := time.Now().UTC()
	upsertPR(t, f.rig.database, prNaming(1, now.Add(-3*time.Hour), f.hidden.issue))
	window := timelineRange(now.Add(-48*time.Hour), now, "")
	seedSeenIssueWaitingOnHidden(t, f)
	seenIssue := DeliveryLiveView{Kind: legionIssueView, Issue: issueMember(f.seen.issue)}
	seenIssueGET := "/api/v1/issues/" + f.seen.issue + "/legion"

	restricted := sockets.dialBuild(t, "dev", asUser(sightRestricted))
	for _, view := range []DeliveryLiveView{window, measuresRange(now.Add(-48*time.Hour), now, ""), livePipelineView(nil)} {
		route := "/api/v2/delivery/" + view.Kind
		routed := dispatchRequest(t, handler, http.MethodGet, route, nil, sightRestricted)
		want := decodeBody[refusalAnswer](t, routed)
		if routed.Code != http.StatusForbidden || want.Error == "" {
			t.Fatalf("GET %s as %s: status=%d body=%s, want 403 RESTRICTED_MEMBER", route, sightRestricted, routed.Code, routed.Body.String())
		}
		restricted.send(t, deliverySubscribe(view.Kind, view))
		refusal := hubSightRefusal(t, restricted, view.Kind, "")
		if refusal.Code != apicode.RestrictedMember.V1Name() || refusal.Message != want.Error {
			t.Errorf("%s's %s view was refused %+v, want %s %q as GET %s refuses it", sightRestricted, view.Kind, refusal,
				apicode.RestrictedMember.V1Name(), want.Error, route)
		}
	}

	outsider := sockets.dialBuild(t, "dev", asUser(sightOutsider))
	outsider.send(t, deliverySubscribe("t", window))
	timeline := hubSightSnapshot(t, outsider, "t", sightHidden)
	requireSameBody(t, sightOutsider+"'s timeline", timeline.Body,
		hubSightGET(t, handler, windowTarget(t, deliveryLiveTimeline, timeline.Body, ""), sightOutsider))
	routed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+sightHidden+"/legion/board", nil, sightOutsider)
	boardRefusal := decodeBody[refusalAnswer](t, routed)
	if routed.Code != http.StatusNotFound || boardRefusal.Error == "" {
		t.Fatalf("GET %s's board as %s: status=%d body=%s, want 404", sightHidden, sightOutsider, routed.Code, routed.Body.String())
	}
	for _, views := range []struct {
		what           string
		hidden, nobody DeliveryLiveView
	}{
		{"board", legionView(sightHidden), legionView("NOPE")},
		{"issue", DeliveryLiveView{Kind: legionIssueView, Issue: issueMember(f.hidden.issue)}, DeliveryLiveView{Kind: legionIssueView, Issue: issueMember("NOPE-1")}},
	} {
		outsider.send(t, deliverySubscribe("hidden "+views.what, views.hidden))
		hidden := hubSightRefusal(t, outsider, "hidden "+views.what, sightHidden)
		outsider.send(t, deliverySubscribe("nobody's "+views.what, views.nobody))
		nobody := hubSightRefusal(t, outsider, "nobody's "+views.what, sightHidden)
		if hidden.Code != nobody.Code || hidden.Message != nobody.Message {
			t.Errorf("%s's view of HIDDEN's %s was refused %s %q, and of one nobody holds %s %q: want one answer",
				sightOutsider, views.what, hidden.Code, hidden.Message, nobody.Code, nobody.Message)
		}
		if views.what == "board" && (hidden.Code != boardRefusal.Code || hidden.Message != boardRefusal.Error) {
			t.Errorf("%s's view of HIDDEN's board was refused %s %q, want %s %q as its GET route refuses it",
				sightOutsider, hidden.Code, hidden.Message, boardRefusal.Code, boardRefusal.Error)
		}
	}
	outsider.send(t, deliverySubscribe("seen issue", seenIssue))
	held := hubSightSnapshot(t, outsider, "seen issue", sightHidden)
	if strings.Contains(string(held.Body), f.hidden.ask) {
		t.Errorf("%s's Legion state of %s names HIDDEN's ask %s: %s", sightOutsider, f.seen.issue, f.hidden.ask, held.Body)
	}
	requireSameBody(t, sightOutsider+"'s Legion state of "+f.seen.issue, held.Body, hubSightGET(t, handler, seenIssueGET, sightOutsider))

	control := sockets.dialBuild(t, "dev", asUser(sightControl))
	control.send(t, deliverySubscribe("t", window))
	seen := hubSightSnapshot(t, control, "t", "")
	if !strings.Contains(string(seen.Body), f.hidden.issue) {
		t.Errorf("%s's timeline names no %s, the issue of its pull request: %s", sightControl, f.hidden.issue, seen.Body)
	}
	requireSameBody(t, sightControl+"'s timeline", seen.Body,
		hubSightGET(t, handler, windowTarget(t, deliveryLiveTimeline, seen.Body, ""), sightControl))
	control.send(t, deliverySubscribe("board", legionView(sightHidden)))
	if board := hubSightSnapshot(t, control, "board", ""); legionBodyProject(t, board.Body) != sightHidden {
		t.Errorf("%s's board of %s is %s's", sightControl, sightHidden, legionBodyProject(t, board.Body))
	}
	control.send(t, deliverySubscribe("issue", DeliveryLiveView{Kind: legionIssueView, Issue: issueMember(f.hidden.issue)}))
	if issue := hubSightSnapshot(t, control, "issue", ""); !strings.Contains(string(issue.Body), f.hidden.issue) {
		t.Errorf("%s's Legion state of %s names another issue: %s", sightControl, f.hidden.issue, issue.Body)
	}
	control.send(t, deliverySubscribe("seen issue", seenIssue))
	whole := hubSightSnapshot(t, control, "seen issue", "")
	for _, named := range []string{f.hidden.issue, f.hidden.ask} {
		if !strings.Contains(string(whole.Body), named) {
			t.Errorf("%s's Legion state of %s names no %s: %s", sightControl, f.seen.issue, named, whole.Body)
		}
	}
	requireSameBody(t, sightControl+"'s Legion state of "+f.seen.issue, whole.Body, hubSightGET(t, handler, seenIssueGET, sightControl))
}
