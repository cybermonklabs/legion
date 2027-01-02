//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	apinodes "github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var mapSeedTime = time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)

func mapAt(minutes int) time.Time { return mapSeedTime.Add(time.Duration(minutes) * time.Minute) }

func mapLaneShapes(lanes []apinodes.IssueMapLaneForTest) []string {
	shapes := make([]string, 0, len(lanes))
	for _, lane := range lanes {
		head := "-"
		if lane.Head != nil {
			head = lane.Head.Key
		}
		parts := []string{head + ":"}
		for _, card := range lane.Cards {
			part := card.Key + "@" + strconv.Itoa(card.Column)
			if len(card.Group) > 0 {
				part += "{" + strings.Join(card.Group, ",") + "}"
			}
			parts = append(parts, part)
		}
		shapes = append(shapes, strings.Join(parts, " "))
	}
	return shapes
}

func mapCard(t *testing.T, answer apinodes.IssueMapResponseForTest, key string) apinodes.IssueMapCardForTest {
	t.Helper()
	for _, lane := range answer.Lanes {
		if lane.Head != nil && lane.Head.Key == key {
			return *apinodes.NewIssueMapCardForTest(apinodes.IssueMapCardFieldsForTest{IssueMapHead: *lane.Head})
		}
		for _, card := range lane.Cards {
			if card.Key == key {
				return card
			}
		}
	}
	t.Fatalf("the map draws no card %s: %v", key, mapLaneShapes(answer.Lanes))
	return apinodes.IssueMapCardForTest{}
}

func requireMapLanes(t *testing.T, answer apinodes.IssueMapResponseForTest, want ...string) {
	t.Helper()
	if got := mapLaneShapes(answer.Lanes); !slices.Equal(got, want) {
		t.Fatalf("lanes = %q, want %q", got, want)
	}
}

func requireMapArrows(t *testing.T, answer apinodes.IssueMapResponseForTest, want ...apinodes.IssueMapArrowForTest) {
	t.Helper()
	if want == nil {
		want = []apinodes.IssueMapArrowForTest{}
	}
	if answer.Arrows == nil || !slices.Equal(answer.Arrows, want) {
		t.Fatalf("arrows = %+v, want %+v", answer.Arrows, want)
	}
}

func requireMapJSON(t *testing.T, what string, value any, want string) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %s: %v", what, err)
	}
	if string(encoded) != want {
		t.Fatalf("%s encodes as\n%s\nwant\n%s", what, encoded, want)
	}
}

func mapSeed() ([]apinodes.IssueMapNodeForTest, []apinodes.IssueMapLinkForTest, map[string]apinodes.IssueMapOutsideIssueForTest, *model.IssueClaim) {
	claim := &model.IssueClaim{Actor: model.Actor{Kind: "agent", ID: "worker"}, At: mapAt(5)}
	nodes := []apinodes.IssueMapNodeForTest{
		{Key: "B2a", Parent: "B2", Title: "B2a", Status: "todo", Rank: "f", UpdatedAt: mapAt(9)},
		{Key: "C1", Parent: "C", Title: "C1", Status: "todo", Rank: "g", UpdatedAt: mapAt(6)},
		{Key: "B1", Parent: "B", Title: "B1", Status: "done", Rank: "d", UpdatedAt: mapAt(4)},
		{Key: "B2", Parent: "B", Title: "B2", Status: "in_progress", Priority: new(1),
			ResolvedPriority: new(1), Rank: "e", Claim: claim, UpdatedAt: mapAt(5)},
		{Key: "A", Parent: "R", Title: "A", Status: "todo", Rank: "a", UpdatedAt: mapAt(1)},
		{Key: "B", Parent: "R", Title: "B", Status: "in_progress", Rank: "b", UpdatedAt: mapAt(2)},
		{Key: "C", Parent: "R", Title: "C", Status: "backlog", Rank: "c", UpdatedAt: mapAt(3)},
	}
	links := []apinodes.IssueMapLinkForTest{
		{Waiter: "B2", Target: "B1"},
		{Waiter: "C1", Target: "B2a"},
		{Waiter: "A", Target: "X"},
	}
	outside := map[string]apinodes.IssueMapOutsideIssueForTest{"X": {Key: "X", Title: "Another tree", Status: "in_progress"}}
	return nodes, links, outside, claim
}

