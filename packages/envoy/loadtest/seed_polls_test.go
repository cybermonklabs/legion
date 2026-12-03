package main

import (
	"fmt"
	"strings"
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

	// 300 block specs: 120×1 + 120×2 + 60×3 = 540 blocks.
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

	// 60 copies, distinct issues.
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

	// 100 reply chains: 60 depth-1, 30 depth-5, 10 depth-50.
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

	// 100 unanchored + 100 anchored asks, 100 messages.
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

	// 200 empty + 200 full answer windows, at least 20 passing max_chars=8000, disjoint session sets.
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
		if w.passesMaxChars {
			passing++
			if (w.items-1)*w.textLen <= pollsAnswersMaxChars {
				t.Errorf("passing session %s (%d items × %d chars) does not exceed max_chars=%d before last item",
					w.sessionID, w.items, w.textLen, pollsAnswersMaxChars)
			}
		} else if w.items*w.textLen > pollsAnswersMaxChars {
			t.Errorf("non-passing session %s (%d items × %d chars) exceeds max_chars=%d",
				w.sessionID, w.items, w.textLen, pollsAnswersMaxChars)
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
