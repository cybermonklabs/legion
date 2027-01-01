package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestMakePollsPlanShapesEveryFixtureClass(t *testing.T) {
	sf := seedFile{Projects: []string{"LGA", "LGB", "LGC", "LGD"}}
	for i := range 1000 {
		proj := "LGA"
		num := i + 1
		switch {
		case i >= 900:
			proj, num = "LGD", i-899
		case i >= 700:
			proj, num = "LGC", i-699
		case i >= 400:
			proj, num = "LGB", i-399
		}
		sf.Issues = append(sf.Issues, seedIssue{
			Key:        fmt.Sprintf("%s-%04d", proj, num),
			Project:    proj,
			ArtifactID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1),
			SpecName:   specName,
			Quotes:     []string{fmt.Sprintf("Requirement %s-%d-R1 holds", proj, num)},
			Route:      "session:" + sessionID(i),
		})
	}
	sortIssues(sf.Issues)

	plan, err := makePollsPlan(sf)
	if err != nil {
		t.Fatalf("makePollsPlan: %v", err)
	}

	if len(plan.blockSpecs) != 300 {
		t.Fatalf("block specs = %d, want 300", len(plan.blockSpecs))
	}
	byCount := map[int]int{}
	totalBlocks := 0
	polledIssues := map[string]bool{}
	for i := range pollsSessionCount {
		polledIssues[sf.Issues[i].Key] = true
	}
	for _, bs := range plan.blockSpecs {
		byCount[len(bs.questions)]++
		totalBlocks += len(bs.questions)
		if polledIssues[bs.issue.Key] {
			t.Errorf("block spec landed on polled session issue %s", bs.issue.Key)
		}
	}
	if byCount[1] != 120 || byCount[2] != 120 || byCount[3] != 60 || totalBlocks != 540 {
		t.Errorf("block counts = %v (total %d), want 1:120 2:120 3:60 (540)", byCount, totalBlocks)
	}
	if len(plan.plainDocIDs) != 700 {
		t.Errorf("plain docs = %d, want 700", len(plan.plainDocIDs))
	}

	if len(plan.copies) != 60 {
		t.Fatalf("copies = %d, want 60", len(plan.copies))
	}
	copyIssues := map[string]bool{}
	for _, cp := range plan.copies {
		if copyIssues[cp.issue.Key] {
			t.Errorf("duplicate copy issue %s", cp.issue.Key)
		}
		copyIssues[cp.issue.Key] = true
	}

	if len(plan.chains) != 100 {
		t.Fatalf("chains = %d, want 100", len(plan.chains))
	}
	depths := map[int]int{}
	for _, ch := range plan.chains {
		depths[ch.depth]++
		if polledIssues[ch.issue.Key] {
			t.Errorf("reply chain landed on polled session issue %s", ch.issue.Key)
		}
	}
	if depths[1] != 60 || depths[5] != 30 || depths[50] != 10 {
		t.Errorf("chain depths = %v, want 1:60 5:30 50:10", depths)
	}

	unanchored, anchored := 0, 0
	for _, ak := range plan.asks {
		if ak.anchored {
			anchored++
			if ak.quote == "" {
				t.Errorf("anchored ask on %s has empty quote", ak.issue.Key)
			}
		} else {
			unanchored++
		}
	}
	if unanchored != 100 || anchored != 100 {
		t.Errorf("asks: unanchored=%d anchored=%d, want 100 and 100", unanchored, anchored)
	}
	if len(plan.messages) != 100 {
		t.Errorf("messages = %d, want 100", len(plan.messages))
	}

	if len(plan.emptySessions) != 200 || len(plan.fullWindows) != 200 {
		t.Fatalf("sessions: empty=%d full=%d, want 200 and 200", len(plan.emptySessions), len(plan.fullWindows))
	}
	emptySet := map[string]bool{}
	for _, s := range plan.emptySessions {
		emptySet[s] = true
	}
	passing := 0
	minItems, maxItems := 999, 0
	for _, w := range plan.fullWindows {
		if emptySet[w.sessionID] {
			t.Errorf("session %s is in both empty and full sets", w.sessionID)
		}
		if w.items < 1 || w.items > 25 {
			t.Errorf("session %s items = %d, want 1..25", w.sessionID, w.items)
		}
		if w.items < minItems {
			minItems = w.items
		}
		if w.items > maxItems {
			maxItems = w.items
		}
		const maxChars = 8000
		if w.items*w.textLen > maxChars {
			passing++
			if (w.items-1)*w.textLen <= maxChars || (w.items-2)*w.textLen > maxChars {
				t.Errorf("session %s (%d items × %d chars) must exceed %d just before its last item",
					w.sessionID, w.items, w.textLen, maxChars)
			}
		}
		body := pollsCommentBody(1, "Polls answer: ", w.textLen)
		if len(body) != w.textLen || strings.TrimSpace(body) != body {
			t.Errorf("pollsCommentBody(%d) len=%d trimmedLen=%d", w.textLen, len(body), len(strings.TrimSpace(body)))
		}
	}
	if passing < 20 || minItems != 1 || maxItems != 25 {
		t.Errorf("full windows: passing=%d (want >=20), items range=%d..%d (want 1..25)", passing, minItems, maxItems)
	}
}