func TestLayoutIssueMapSeed(t *testing.T) {
	t.Parallel()
	nodes, links, outside, claim := mapSeed()
	answer := apinodes.LayoutIssueMapForTest("R", nodes, links, outside)

	requireMapLanes(t, answer, "-: A@0", "B: B1@0 B2@1", "C: C1@0")
	requireMapArrows(t, answer, apinodes.IssueMapArrowForTest{From: "B1", To: "B2", Links: 1}, apinodes.IssueMapArrowForTest{From: "B2", To: "C1", Links: 1})
	if want := []apinodes.IssueMapOutsideForTest{{Key: "X", Title: "Another tree", Status: "in_progress", WaitedOnBy: []string{"A"}}}; !reflect.DeepEqual(answer.Outside, want) {
		t.Fatalf("outside = %+v, want %+v", answer.Outside, want)
	}
	if answer.TooMany != nil {
		t.Fatalf("too_many = %+v, want none for 6 cards", *answer.TooMany)
	}

	counts := map[string]string{"A": "0/1 at 1", "B": "1/4 at 9", "B1": "1/1 at 4", "B2": "0/2 at 9", "C": "0/2 at 6", "C1": "0/1 at 6"}
	for key, want := range counts {
		card := mapCard(t, answer, key)
		if got := fmt.Sprintf("%d/%d at %d", card.SubtreeDone, card.SubtreeTotal, int(card.ActiveAt.Sub(mapSeedTime)/time.Minute)); got != want {
			t.Errorf("card %s reads %s done, want %s", key, got, want)
		}
	}
	if got := mapCard(t, answer, "B2").Claim; got != claim {
		t.Errorf("B2's claim = %+v, want the node's %+v", got, claim)
	}

	requireMapJSON(t, "the first lane's head", answer.Lanes[0].Head, `null`)
	requireMapJSON(t, "B's head card", answer.Lanes[1].Head,
		`{"key":"B","title":"B","status":"in_progress","priority":null,"resolved_priority":null,"priority_from":null,"subtree_done":1,"subtree_total":4,"active_at":"2026-12-04T00:09:00Z"}`)
	requireMapJSON(t, "B1's card", answer.Lanes[1].Cards[0],
		`{"key":"B1","title":"B1","status":"done","priority":null,"resolved_priority":null,"priority_from":null,"subtree_done":1,"subtree_total":1,"active_at":"2026-12-04T00:04:00Z","column":0}`)
	requireMapJSON(t, "the arrow from B1", answer.Arrows[0], `{"from":"B1","to":"B2","links":1}`)
	requireMapJSON(t, "the outside issue X", answer.Outside[0], `{"key":"X","title":"Another tree","status":"in_progress","waited_on_by":["A"]}`)
}

func mapLoopSeed() ([]apinodes.IssueMapNodeForTest, []apinodes.IssueMapLinkForTest) {
	nodes := []apinodes.IssueMapNodeForTest{{Key: "L", Parent: "R2", Title: "L", Status: "in_progress", Rank: "l", UpdatedAt: mapAt(1)}}
	for _, card := range []string{"P", "Q", "S"} {
		nodes = append(nodes, apinodes.IssueMapNodeForTest{Key: card, Parent: "L", Title: card, Status: "todo", Rank: strings.ToLower(card), UpdatedAt: mapAt(2)})
		for _, n := range []string{"1", "2"} {
			key := strings.ToLower(card) + n
			nodes = append(nodes, apinodes.IssueMapNodeForTest{Key: key, Parent: card, Title: key, Status: "todo", Rank: key, UpdatedAt: mapAt(3)})
		}
	}
	links := []apinodes.IssueMapLinkForTest{
		{Waiter: "p1", Target: "q1"},
		{Waiter: "q2", Target: "s1"},
		{Waiter: "s2", Target: "p2"},
		{Waiter: "q2", Target: "p1"},
	}
	return nodes, links
}

