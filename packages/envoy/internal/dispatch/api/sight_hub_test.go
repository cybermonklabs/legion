package api

// sight_hub_test.go holds the delivery hub's views on the live socket to what each subscriber's
// viewer sees, as the GET route each view mirrors holds its caller (deliveryLiveSpec.sighted).

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// newHubSightRig is the sight fixture (sightFixtureOn) on a server that serves GET /ws/live behind
// a real listener, with HIDDEN's Legion daemon named while HIDDEN is public, so its board exists.
func newHubSightRig(t *testing.T) (*sightFixture, *liveSocketRig) {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	listener := httptest.NewServer(rig.handler)
	testcleanup.Add(t, listener.Close)
	host := strings.TrimPrefix(listener.URL, "http://")
	sockets := &liveSocketRig{handler: rig.handler, database: rig.database, served: rig.served, host: host, url: "ws://" + host + "/ws/live"}
	fixture := sightFixtureOn(t, rig, func(f *sightFixture) {
		nameLegionDaemon(t, f.rig.handler, sightHidden, "http://legion-hidden.internal.example:13370")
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

// TestADeliveryViewHoldsItsSubscriberToWhatItSees: while HIDDEN is private, sightRestricted is
// refused each delivery view whose GET route serves no restricted member, in that route's code and
// words. sightOutsider's view of HIDDEN's Legion board is refused as the board's GET route refuses
// it, and as a view of a project nobody holds is; its view of HIDDEN's issue's Legion state is
// refused as a view of an issue nobody holds is; and its timeline of a pull request of HIDDEN's
// issue is the timeline its GET route answers it, which names no HIDDEN issue: no frame on its
// socket names HIDDEN at all. sightControl, on HIDDEN's list, is sent HIDDEN's board and issue, and
// a timeline that names HIDDEN's issue, also the body its GET route answers it.
func TestADeliveryViewHoldsItsSubscriberToWhatItSees(t *testing.T) {
	t.Parallel()
	f, sockets := newHubSightRig(t)
	handler := f.rig.handler
	seedHubSettings(t, f.rig.database)
	now := time.Now().UTC()
	upsertPR(t, f.rig.database, prNaming(1, now.Add(-3*time.Hour), f.hidden.issue))
	window := timelineRange(now.Add(-48*time.Hour), now, "")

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
}
