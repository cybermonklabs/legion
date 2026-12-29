package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheOpenDocsMixFileHoldsTheReading(t *testing.T) {
	mix, err := openDocsReadMix("open-docs-2026-11-30.json")
	if err != nil {
		t.Fatalf("read committed reading file: %v", err)
	}
	if strings.Contains(mix.Source.Query, "projects/") || strings.Contains(mix.Source.Query, "/views/") || strings.Contains(mix.Source.Query, "/buckets/") {
		t.Errorf("source.query = %q must not name a project, bucket or view", mix.Source.Query)
	}
	if !strings.Contains(mix.Source.ViewAfter30Days, "projects/<project>/locations/global/buckets/<bucket>/views/<view>") {
		t.Errorf("source.view_after_30_days = %q must use placeholders only", mix.Source.ViewAfter30Days)
	}
	if strings.Contains(mix.Source.Log, "/views/") || strings.Contains(mix.Source.Log, "projects/") {
		t.Errorf("source.log = %q must not name a project or view", mix.Source.Log)
	}
}

func TestOpenDocsTargetsSpreadPlacesOverTheAddressesOfAName(t *testing.T) {
	answer, failure := []string{"10.0.0.2", "10.0.0.1"}, error(nil)
	targets := newOpenDocsTargets([]string{"http://dispatch-pods:8766"})
	targets.lookup = func(_ context.Context, host string) ([]string, error) {
		if host != "dispatch-pods" {
			t.Errorf("looked up %q, want the -url's host", host)
		}
		return answer, failure
	}
	places := func() map[string]int {
		held := map[string]int{}
		for place := range 4 {
			base, _ := targets.at(place)
			held[base]++
		}
		return held
	}
	closed := func(changed <-chan struct{}) bool {
		select {
		case <-changed:
			return true
		default:
			return false
		}
	}
	if err := targets.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, want := places(), map[string]int{"http://10.0.0.1:8766": 2, "http://10.0.0.2:8766": 2}; !maps.Equal(got, want) {
		t.Fatalf("places %v, want %v", got, want)
	}
	_, changed := targets.at(0)
	answer = []string{"10.0.0.1", "10.0.0.2"}
	if err := targets.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if closed(changed) {
		t.Error("the same addresses in another order moved the sockets")
	}
	answer = []string{"10.0.0.1", "10.0.0.3"}
	if err := targets.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !closed(changed) {
		t.Error("a replaced address told no socket")
	}
	want := map[string]int{"http://10.0.0.1:8766": 2, "http://10.0.0.3:8766": 2}
	if got := places(); !maps.Equal(got, want) {
		t.Errorf("places after a replacement %v, want %v", got, want)
	}
	for _, c := range []struct {
		name    string
		answer  []string
		failure error
	}{{name: "no address"}, {name: "a failed lookup", failure: errors.New("no such host")}} {
		answer, failure = c.answer, c.failure
		if err := targets.refresh(t.Context()); err == nil {
			t.Errorf("%s: refresh reported nothing", c.name)
		}
		if got := places(); !maps.Equal(got, want) {
			t.Errorf("%s: places %v, want the last ones %v", c.name, got, want)
		}
	}
}