func TestLayoutIssueMapLoop(t *testing.T) {
	t.Parallel()
	t.Run("the loop seed", func(t *testing.T) {
		t.Parallel()
		nodes, links := mapLoopSeed()
		answer := apinodes.LayoutIssueMapForTest("R2", nodes, links, nil)
		requireMapLanes(t, answer, "L: P@0{Q,S} Q@0{P,S} S@0{P,Q}")
		requireMapArrows(t, answer,
			apinodes.IssueMapArrowForTest{From: "P", To: "Q", Links: 1},
			apinodes.IssueMapArrowForTest{From: "P", To: "S", Links: 1},
			apinodes.IssueMapArrowForTest{From: "Q", To: "P", Links: 1},
			apinodes.IssueMapArrowForTest{From: "S", To: "Q", Links: 1})
		requireMapJSON(t, "P's card", answer.Lanes[0].Cards[0],
			`{"key":"P","title":"P","status":"todo","priority":null,"resolved_priority":null,"priority_from":null,"subtree_done":0,"subtree_total":3,"active_at":"2026-12-04T00:03:00Z","column":0,"group":["Q","S"]}`)
	})
	t.Run("the loop seed with T waiting on q1", func(t *testing.T) {
		t.Parallel()
		nodes, links := mapLoopSeed()
		nodes = append(nodes, apinodes.IssueMapNodeForTest{Key: "T", Parent: "L", Title: "T", Status: "todo", Rank: "t", UpdatedAt: mapAt(2)})
		links = append(links, apinodes.IssueMapLinkForTest{Waiter: "T", Target: "q1"})
		answer := apinodes.LayoutIssueMapForTest("R2", nodes, links, nil)
		requireMapLanes(t, answer, "L: P@0{Q,S} Q@0{P,S} S@0{P,Q} T@1")
		requireMapArrows(t, answer,
			apinodes.IssueMapArrowForTest{From: "P", To: "Q", Links: 1},
			apinodes.IssueMapArrowForTest{From: "P", To: "S", Links: 1},
			apinodes.IssueMapArrowForTest{From: "Q", To: "P", Links: 1},
			apinodes.IssueMapArrowForTest{From: "Q", To: "T", Links: 1},
			apinodes.IssueMapArrowForTest{From: "S", To: "Q", Links: 1})
	})
}

func TestLayoutIssueMapLinksAdd(t *testing.T) {
	t.Parallel()
	nodes := []apinodes.IssueMapNodeForTest{
		{Key: "B", Parent: "R", Title: "B", Status: "todo", Rank: "b"},
		{Key: "B1", Parent: "B", Title: "B1", Status: "todo", Rank: "c"},
		{Key: "B2", Parent: "B", Title: "B2", Status: "todo", Rank: "d"},
		{Key: "B1a", Parent: "B1", Title: "B1a", Status: "todo", Rank: "e"},
		{Key: "B2a", Parent: "B2", Title: "B2a", Status: "todo", Rank: "f"},
	}
	links := []apinodes.IssueMapLinkForTest{{Waiter: "B2", Target: "B1"}, {Waiter: "B2a", Target: "B1a"}}
	answer := apinodes.LayoutIssueMapForTest("R", nodes, links, nil)
	requireMapArrows(t, answer, apinodes.IssueMapArrowForTest{From: "B1", To: "B2", Links: 2})
	requireMapLanes(t, answer, "B: B1@0 B2@1")
}

func TestLayoutIssueMapLinkUnderOneCard(t *testing.T) {
	t.Parallel()
	nodes := []apinodes.IssueMapNodeForTest{
		{Key: "B", Parent: "R", Title: "B", Status: "todo", Rank: "b"},
		{Key: "B1", Parent: "B", Title: "B1", Status: "todo", Rank: "c"},
		{Key: "b1a", Parent: "B1", Title: "b1a", Status: "todo", Rank: "d"},
		{Key: "b1b", Parent: "B1", Title: "b1b", Status: "todo", Rank: "e"},
		{Key: "b1b1", Parent: "b1b", Title: "b1b1", Status: "todo", Rank: "f"},
	}
	links := []apinodes.IssueMapLinkForTest{{Waiter: "b1b1", Target: "b1a"}}
	answer := apinodes.LayoutIssueMapForTest("R", nodes, links, nil)
	requireMapArrows(t, answer)
	requireMapLanes(t, answer, "B: B1@0")
}

