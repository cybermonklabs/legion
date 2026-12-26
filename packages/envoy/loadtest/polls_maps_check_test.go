package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// mapStandInAnswer is how the stand-in answers one question map: its status, the document it
// names and how many questions.
type mapStandInAnswer struct {
	status    int
	document  string
	questions int
}

// TestPollsMapsCheckRefusesAMapTheReaderCannotSee: against a stand-in cookie Dispatch that answers
// each question map as the polls seed recorded it, polls-maps-check passes, signs person-seed in
// (recorded in signins.json) and reads every map as that person by cookie. Each of these refuses
// the step, naming the id: /auth/whoami answering 200 to the identity header alone, a map read
// answered 404, a qmap_doc_blocks or qmap_doc_copies document answered with no question, a
// qmap_doc_plain document answered with one, and a page source answered with another document
// than map-page-seed.json binds it to.
func TestPollsMapsCheckRefusesAMapTheReaderCannotSee(t *testing.T) {
	t.Parallel()

	ps := readPollFixture(t)
	graph, err := parsePageGraph(pageGraphJSON)
	if err != nil {
		t.Fatal(err)
	}
	ids := ps.Page.IDs
	seeded := func() map[string]mapStandInAnswer {
		m := map[string]mapStandInAnswer{}
		for _, id := range ps.QmapDocBlocks {
			m["artifact:"+id] = mapStandInAnswer{http.StatusOK, id, 2}
		}
		for _, id := range ps.QmapDocCopies {
			m["artifact:"+id] = mapStandInAnswer{http.StatusOK, id, 1}
		}
		for _, id := range ps.QmapDocPlain {
			m["artifact:"+id] = mapStandInAnswer{http.StatusOK, id, 0}
		}
		for kind, list := range map[string][]string{"comment": ps.QmapComment, "ask": ps.QmapAsk, "message": ps.QmapMessage} {
			for _, id := range list {
				m[kind+":"+id] = mapStandInAnswer{http.StatusOK, ps.QmapDocBlocks[0], 1}
			}
		}
		for _, w := range graph.Writes {
			if w.Binds != nil {
				m[w.Kind+":"+ids[w.ID]] = mapStandInAnswer{http.StatusOK, ids[w.Binds.Document], 1}
			}
		}
		return m
	}
	const reads = 2 + 1 + 1 + 1 + 1 + 1 + 4 // the fixture's ids of the six placeholders, then the page's four sources

	for _, tc := range []struct {
		name   string
		change func(s *signInStandIn, answers map[string]mapStandInAnswer)
		want   []string
	}{
		{name: "as the seed recorded"},
		{"/auth/whoami answering 200 to the identity header alone",
			func(s *signInStandIn, _ map[string]mapStandInAnswer) { s.headerWhoami = true },
			[]string{"/auth/whoami", "answered 200", "want 401"}},
		{"a map read answered 404",
			func(_ *signInStandIn, a map[string]mapStandInAnswer) { delete(a, "comment:"+ps.QmapComment[0]) },
			[]string{"qmap_comment " + ps.QmapComment[0], "answered 404"}},
		{"a qmap_doc_blocks document answered with no question",
			func(_ *signInStandIn, a map[string]mapStandInAnswer) {
				a["artifact:"+ps.QmapDocBlocks[1]] = mapStandInAnswer{http.StatusOK, ps.QmapDocBlocks[1], 0}
			},
			[]string{"qmap_doc_blocks " + ps.QmapDocBlocks[1], "names no question"}},
		{"a qmap_doc_copies document answered with no question",
			func(_ *signInStandIn, a map[string]mapStandInAnswer) {
				a["artifact:"+ps.QmapDocCopies[0]] = mapStandInAnswer{http.StatusOK, ps.QmapDocCopies[0], 0}
			},
			[]string{"qmap_doc_copies " + ps.QmapDocCopies[0], "names no question"}},
		{"a qmap_doc_plain document answered with one question",
			func(_ *signInStandIn, a map[string]mapStandInAnswer) {
				a["artifact:"+ps.QmapDocPlain[0]] = mapStandInAnswer{http.StatusOK, ps.QmapDocPlain[0], 1}
			},
			[]string{"qmap_doc_plain " + ps.QmapDocPlain[0], "names 1 questions"}},
		{"a page source answered with another document than the graph binds",
			func(_ *signInStandIn, a map[string]mapStandInAnswer) {
				a["ask:"+ids["s_ask_q2"]] = mapStandInAnswer{http.StatusOK, ids["A_second"], 1}
			},
			[]string{"page source s_ask_q2 " + ids["s_ask_q2"], ids["A_second"], "want A_spec (" + ids["A_spec"] + ")"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answers := seeded()
			var asSeedPerson, otherwise atomic.Int64
			s := newSignInStandIn(t, func(w http.ResponseWriter, r *http.Request, login string) {
				if r.URL.Path != pageQuestionMapPath {
					http.NotFound(w, r)
					return
				}
				if login != "person-seed@loadtest.test" || r.Header.Get("X-Dispatch-User") != "" {
					otherwise.Add(1)
					http.Error(w, `{"error":"sign in","code":"UNAUTHENTICATED"}`, http.StatusUnauthorized)
					return
				}
				asSeedPerson.Add(1)
				q := r.URL.Query()
				a, ok := answers[q.Get("kind")+":"+q.Get("id")]
				if !ok || a.status != http.StatusOK {
					http.Error(w, `{"error":"not found","code":"NOT_FOUND"}`, http.StatusNotFound)
					return
				}
				questions := make([]map[string]string, a.questions)
				for i := range questions {
					questions[i] = map[string]string{"block_id": "q1", "ask": "ask-1", "reference": "dispatch://ask-1"}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"document": a.document, "questions": questions})
			})
			if tc.change != nil {
				tc.change(s, answers)
			}
			dir := t.TempDir()
			summary, err := pollsMapsCheck(context.Background(), newAPI(s.dispatch.URL, "token", 16), ps, dir)
			if tc.want != nil {
				if err == nil {
					t.Fatalf("polls-maps-check passed (%s), want it refused naming %q", summary, tc.want)
				}
				for _, want := range tc.want {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("err = %v, want it to name %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("pollsMapsCheck: %v", err)
			}
			if got := asSeedPerson.Load(); got != reads || otherwise.Load() != 0 {
				t.Fatalf("%d map reads as person-seed's cookie and %d otherwise, want %d and 0", got, otherwise.Load(), reads)
			}
			if !strings.Contains(summary, "11 question maps read") {
				t.Fatalf("summary %q does not count the 11 maps it read", summary)
			}
			b, err := os.ReadFile(filepath.Join(dir, signInsFile))
			if err != nil {
				t.Fatal(err)
			}
			var recs []signInRecord
			if err := decodeStrictJSON(b, &recs); err != nil {
				t.Fatalf("signins.json: %v", err)
			}
			if len(recs) != 1 || recs[0].Name != seedPerson || recs[0].Login != "person-seed@loadtest.test" || recs[0].SignedInAt.IsZero() {
				t.Fatalf("signins.json holds %+v, want person-seed's one sign-in as person-seed@loadtest.test", recs)
			}
		})
	}

	t.Run("a header Dispatch is refused before anything signs in", func(t *testing.T) {
		s := newSignInStandIn(t, nil)
		s.headerWhoami = true
		dir := t.TempDir()
		if _, err := pollsMapsCheck(context.Background(), newAPI(s.dispatch.URL, "token", 4), ps, dir); err == nil {
			t.Fatal("polls-maps-check passed against a Dispatch that takes the identity header")
		}
		if _, err := os.Stat(filepath.Join(dir, signInsFile)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("signins.json: %v, want none written", err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.signedIn) != 0 {
			t.Fatalf("the stand-in signed in %q, want no one", s.signedIn)
		}
	})
}