func TestAnEditorTiesEachAnswerToItsOwnMarker(t *testing.T) {
	got := map[int64]bool{}
	conn := &editorConn{
		doc:   &editorDoc{answered: func(marker int64, applied bool) { got[marker] = applied }},
		stats: newEditorStats(),
		acks:  []ackWait{{}, {update: true, inWindow: true, marker: 7}, {update: true, inWindow: true, marker: 8}, {update: true, marker: 9}},
	}
	for _, applied := range []uint64{1, 1, 0} {
		frame := encoding.EncodeBytes(func(e *encoding.Encoder) {
			e.WriteVarString("doc")
			e.WriteVarUint(hocuspocusSyncStatus)
			e.WriteVarUint(applied)
		})
		if err := conn.handle(frame, testwait.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if want := map[int64]bool{7: true, 8: false}; !maps.Equal(got, want) {
		t.Errorf("answers %v, want %v", got, want)
	}
	if !conn.awaitsAnswer() {
		t.Error("the update with no answer yet is not awaited")
	}
}

func TestOpenDocsMarkersAreCountedInTheStoredText(t *testing.T) {
	const nonce = 7
	tag := func(n int64) string { return markerTag(nonce, n) }
	vector := map[string]uint64{"11": 40, "12": 9}
	same := []openDocsMarkerCopy{{Source: "stored", StateVector: vector}, {Source: "socket opendocs-0-0", StateVector: vector}}
	for _, c := range []struct {
		name                     string
		acknowledged, unanswered []int64
		copies                   []openDocsMarkerCopy
		text, otherText          string
		wants                    []string
	}{
		{name: "each once", acknowledged: []int64{1, 11}, text: "a " + tag(11) + " " + tag(1)},
		{name: "an unanswered edit lost or stored", acknowledged: []int64{1}, unanswered: []int64{2, 3}, text: tag(1) + tag(3)},
		{name: "an acknowledged edit lost beside one that extends its digits", acknowledged: []int64{1, 11}, text: tag(11),
			wants: []string{tag(1), "doc-a", "not stored"}},
		{name: "an acknowledged edit stored twice", acknowledged: []int64{1}, text: tag(1) + " b " + tag(1),
			wants: []string{tag(1), "doc-a", "stored 2 times"}},
		{name: "an unanswered edit stored twice", acknowledged: []int64{1}, unanswered: []int64{2}, text: tag(1) + tag(2) + tag(2),
			wants: []string{tag(2), "doc-a", "stored 2 times"}},
		{name: "an edit stored in another document", acknowledged: []int64{1}, text: tag(1),
			otherText: tag(1), wants: []string{tag(1), "doc-b", "no edit of this document"}},
		{name: "another run's marker", acknowledged: []int64{1}, text: tag(1) + markerTag(8, 5) + markerTag(8, 5)},
		{name: "copies that differ", acknowledged: []int64{1}, text: tag(1),
			copies: append(slices.Clone(same), openDocsMarkerCopy{Source: "live http://10.0.0.2:8766", StateVector: map[string]uint64{"11": 40, "12": 8}}),
			wants:  []string{"doc-a", "live http://10.0.0.2:8766", "differ"}},
		{name: "a copy without a client", acknowledged: []int64{1}, text: tag(1),
			copies: append(slices.Clone(same), openDocsMarkerCopy{Source: "live http://10.0.0.2:8766", StateVector: map[string]uint64{"11": 40}}),
			wants:  []string{"doc-a", "live http://10.0.0.2:8766", "differ"}},
		{name: "one copy", acknowledged: []int64{1}, text: tag(1), copies: same[:1],
			wants: []string{"doc-a", "nothing to compare"}},
		{name: "no edit acknowledged", unanswered: []int64{1}, text: tag(1), wants: []string{"no edit was acknowledged"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			copies := c.copies
			if copies == nil {
				copies = same
			}
			writeFixtureJSON(t, filepath.Join(dir, "markers.json"), openDocsMarkersFile{Nonce: nonce, Documents: []openDocsMarkersDocument{
				{ID: "doc-a", Acknowledged: c.acknowledged, Unanswered: c.unanswered, Copies: copies},
				{ID: "doc-b", Copies: same},
			}})
			openDocsTestStoredText(t, dir, openDocsStoredText{ID: "doc-a", Text: c.text}, openDocsStoredText{ID: "doc-b", Text: c.otherText})
			err := openDocsDriveRunWith(t.Context(), []string{"-recount", dir}, openDocsDriveDeps{stdout: io.Discard, stderr: io.Discard})
			if len(c.wants) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("the count passed")
			}
			for _, want := range c.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the count said %q, want it to name %q", err, want)
				}
			}
		})
	}
}

func openDocsTestStoredText(t *testing.T, dir string, texts ...openDocsStoredText) {
	t.Helper()
	var b bytes.Buffer
	for _, text := range texts {
		if err := json.NewEncoder(&b).Encode(text); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "stored-text.jsonl"), b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}