func TestLayoutIssueMapLeafChildren(t *testing.T) {
	t.Parallel()
	nodes := []apinodes.IssueMapNodeForTest{
		{Key: "E", Parent: "R", Title: "E", Status: "todo", Rank: "a", UpdatedAt: mapAt(3)},
		{Key: "D", Parent: "R", Title: "D", Status: "todo", Rank: "b", UpdatedAt: mapAt(2)},
		{Key: "A", Parent: "R", Title: "A", Status: "done", Rank: "c", UpdatedAt: mapAt(1)},
	}
	links := []apinodes.IssueMapLinkForTest{{Waiter: "D", Target: "A"}, {Waiter: "E", Target: "D"}}
	answer := apinodes.LayoutIssueMapForTest("R", nodes, links, nil)
	requireMapLanes(t, answer, "-: A@0 D@1 E@2")
	requireMapArrows(t, answer, apinodes.IssueMapArrowForTest{From: "A", To: "D", Links: 1}, apinodes.IssueMapArrowForTest{From: "D", To: "E", Links: 1})
	if card := mapCard(t, answer, "A"); card.SubtreeDone != 1 || card.SubtreeTotal != 1 || !card.ActiveAt.Equal(mapAt(1)) {
		t.Errorf("A reads %d of %d done at %v, want 1 of 1 at %v", card.SubtreeDone, card.SubtreeTotal, card.ActiveAt, mapAt(1))
	}
}

func TestLayoutIssueMapOutsideSibling(t *testing.T) {
	t.Parallel()
	nodes := []apinodes.IssueMapNodeForTest{
		{Key: "A", Parent: "R", Title: "A", Status: "todo", Rank: "a"},
		{Key: "B", Parent: "R", Title: "B", Status: "todo", Rank: "b"},
		{Key: "B1", Parent: "B", Title: "B1", Status: "todo", Rank: "c"},
		{Key: "b1x", Parent: "B1", Title: "b1x", Status: "todo", Rank: "d"},
	}
	links := []apinodes.IssueMapLinkForTest{
		{Waiter: "b1x", Target: "Z"},
		{Waiter: "A", Target: "Z"},
		{Waiter: "B1", Target: "Y"},
		{Waiter: "b1x", Target: "Y"},
		{Waiter: "A", Target: "H"},
	}
	outside := map[string]apinodes.IssueMapOutsideIssueForTest{
		"Z": {Key: "Z", Title: "Sibling of the root", Status: "todo"},
		"Y": {Key: "Y", Title: "Another tree", Status: "done"},
	}
	answer := apinodes.LayoutIssueMapForTest("R", nodes, links, outside)
	want := []apinodes.IssueMapOutsideForTest{
		{Key: "Y", Title: "Another tree", Status: "done", WaitedOnBy: []string{"B1"}},
		{Key: "Z", Title: "Sibling of the root", Status: "todo", WaitedOnBy: []string{"A", "B1"}},
	}
	if !reflect.DeepEqual(answer.Outside, want) {
		t.Fatalf("outside = %+v, want %+v", answer.Outside, want)
	}
	requireMapArrows(t, answer)
	requireMapLanes(t, answer, "-: A@0", "B: B1@0")
}

