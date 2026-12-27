package pmdoc

import "testing"

func TestAWalkThatEndsLeavesNoCreditToTheNextWalk(t *testing.T) {
	t.Parallel()
	walks := &readingWalks{}
	meter := readingMeter{left: 10, walks: walks}
	if !meter.chargeWalk(3, 2) {
		t.Fatal("the meter refused a walk of 6 units out of 10")
	}
	for range 4 {
		walks.visit()
	}
	walks.end()
	walks.visit()
	if walks.charged != 6 || walks.visited != 5 || walks.overdrawn != 1 || walks.owed != 0 {
		t.Errorf("a walk charged 6 units visited 4 blocks and ended, then a walk nothing charged visited 1: %d charged, %d visited, %d past their charge, %d owed; want 6, 5, 1 and 0",
			walks.charged, walks.visited, walks.overdrawn, walks.owed)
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
			name: "a quote kept whole: agree walks the uploaded quote's paragraph it takes and the live quote's paragraph it pairs",
			live: "> a\n", upload: "> a\n",
			walk:    func(m *readingMoves) { m.agreeAll([][2][]int{{{0}, {0}}}) },
			charged: 2, visited: 2,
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
			if walks.charged != row.charged || walks.visited != row.visited || walks.overdrawn != 0 || walks.owed != 0 {
				t.Errorf("the walks were charged %d units and visited %d blocks, %d past their charge, %d units still owed; want %d charged, %d visited, none past and none owed",
					walks.charged, walks.visited, walks.overdrawn, walks.owed, row.charged, row.visited)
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
