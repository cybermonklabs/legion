package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// issueKeyIn finds the issue keys a request names in its path or body.
var issueKeyIn = regexp.MustCompile(`\b(FIXT2?)-([0-9]+)\b`)

// TestThePhaseSendsEachWriteToEachReplicaWithItsOwnMarker: with -phase-copies at the fixture copy's
// multiple, each arrival is one write sent once to each replica of its item: the copies name the
// same entry, copy k names replica k's key of the same source issue (P-(n + k*N_P)), and each
// carries a marker of its own. A window draws reads beside writes; the phase draws writes alone.
func TestThePhaseSendsEachWriteToEachReplicaWithItsOwnMarker(t *testing.T) {
	window := mixTestSetup(t, mixReplayOptions{})
	copies := window.copy.Multiple
	if copies < 2 {
		t.Fatalf("the fixture copy is at multiple %d; the test needs at least 2 replicas", copies)
	}
	s := mixTestSetup(t, mixReplayOptions{phaseCopies: copies})
	if s.drawnPerSecond() >= window.drawnPerSecond() || s.drawnPerSecond() <= 0 {
		t.Errorf("the phase draws %g requests a second and a window %g: the phase draws the writes alone", s.drawnPerSecond(), window.drawnPerSecond())
	}
	spans := s.copy.projectSpans()
	var marker int64
	d := newMixDrawer(s, []string{"session-1"}, 9, func() int64 { marker++; return marker })
	keyed, markers := 0, map[int64]bool{}
	for seed := uint64(1); seed <= 400; seed++ {
		reqs := d.drawCopies(seed)
		if len(reqs) != copies {
			t.Fatalf("an arrival of the phase drew %d requests, want %d copies", len(reqs), copies)
		}
		var sources []string
		for k, req := range reqs {
			if req.entry.Kind != kindWrite {
				t.Fatalf("the phase drew the read %s", req.entry.Name)
			}
			if req.entry != reqs[0].entry {
				t.Fatalf("an arrival's copies are %s and %s, not one write", reqs[0].entry.Name, req.entry.Name)
			}
			if req.marker != 0 {
				if markers[req.marker] {
					t.Fatalf("two copies share the marker %d", req.marker)
				}
				markers[req.marker] = true
			}
			text := req.path + fmt.Sprint(req.body)
			match := issueKeyIn.FindStringSubmatch(text)
			if match == nil {
				continue
			}
			n, _ := strconv.Atoi(match[2])
			span := spans[match[1]]
			if replica := (n - 1) / span; replica != k {
				t.Errorf("copy %d of %s names %s, of replica %d", k, req.entry.Name, match[0], replica)
			}
			sources = append(sources, match[1]+"-"+strconv.Itoa(n-k*span))
		}
		if len(sources) == copies {
			keyed++
			if strings.Join(sources, ",") != strings.Repeat(sources[0]+",", copies-1)+sources[0] {
				t.Errorf("an arrival's copies name the source issues %v, not one", sources)
			}
		}
	}
	if keyed == 0 {
		t.Fatal("no arrival of the phase named an issue in every copy: the test checked no replica")
	}
	if len(markers) == 0 {
		t.Fatal("no copy of the phase carried a marker")
	}
	if s.pin != 0 {
		t.Errorf("the replica pin is left at %d after the phase's draws", s.pin)
	}
}