func TestLayoutIssueMapOrder(t *testing.T) {
	t.Parallel()
	nodes := []apinodes.IssueMapNodeForTest{
		{Key: "ACME-10", Parent: "R", Title: "Ten", Status: "todo", Rank: "b"},
		{Key: "OTHER-1", Parent: "R", Title: "Other", Status: "todo", Rank: "b"},
		{Key: "ACME-9", Parent: "R", Title: "Nine", Status: "todo", Rank: "a"},
		{Key: "T1", Parent: "ACME-10", Title: "T1", Status: "todo", Rank: "a"},
		{Key: "O1", Parent: "OTHER-1", Title: "O1", Status: "todo", Rank: "a"},
		{Key: "W1", Parent: "ACME-9", Title: "W1", Status: "todo", ResolvedPriority: new(2), Rank: "m"},
		{Key: "W2", Parent: "ACME-9", Title: "W2", Status: "todo", Rank: "a"},
		{Key: "W3", Parent: "ACME-9", Title: "W3", Status: "todo", ResolvedPriority: new(0), Rank: "z"},
		{Key: "W5", Parent: "ACME-9", Title: "W5", Status: "todo", Priority: new(2), ResolvedPriority: new(2), Rank: "c"},
		{Key: "W4", Parent: "ACME-9", Title: "W4", Status: "todo", ResolvedPriority: new(2), Rank: "c"},
		{Key: "W6", Parent: "ACME-9", Title: "W6", Status: "todo", Priority: new(0), ResolvedPriority: new(0), Rank: "a"},
	}
	links := []apinodes.IssueMapLinkForTest{{Waiter: "W6", Target: "W2"}}
	answer := apinodes.LayoutIssueMapForTest("R", nodes, links, nil)
	requireMapLanes(t, answer,
		"ACME-9: W3@0 W4@0 W5@0 W1@0 W2@0 W6@1",
		"ACME-10: T1@0",
		"OTHER-1: O1@0")
}

func TestLayoutIssueMapLaneCardAlwaysEncodesColumn(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(apinodes.IssueMapCardForTest{})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["column"]) != "0" {
		t.Fatalf("lane card omits its first column: %s", encoded)
	}
}

func TestLayoutIssueMapFanInUsesLatestColumn(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reversed_links=%t", reverse), func(t *testing.T) {
			nodes := []apinodes.IssueMapNodeForTest{
				{Key: "A", Parent: "R", Rank: "a"},
				{Key: "B", Parent: "R", Rank: "b"},
				{Key: "C", Parent: "R", Rank: "c"},
				{Key: "D", Parent: "R", Rank: "d"},
			}
			links := []apinodes.IssueMapLinkForTest{
				{Waiter: "B", Target: "A"},
				{Waiter: "C", Target: "B"},
				{Waiter: "D", Target: "A"},
				{Waiter: "D", Target: "C"},
			}
			if reverse {
				slices.Reverse(links)
			}
			answer := apinodes.LayoutIssueMapForTest("R", nodes, links, nil)
			requireMapLanes(t, answer, "-: A@0 B@1 C@2 D@3")
			requireMapArrows(t, answer,
				apinodes.IssueMapArrowForTest{From: "A", To: "B", Links: 1},
				apinodes.IssueMapArrowForTest{From: "A", To: "D", Links: 1},
				apinodes.IssueMapArrowForTest{From: "B", To: "C", Links: 1},
				apinodes.IssueMapArrowForTest{From: "C", To: "D", Links: 1})
		})
	}
}

func TestLayoutIssueMapLoopFollowsItsPrerequisite(t *testing.T) {
	t.Parallel()
	nodes, links := mapLoopSeed()
	nodes = append(nodes, apinodes.IssueMapNodeForTest{Key: "A", Parent: "L", Rank: "a"})
	links = append(links, apinodes.IssueMapLinkForTest{Waiter: "p1", Target: "A"})
	answer := apinodes.LayoutIssueMapForTest("R2", nodes, links, nil)
	requireMapLanes(t, answer, "L: A@0 P@1{Q,S} Q@1{P,S} S@1{P,Q}")
	requireMapArrows(t, answer,
		apinodes.IssueMapArrowForTest{From: "A", To: "P", Links: 1},
		apinodes.IssueMapArrowForTest{From: "P", To: "Q", Links: 1},
		apinodes.IssueMapArrowForTest{From: "P", To: "S", Links: 1},
		apinodes.IssueMapArrowForTest{From: "Q", To: "P", Links: 1},
		apinodes.IssueMapArrowForTest{From: "S", To: "Q", Links: 1})
}
