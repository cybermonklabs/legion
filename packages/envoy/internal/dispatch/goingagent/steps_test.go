package goingagent

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func lastStepFrame(wire *fakeWire) string {
	seen := wire.seen()
	for at := len(seen) - 1; at >= 0; at-- {
		var frames []agentwire.Frame
		if seen[at].step != nil {
			frames = seen[at].step.Frames
		} else if seen[at].frames != nil {
			frames = seen[at].frames.Frames
		}
		for _, frame := range frames {
			if frame.Name == question.FrameStep {
				return string(frame.Data)
			}
		}
	}
	return ""
}

// TestTheEndOfAReadShowsWhyItFailedAndHowManyHitsASearchFound: the frame that ends a read that did
// not answer says why in words, and the frame that ends a search counts its hits.
func TestTheEndOfAReadShowsWhyItFailedAndHowManyHitsASearchFound(t *testing.T) {
	t.Parallel()
	wire := &fakeWire{}
	wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
		switch readOf(request) {
		case "/api/v2/issues/DEMO-12":
			return agentwire.CallAnswer{Status: 403, Body: []byte(`{"code":"FORBIDDEN"}`)}, nil
		case "/api/v2/issues/DEMO-13":
			return agentwire.CallAnswer{Status: 200, Body: []byte(`{"key":"DEMO-13"}`), Cut: true}, nil
		case "/api/v2/search-results?q=board":
			return agentwire.CallAnswer{Status: 200, Body: []byte(`{"items":[{"id":"DEMO-1"},{"id":"DEMO-2"}]}`)}, nil
		}
		if request.Kind == agentwire.KindWeb {
			return agentwire.CallAnswer{}, &agentwire.Error{Code: apicode.AgentAddressRefused.FrameName(), Message: "the address is not public"}
		}
		t.Errorf("an unexpected call %+v", request)
		return agentwire.CallAnswer{Status: 500}, nil
	}
	run := agentwire.ClaimedRun{ID: "run-steps", LeaseToken: "lease-steps", History: []agentwire.SavedStep{{Step: 2, Kind: agentwire.StepModel}}}
	asked := NewWork(&Agent{Wire: wire}, run).Question()
	for _, c := range []struct {
		label, path, want string
	}{
		{"Read DEMO-12", "/api/v2/issues/DEMO-12", `{"label":"Read DEMO-12","step":4,"call":1,"state":"done","failed":"Could not read DEMO-12: you may not read it"}`},
		{"Read DEMO-13", "/api/v2/issues/DEMO-13", `{"label":"Read DEMO-13","step":5,"call":1,"state":"done"}`},
		{"Searched Dispatch for “board”", "/api/v2/search-results?q=board", `{"label":"Searched Dispatch for “board”","step":6,"call":1,"state":"done","count":2,"noun":"hit"}`},
	} {
		if _, err := asked.Get(t.Context(), c.label, c.path); err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		if got := lastStepFrame(wire); got != c.want {
			t.Errorf("%s ended as %s, want %s", c.label, got, c.want)
		}
	}
	const web = "Read the web page ferry.example"
	if _, err := asked.Outside(t.Context(), web, question.OutsideRead{Kind: question.OutsideWeb, URL: "http://10.0.0.1/"}); err == nil {
		t.Fatal("a refused address answered, want the reason it was not read")
	}
	if got, want := lastStepFrame(wire), `{"label":"`+web+`","step":7,"call":1,"state":"done","failed":"Could not read the web page ferry.example: the address is not public"}`; got != want {
		t.Errorf("the refused web page ended as %s, want %s", got, want)
	}
}
