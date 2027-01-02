package sidebyside

import (
	"slices"
	"testing"
)

// The requests of a route are split by its shares: the item named most gets its share of them, a
// caller kind with a small share one request still, and no caller names one item alone.
func TestAPlansRequestsAreSplitByItsShares(t *testing.T) {
	t.Parallel()
	route := PlanRoute{
		Holes:   []PlanHole{{Name: "key", Weights: []float64{0.5, 0.2}, Rest: 0.3}, {Name: "slug", Weights: []float64{1}}},
		Callers: map[string]float64{"user": 0.99, "anonymous": 0.01}, NotModified: 0.1,
		Searches: map[string]float64{"keyword": 0.25, "meaning-every": 0.75},
	}
	requests := route.Requests(20)
	ranks, callers, searches, conditional := map[int]int{}, map[string]int{}, map[string]int{}, 0
	itemsOfUser := map[int]bool{}
	for at, request := range requests {
		ranks[request.Ranks["key"]]++
		callers[request.Caller]++
		searches[request.Search]++
		if request.Conditional {
			conditional++
			if at < 18 {
				t.Errorf("request %d is conditional, before the reads whose tag it could name", at)
			}
		}
		if request.Caller == "user" {
			itemsOfUser[request.Ranks["key"]] = true
		}
		if request.Ranks["slug"] != 0 {
			t.Errorf("request %d names the slug of rank %d, want the only one", at, request.Ranks["slug"])
		}
	}
	if len(requests) != 20 || ranks[0] != 10 || ranks[1] != 4 || len(ranks) != 8 {
		t.Errorf("%d requests name the ranks %v, want 10 of the first, 4 of the second and 6 others once", len(requests), ranks)
	}
	if callers["user"] != 19 || callers["anonymous"] != 1 || searches["keyword"] != 5 || conditional != 2 {
		t.Errorf("the callers are %v, the searches %v and %d conditional, want 19 and 1, 5 and 15, and 2", callers, searches, conditional)
	}
	if len(itemsOfUser) < 7 {
		t.Errorf("the user names the items %v, want most of the 8", itemsOfUser)
	}
	if again := route.Requests(20); !slices.EqualFunc(requests, again, func(a, b PlannedRequest) bool {
		return a.Caller == b.Caller && a.Search == b.Search && a.Conditional == b.Conditional && a.Ranks["key"] == b.Ranks["key"]
	}) {
		t.Error("the same plan gives other requests the second time")
	}
}

func TestAPlanOfNoSharesStillGivesItsRequests(t *testing.T) {
	t.Parallel()
	requests := PlanRoute{Callers: map[string]float64{"anonymous": 1}, NotModified: 1}.Requests(20)
	if len(requests) != 20 || requests[0].Conditional || !requests[1].Conditional || requests[7].Caller != "anonymous" {
		t.Errorf("a route with no hole answered always 304 gives %+v, want 20 as anonymous, the first alone unconditional", requests)
	}
}
