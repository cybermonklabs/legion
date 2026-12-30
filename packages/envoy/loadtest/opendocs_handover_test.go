package main

import (
	"bytes"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOpenDocsHandoverIsProvenByOneDocument(t *testing.T) {
	const nonce = 7
	at := func(n int) string { return openDocsSeriesTestAt(time.Duration(n) * time.Second) }
	document := func(id string, first int64) openDocsMarkersDocument {
		vector := map[string]uint64{"11": 40}
		stored, live, page := openDocsTestCopies(vector, first, first+1)[0], openDocsTestCopies(vector, first, first+1)[1], openDocsTestCopies(vector, first, first+1)[2]
		other := live
		live.Source, live.Process = "live http://pod-b", "pod-b"
		other.Source, other.Process = "live http://pod-c", "pod-c"
		page.Process = "pod-b"
		return openDocsMarkersDocument{ID: id, Sockets: 2, Serving: []string{"pod-b", "pod-c"}, Acknowledged: []int64{first, first + 1},
			AcknowledgedAt: map[int64]string{first: at(10), first + 1: at(50)}, Copies: []openDocsMarkerCopy{stored, live, other, page}}
	}
	socket := func(doc, process string, opened int, closed ...int) openDocsReportSocket {
		s := openDocsReportSocket{Doc: doc, Process: process, Opened: at(opened)}
		if len(closed) > 0 {
			s.Closed = at(closed[0])
		}
		return s
	}
	type evidence struct {
		documents []openDocsMarkersDocument
		sockets   []openDocsReportSocket
		handover  openDocsHandover
	}
	const unproven = "handover unproven: of "
	for _, tc := range []struct {
		name   string
		change func(*evidence)
		want   string
	}{
		{name: "a replaced process, a changed owner and edits around the change"},
		{name: "one of two owner changes has edits around it", change: func(e *evidence) {
			e.handover.Owners = append([]openDocsHandoverOwner{{Doc: "doc", At: at(1), Owner: "earlier-owner", Fence: 3}}, e.handover.Owners...)
		}},
		{name: "one document lost a process and another changed its owner", change: func(e *evidence) {
			e.documents = append(e.documents, document("other", 3))
			e.sockets = append(e.sockets, socket("other", "pod-b", 0), socket("other", "pod-c", 0))
			for i := range e.handover.Owners {
				e.handover.Owners[i].Doc = "other"
			}
		}, want: unproven + "2 documents with several sockets, 1 lost a serving process inside the measured window, 1 changed its owner there and 2 had several processes at the end"},
		{name: "no owner changed", change: func(e *evidence) { e.handover.Owners[1].Owner = "owner-a" }, want: "0 changed its owner"},
		{name: "no fence raised", change: func(e *evidence) { e.handover.Owners[1].Fence = 4 }, want: "raised fence"},
		{name: "one process serves at the end", change: func(e *evidence) { e.documents[0].Serving = []string{"pod-b"} }, want: "0 had several processes at the end"},
		{name: "one process serves another document at the end", change: func(e *evidence) {
			e.documents = append(e.documents, document("other", 3))
			e.documents[1].Serving = []string{"pod-b"}
			e.sockets = append(e.sockets, socket("other", "pod-b", 0))
		}},
		{name: "a browser is no live copy", change: func(e *evidence) {
			e.documents[0].Copies = slices.Delete(e.documents[0].Copies, 2, 3)
		}, want: "pod-c has no live copy"},
		{name: "a serving process has no name", change: func(e *evidence) { e.documents[0].Serving = []string{"pod-b", ""} }, want: "0 had several processes at the end"},
		{name: "the replaced process ended before the window", change: func(e *evidence) { e.handover.Ends[0].Ended = at(-1) }, want: "pod-a ended outside the measured window"},
		{name: "the replaced process ended at the window's start", change: func(e *evidence) { e.handover.Ends[0].Ended = at(0) }, want: "pod-a ended outside the measured window"},
		{name: "the replaced process ended at the window's end", change: func(e *evidence) { e.handover.Ends[0].Ended = at(60) }, want: "pod-a ended outside the measured window"},
		{name: "the owner changed after the window", change: func(e *evidence) { e.handover.Owners[1].At = at(61) }, want: "0 changed its owner"},
		{name: "nothing saw the process end", change: func(e *evidence) { e.handover.Ends = nil }, want: "pod-a is gone, and nothing saw it end"},
		{name: "every process stayed", change: func(e *evidence) {
			e.handover.Ends, e.handover.Running = nil, []string{"pod-a", "pod-b", "pod-c"}
		}, want: "0 lost a serving process"},
		{name: "another process ended", change: func(e *evidence) {
			e.handover.Ends[0].Process = "unrelated"
			e.handover.Running = []string{"pod-a", "pod-b", "pod-c"}
		}, want: "0 lost a serving process"},
		{name: "an observation of the owners failed", change: func(e *evidence) { e.handover.OwnersUnread = 1 }, want: "could not be read 1 times"},
		{name: "an observation names no owner", change: func(e *evidence) { e.handover.Owners[0].Owner = "" }, want: "an observation needs"},
		{name: "no edit has a time", change: func(e *evidence) { e.documents[0].AcknowledgedAt = nil }, want: unproven},
		{name: "edits only before the change", change: func(e *evidence) { e.documents[0].AcknowledgedAt[2] = at(14) }, want: unproven},
		{name: "edits only after the change", change: func(e *evidence) { e.documents[0].AcknowledgedAt[1] = at(46) }, want: unproven},
		{name: "edits between the two observations", change: func(e *evidence) {
			e.documents[0].AcknowledgedAt = map[int64]string{1: at(20), 2: at(40)}
		}, want: unproven},
		{name: "edits outside the window", change: func(e *evidence) {
			e.documents[0].AcknowledgedAt = map[int64]string{1: at(-1), 2: at(61)}
		}, want: unproven},
		{name: "the later edit has no answer", change: func(e *evidence) {
			e.documents[0].Acknowledged, e.documents[0].Unanswered = []int64{1}, []int64{2}
		}, want: unproven},
		{name: "the later edit is of another document", change: func(e *evidence) {
			e.documents = append(e.documents, document("other", 3))
			e.sockets = append(e.sockets, socket("other", "pod-b", 0), socket("other", "pod-c", 0))
			e.documents[0].AcknowledgedAt[2] = at(14)
		}, want: unproven},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := evidence{
				documents: []openDocsMarkersDocument{document("doc", 1)},
				sockets: []openDocsReportSocket{socket("doc", "warmup-only", -20, -1), socket("doc", "pod-a", 0, 30),
					socket("doc", "pod-b", 0), socket("doc", "pod-c", 30)},
				handover: openDocsHandover{
					Ends:    []openDocsHandoverEnd{{Process: "pod-a", Ended: at(30)}},
					Running: []string{"pod-b", "pod-c"},
					Owners:  []openDocsHandoverOwner{{Doc: "doc", At: at(15), Owner: "owner-a", Fence: 4}, {Doc: "doc", At: at(45), Owner: "owner-b", Fence: 5}},
				},
			}
			if tc.change != nil {
				tc.change(&e)
			}
			dir := t.TempDir()
			writeFixtureJSON(t, filepath.Join(dir, "markers.json"), openDocsMarkersFile{Nonce: nonce, Documents: e.documents})
			writeFixtureJSON(t, filepath.Join(dir, "open-docs.json"), openDocsReport{Started: new(at(0)), DurationS: 60, Sockets: e.sockets})
			path := filepath.Join(dir, "handover.json")
			writeFixtureJSON(t, path, e.handover)
			var texts []openDocsStoredText
			for d, doc := range e.documents {
				texts = append(texts, openDocsStoredText{ID: doc.ID, Text: markerTag(nonce, int64(2*d+1)) + markerTag(nonce, int64(2*d+2))})
			}
			openDocsTestStoredText(t, dir, texts...)
			first := openDocsDriveRunWith(t.Context(), []string{"-recount", dir, "-handover", path}, openDocsDriveDeps{stdout: io.Discard, stderr: io.Discard})
			again := openDocsDriveRunWith(t.Context(), []string{"-recount", dir}, openDocsDriveDeps{stdout: io.Discard, stderr: io.Discard})
			for name, err := range map[string]error{"the handover's recount": first, "a later recount": again} {
				if tc.want == "" && err != nil {
					t.Errorf("%s: %v", name, err)
				}
				if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
					t.Errorf("%s: %v, want %q", name, err, tc.want)
				}
			}
			var kept openDocsMarkersFile
			if err := readJSONFile(filepath.Join(dir, "markers.json"), &kept); err != nil {
				t.Fatal(err)
			}
			if kept.Handover == nil || kept.Handover.Measured != (openDocsSeriesWindow{From: at(0), To: at(60)}) ||
				!slices.Equal(kept.Documents[0].Processes, []string{"pod-a", "pod-b", "pod-c"}) {
				t.Fatalf("markers.json keeps other evidence than the run's: %+v", kept)
			}
		})
	}
}

func TestOpenDocsMarkersWithoutQualificationDoNotJudgeHandover(t *testing.T) {
	dir := t.TempDir()
	writeFixtureJSON(t, filepath.Join(dir, "markers.json"), openDocsMarkersFile{Nonce: 7, Documents: []openDocsMarkersDocument{{
		ID: "doc", Acknowledged: []int64{1}, Serving: []string{"pod"}, Copies: openDocsTestCopies(nil, 1),
	}}})
	openDocsTestStoredText(t, dir, openDocsStoredText{ID: "doc", Text: markerTag(7, 1)})
	var out bytes.Buffer
	if err := openDocsDriveRunWith(t.Context(), []string{"-recount", dir}, openDocsDriveDeps{stdout: &out, stderr: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "handover not judged") {
		t.Fatalf("unqualified recount did not state its limit: %s", out.String())
	}
}