// TestPollsSeedReadsBackWhatALandedWriteMade: a reply chain's comment, an ask or a message that
// landed with no answer to give (a 409 KEY_COMMITTED, or a replayed 2xx reading ANSWER_NOT_KEPT)
// made its object, as every other keyed write of the seed takes it, so the seed reads it back
// from its route's own list by its body or question and records the id it has there, and the
// chain's reply names the root read back. The fake lists another object first, so only the
// object's own text gives the right id. A refusal still stops the seed, and so does a landed write
// whose list holds nothing of it.
func TestPollsSeedReadsBackWhatALandedWriteMade(t *testing.T) {
	issue := seedIssue{Key: "LGA-1"}
	question := "Polls unanchored ask 001 on LGA-1: confirm rollout window?"
	message := "Polls fixture message 001 on LGA-1 for question-map scope."
	lists := map[string][]map[string]any{
		"/api/v2/issues/LGA-1/comments": {{"id": "other", "body": "Another comment."},
			{"id": "root", "body": "Polls reply chain 001 root (depth 1) on LGA-1."},
			{"id": "reply", "body": "Polls reply chain 001 step 1/1 on LGA-1."}},
		"/api/v2/issues/LGA-1/asks":     {{"id": "other", "question": "Another question?"}, {"id": "ask", "question": question}},
		"/api/v2/issues/LGA-1/messages": {{"id": "other", "body": "Another message."}, {"id": "msg", "body": message}},
	}
	for path, rows := range lists {
		for n := range 230 {
			rows = slices.Insert(rows, 1, map[string]any{"id": fmt.Sprintf("later-%d", n), "body": "A row between.", "question": "A row between?"})
		}
		lists[path] = rows
	}
	notKept := map[string]bool{"polls-chain-000-1": true, "polls-msg-000": true}
	var mu sync.Mutex
	var replyTo, refused string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			list, ok := lists[r.URL.Path]
			if !ok || (strings.HasSuffix(r.URL.Path, "/asks") && r.URL.Query().Get("state") != "all") {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"error":"no such list","code":"NOT_FOUND"}`)
				return
			}
			limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
			if err != nil {
				limit = 50
			}
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			if limit < 1 || limit > 200 {
				http.Error(w, `{"code":"INVALID_LIMIT"}`, http.StatusBadRequest)
				return
			}
			page := list[min(offset, len(list)):min(offset+limit, len(list))]
			_ = json.NewEncoder(w).Encode(map[string]any{"items": page, "total": len(list), "limit": limit, "offset": offset})
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "expected a post", http.StatusMethodNotAllowed)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		if to, ok := body["reply_to"].(string); ok {
			replyTo = to
		}
		refuse := key == refused
		mu.Unlock()
		switch {
		case refuse:
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "closed", "code": "ISSUE_CLOSED"})
		case notKept[key]:
			w.Header().Set("Idempotency-Replayed", "?1")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "not kept", "code": "ANSWER_NOT_KEPT"})
		default:
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "landed", "code": "KEY_COMMITTED"})
		}
	}))
	defer srv.Close()
	ctx := t.Context()
	a := newAPI(srv.URL, "token", 2)

	chains, err := writePollsReplyChains(ctx, a, []pollsChainPlan{{issue: issue, depth: 1}})
	if err != nil || len(chains) != 1 || !slices.Equal(chains[0].CommentIDs, []string{"root", "reply"}) {
		t.Fatalf("the landed chain gave %+v (%v), want its root and reply read back as root and reply", chains, err)
	}
	mu.Lock()
	target := replyTo
	mu.Unlock()
	if target != "root" {
		t.Errorf("the reply named reply_to %q, want the root read back", target)
	}
	unanchored, _, err := writePollsAsks(ctx, a, []pollsAskPlan{{issue: issue, question: question}})
	if err != nil || !slices.Equal(unanchored, []string{"ask"}) {
		t.Fatalf("the landed ask gave %v (%v), want it read back as ask", unanchored, err)
	}
	messages, err := writePollsMessages(ctx, a, []pollsMessagePlan{{issue: issue, body: message}})
	if err != nil || !slices.Equal(messages, []string{"msg"}) {
		t.Fatalf("the landed message gave %v (%v), want it read back as msg", messages, err)
	}

	if _, _, err := writePollsAsks(ctx, a, []pollsAskPlan{{issue: issue, question: "A question no list holds?"}}); err == nil ||
		!strings.Contains(err.Error(), "holds nothing") {
		t.Errorf("a landed ask its list does not hold gave %v, want the seed stopped", err)
	}
	mu.Lock()
	refused = "polls-msg-000"
	mu.Unlock()
	if _, err := writePollsMessages(ctx, a, []pollsMessagePlan{{issue: issue, body: message}}); err == nil || !strings.Contains(err.Error(), "409") {
		t.Errorf("a 409 ISSUE_CLOSED gave %v, want the seed stopped naming the status", err)
	}
}
