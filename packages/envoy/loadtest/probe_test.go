package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
)

// probeStandIn is a Dispatch for the probe: it answers the writes and reads loadgen sends and keeps
// one spec, whose revision token its edits and uploads move as Dispatch's would. A kind it is told
// to refuse is answered 409; a token it does not know is answered 401 on its reads. It records the
// marker of each write it answered 2xx with the event type that write appends, which commits()
// answers as public.loadtest_event_commits would, less the kinds told to leave no row.
type probeStandIn struct {
	refuse    string
	noRow     string
	tokens    personTokens
	mu        sync.Mutex
	rev       int
	committed map[string]string // marker -> event type
	kinds     map[string]string // marker -> kind
}

func (s *probeStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.URL.Path == "/api/v1/whoami" {
		if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && bearer != "shared" && !s.knows(bearer) {
			http.Error(w, `{"code":"UNAUTHORIZED"}`, http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"kind":"user"}`)
		return
	}
	if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/text") {
		_ = json.NewEncoder(w).Encode(map[string]string{"markdown": "# Spec\n\n" + revisionToken(s.rev) + "\n", "token": "doc-token"})
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	kind := ""
	switch {
	case strings.HasSuffix(r.URL.Path, "/comments"):
		kind = kindComment
		if body["anchor"] != nil {
			kind = kindAnchored
		} else if body["reply_to"] != nil {
			kind = kindReply
		}
	case strings.HasSuffix(r.URL.Path, "/edits"):
		kind = kindEdit
	case strings.HasSuffix(r.URL.Path, "/artifacts"):
		kind = kindUpload
	}
	if kind == "" || kind == s.refuse {
		http.Error(w, `{"code":"EDIT_CONFLICT"}`, http.StatusConflict)
		return
	}
	text, _ := json.Marshal(body)
	switch kind {
	case kindEdit:
		ops, _ := body["ops"].([]any)
		op, _ := ops[0].(map[string]any)
		find, _ := op["find"].(string)
		with, _ := op["with"].(string)
		if find != revisionToken(s.rev) {
			http.Error(w, `{"code":"EDIT_NOT_FOUND"}`, http.StatusConflict)
			return
		}
		s.rev, _ = currentRevision(with)
	case kindUpload:
		content, _ := body["content"].(string)
		s.rev, _ = currentRevision(content)
	}
	if marker := markerPattern.Find(text); marker != nil {
		s.kinds[string(marker)] = kind
		if kind != s.noRow {
			s.committed[string(marker)] = primaryEventType[kind]
		}
	}
	w.WriteHeader(http.StatusCreated)
	_, _ = io.WriteString(w, `{"id":"x"}`)
}

func (s *probeStandIn) knows(token string) bool {
	for _, t := range s.tokens {
		if t == token {
			return true
		}
	}
	return false
}

// commits answers the commit rows of the markers the stand-in committed, as readCommits does.
func (s *probeStandIn) commits(_ context.Context, nonce int64, markers []int64) ([]commitRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows []commitRow
	for i, m := range markers {
		if typ, ok := s.committed[markerTag(nonce, m)]; ok {
			rows = append(rows, commitRow{EventID: int64(i + 1), Type: typ, Marker: m})
		}
	}
	return rows, nil
}

// probeWith runs the probe against a stand-in that refuses the kind refuse, leaves no commit row
// for the kind noRow, and knows the tokens known, and answers the stand-in and what failed.
func probeWith(t *testing.T, refuse, noRow string, known personTokens) (*probeStandIn, []string) {
	t.Helper()
	tokens := personTokens{}
	for n := range routePeople {
		tokens[listseed.Login(n)] = "dsp_" + strconv.Itoa(n)
	}
	if known == nil {
		known = tokens
	}
	s := &probeStandIn{refuse: refuse, noRow: noRow, tokens: known, committed: map[string]string{}, kinds: map[string]string{}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	mix, err := parseEventMix(defaultEventMix)
	if err != nil {
		t.Fatal(err)
	}
	sf := seedFile{Projects: []string{"LGA"}, Issues: []seedIssue{{Key: "LGA-1", Project: "LGA", ArtifactID: "spec-id",
		Quotes: []string{"Requirement LGA-1-R1 holds"}, AnchoredCommentIDs: []string{"root-a"}, PlainCommentIDs: []string{"root-p"}}}}
	p := probeStep{a: newAPI(srv.URL, "shared", 4), sf: sf, mix: mix, tokens: tokens, commits: s.commits,
		lg: log.New(io.Discard, "", 0)}
	return s, p.run(context.Background(), 123456789)
}

// TestTheProbeFailsAStepThatCannotWriteEachKind runs `loadgen probe`'s writes and reads against a
// stand-in Dispatch. With every kind of the default mix answered and committed, and every
// identity read, the probe passes, writing each kind once with its marker and leaving the spec at
// the seed's revision token. A stand-in that refuses one kind, one that answers a kind 2xx and
// leaves no commit row of its event, and one that does not take the personal token each fail the
// probe, naming the kind, the commit table or the identity.
//
//nolint:paralleltest // it runs a server (httptest.NewServer, in probeWith) that the probe writes to.
func TestTheProbeFailsAStepThatCannotWriteEachKind(t *testing.T) {
	s, failed := probeWith(t, "", "", nil)
	if len(failed) != 0 {
		t.Fatalf("a Dispatch that takes every write and read failed the probe: %q", failed)
	}
	written := map[string]int{}
	for _, kind := range s.kinds {
		written[kind]++
	}
	for _, kind := range []string{kindComment, kindAnchored, kindReply, kindEdit, kindUpload} {
		if written[kind] != 1 {
			t.Errorf("the probe wrote %d %s writes with a marker, want one", written[kind], kind)
		}
	}
	if s.rev != 0 {
		t.Errorf("the probe left the spec at %s, want the seed's %s", revisionToken(s.rev), revisionToken(0))
	}

	_, failed = probeWith(t, kindAnchored, "", nil)
	if len(failed) != 1 || !strings.Contains(failed[0], "the anchored write on LGA-1 was answered 409") {
		t.Fatalf("a Dispatch that refuses anchored comments failed the probe with %q, want the anchored kind named", failed)
	}
	_, failed = probeWith(t, "", kindReply, nil)
	if len(failed) != 1 || !strings.Contains(failed[0], "the reply write was answered 2xx") || !strings.Contains(failed[0], "public.loadtest_event_commits") {
		t.Fatalf("a reply with no commit row failed the probe with %q, want the reply and the commit table named", failed)
	}
	_, failed = probeWith(t, "", "", personTokens{})
	if len(failed) != 1 || !strings.Contains(failed[0], "a personal agent token") || !strings.Contains(failed[0], "401") {
		t.Fatalf("a Dispatch that refuses the personal token failed the probe with %q, want that read named", failed)
	}
}
