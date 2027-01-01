//go:build testhooks

package pmdoc

import "testing"

func TestAWalkThatEndsLeavesNoCreditToTheNextWalk(t *testing.T) {
	t.Parallel()
	walks := &readingWalks{}
	meter := readingMeter{left: 10, readingCounts: readingCounts{walks: walks}}
	first, ok := meter.chargeWalk(3, 2)
	if !ok {
		t.Fatal("the meter refused a walk of 6 units out of 10")
	}
	for range 4 {
		first.visit()
	}
	next, ok := meter.chargeWalk(0)
	if !ok {
		t.Fatal("the meter refused a walk of no units out of 4")
	}
	next.visit()
	if walks.charged != 6 || walks.visited != 5 || walks.overdrawn != 1 {
		t.Errorf("a walk charged 6 units visited 4 blocks, then a walk charged nothing visited 1: %d charged, %d visited, %d past their charge; want 6, 5 and 1",
			walks.charged, walks.visited, walks.overdrawn)
	}
}

func TestEachWalkOfTheMovesPathIsChargedForEveryBlockItVisits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		live, upload     string
		walk             func(m *readingMoves)
		charged, visited int
	}{
		{
			name: "a quote kept whole: agree walks the uploaded quote's paragraph it takes and the live quote's paragraph it pairs, and its table's Fenwick walks take two steps of the 25 units its one cell pays",
			live: "> a\n", upload: "> a\n",
			walk:    func(m *readingMoves) { m.agreeAll([][2][]int{{{0}, {0}}}) },
			charged: 27, visited: 4,
		},
		{
			name: "a quote the chains skip: noteSkipped walks the quote and its paragraph",
			live: "> a\n", upload: "> a\n",
			walk:    func(m *readingMoves) { m.noteSkipped(0) },
			charged: 2, visited: 2,
		},
		{
			name: "one quote on each side: settle walks each whole quote's paragraph, then settleTo's fits walks the live paragraph and settleTo the quote and its paragraph twice",
			live: "> a\n", upload: "> a\n",
			walk:    func(m *readingMoves) { m.settle(nil) },
			charged: 9, visited: 7,
		},
		{
			name: "two live quotes, the first skipped, and one uploaded: settle's fits walks the skipped quote's paragraph, then its open copy walks the quote and its paragraph twice",
			live: "> a\n\n> a\n", upload: "> a\n",
			walk: func(m *readingMoves) {
				m.partners[0] = []int{-1}
				m.settle(nil)
			},
			charged: 7, visited: 5,
		},
		{
			name: "two quotes on each side, each live one skipped and held at its own upload: settle walks each whole quote's paragraph, then settleMatched walks both live quotes and their paragraphs",
			live: "> a\n\n> a\n", upload: "> a\n\n> a\n",
			walk: func(m *readingMoves) {
				m.partners[0], m.partners[2] = []int{-1, 0}, []int{-1, 2}
				m.optimum = 1
				m.settle(nil)
			},
			charged: 8, visited: 8,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			walks := &readingWalks{}
			m := readingMovesWalked(t, row.live, row.upload, walks)
			row.walk(m)
			if m.spent {
				t.Fatalf("the moves ran out of their share, %d units left", m.left)
			}
			if walks.charged != row.charged || walks.visited != row.visited || walks.overdrawn != 0 {
				t.Errorf("the walks were charged %d units and visited %d blocks, %d past their charge; want %d charged, %d visited and none past",
					walks.charged, walks.visited, walks.overdrawn, row.charged, row.visited)
			}
		})
	}
}

func TestTheLinkCandidatesOfALiveQuoteChargeTenUnitsForEachBlockOfItForEachUploadedCopy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		budget int
		linked bool
	}{
		{name: "19 units, one short of 1 uploaded copy times the quote's 2 blocks times 10, refuse", budget: 19},
		{name: "20 units, 1 uploaded copy times the quote's 2 blocks times 10, return the one candidate", budget: 20, linked: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := readingMovesWalked(t, "> a\n", "> a\n", nil)
			m.left = row.budget
			candidates, ok := m.linkCandidates([]int{0}, []int{0})
			if !row.linked {
				if ok {
					t.Errorf("over %d units the live quote's link candidates answered %+v with %d units left, want them refused", row.budget, candidates, m.left)
				}
				return
			}
			if !ok || len(candidates) != 1 || candidates[0].index != 0 || candidates[0].column != 0 || candidates[0].edit || m.left != 0 {
				t.Errorf("over %d units the live quote's link candidates answered %+v (ok %t) with %d units left, want the one unedited candidate pairing the two quotes and no unit left",
					row.budget, candidates, ok, m.left)
			}
		})
	}
}

func readingMovesWalked(t *testing.T, liveText, uploadText string, walks *readingWalks) *readingMoves {
	t.Helper()
	parse := func(text string) *Node {
		tree, err := parseUnstamped(text, NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	live, next := parse(liveText), parse(uploadText)
	r := newAligner(live, next, nil, alignBudget).newReadings(live, next)
	r.walks = walks
	if !r.prepareScopes() {
		t.Fatal("the readings refused to prepare their scopes")
	}
	part := &readingPart{}
	for i := range r.live.blocks {
		part.live = append(part.live, i)
	}
	for j := range r.next.blocks {
		part.next = append(part.next, j)
	}
	m := r.newReadingMoves(part, alignBudget, nil)
	if m.spent {
		t.Fatalf("the moves refused a share of %d units", alignBudget)
	}
	return m
}
