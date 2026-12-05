package embedharness

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// TestTheFloorFitBreaksTiesByOpenPairsThenTheLowestFloor holds FitFloor to RC7 of
// dispatch://INFRA-5538: the floor is the value with the highest agent-part nDCG@10 among those
// where RC8 holds; among values that tie, the one with the highest open-pair count; then the
// lowest value. Each row is a table of floors, most with equal nDCG@10.
func TestTheFloorFitBreaksTiesByOpenPairsThenTheLowestFloor(t *testing.T) {
	t.Parallel()
	current := RelatedCounts{OpenPairs: 10, EveryPairs: 20}
	for _, row := range []struct {
		name    string
		scores  []FloorScore
		want    Floor
		refused []Floor
	}{
		{
			name: "of floors with one nDCG@10 and one open-pair count, the lowest floor",
			scores: []FloorScore{
				{Floor: 40, NDCG: 0.5, OpenPairs: 12, EveryPairs: 22},
				{Floor: 20, NDCG: 0.5, OpenPairs: 12, EveryPairs: 22},
				{Floor: 30, NDCG: 0.5, OpenPairs: 12, EveryPairs: 22},
			},
			want: 20,
		},
		{
			name: "of floors with one nDCG@10, the highest open-pair count, whatever its floor",
			scores: []FloorScore{
				{Floor: 20, NDCG: 0.5, OpenPairs: 11, EveryPairs: 25},
				{Floor: 30, NDCG: 0.5, OpenPairs: 13, EveryPairs: 21},
				{Floor: 40, NDCG: 0.5, OpenPairs: 12, EveryPairs: 30},
			},
			want: 30,
		},
		{
			name: "of floors with one nDCG@10 and the highest open-pair count twice, the lower of the two",
			scores: []FloorScore{
				{Floor: 50, NDCG: 0.5, OpenPairs: 13, EveryPairs: 21},
				{Floor: 20, NDCG: 0.5, OpenPairs: 11, EveryPairs: 25},
				{Floor: 30, NDCG: 0.5, OpenPairs: 13, EveryPairs: 40},
			},
			want: 30,
		},
		{
			name: "a higher nDCG@10 wins over a higher open-pair count and a lower floor",
			scores: []FloorScore{
				{Floor: 10, NDCG: 0.5, OpenPairs: 15, EveryPairs: 25},
				{Floor: 35, NDCG: 0.6, OpenPairs: 10, EveryPairs: 20},
			},
			want: 35,
		},
		{
			name: "a floor where RC8 does not hold is not chosen, by either count, and is shown refused",
			scores: []FloorScore{
				{Floor: 10, NDCG: 0.7, OpenPairs: 9, EveryPairs: 30},
				{Floor: 15, NDCG: 0.65, OpenPairs: 30, EveryPairs: 19},
				{Floor: 25, NDCG: 0.5, OpenPairs: 10, EveryPairs: 20},
				{Floor: 60, NDCG: 0.5, OpenPairs: 10, EveryPairs: 20},
				{Floor: 45, NDCG: 0.4, OpenPairs: 2, EveryPairs: 2},
			},
			want:    25,
			refused: []Floor{10, 15},
		},
	} {
		fit, err := FitFloor(row.scores, current)
		if err != nil {
			t.Errorf("%s: %v", row.name, err)
			continue
		}
		var refused []Floor
		for _, score := range fit.Refused {
			refused = append(refused, score.Floor)
		}
		if fit.Chosen.Floor != row.want || !slices.Equal(refused, row.refused) {
			t.Errorf("%s: the fit chose %s and showed %v refused, want %s and %v", row.name, fit.Chosen.Floor, refused, row.want, row.refused)
		}
	}

	for _, row := range []struct {
		name   string
		scores []FloorScore
		want   string
	}{
		{"the control floor is fused and never fitted", []FloorScore{{Floor: ControlFloor, NDCG: 0.5, OpenPairs: 10, EveryPairs: 20}}, "outside the fitted floors"},
		{"a floor scored twice", []FloorScore{{Floor: 25, NDCG: 0.5, OpenPairs: 10, EveryPairs: 20}, {Floor: 25, NDCG: 0.6, OpenPairs: 10, EveryPairs: 20}}, "scored twice"},
		{"RC8 holding at no floor", []FloorScore{{Floor: 25, NDCG: 0.5, OpenPairs: 9, EveryPairs: 20}}, "RC8 holds at no floor"},
	} {
		if _, err := FitFloor(row.scores, current); err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: the fit answered %v, want a refusal saying %q", row.name, err, row.want)
		}
	}

	if floors := FittedFloors(); len(floors) != 91 || floors[0].String() != "0.00" || floors[25].Value() != 0.25 || floors[90].String() != "0.90" || ControlFloor.String() != "1.01" {
		t.Errorf("the fitted floors are %d from %s to %s, and the control floor %s; want 91 from 0.00 to 0.90, and 1.01", len(floors), floors[0], floors[len(floors)-1], ControlFloor)
	}
}

// floorTableEnv names the table TestFloorFit fits.
const floorTableEnv = "DISPATCH_EMBED_FLOOR_TABLE"

// floorTable is the file TestFloorFit reads: the two counts of RC8 for the current set, and what
// was measured at each floor.
type floorTable struct {
	Current struct {
		OpenPairs  *int `json:"open_pairs"`
		EveryPairs *int `json:"every_pairs"`
	} `json:"current"`
	Floors []struct {
		Floor      *float64 `json:"floor"`
		NDCG       *float64 `json:"ndcg10"`
		OpenPairs  *int     `json:"open_pairs"`
		EveryPairs *int     `json:"every_pairs"`
	} `json:"floors"`
}

// TestFloorFit fits the floor of a measured table (FitFloor), for embed-harness.sh's fit-floor
// mode: the file DISPATCH_EMBED_FLOOR_TABLE names holds, as JSON, `current`, the open-pair and
// every-pair counts of RC8 for the current set, and `floors`, one object a floor with its `floor`,
// the agent part's `ndcg10` of that floor's fused run on the tuning half as score_set.py prints
// it, and the `open_pairs` and `every_pairs` TestRelatedRecallOnDuplicates gives the chosen model
// and text at that floor. It prints the fitted floor and each floor of a higher nDCG@10, which
// RC8 does not hold at. It reads no database.
func TestFloorFit(t *testing.T) {
	t.Parallel()
	path := os.Getenv(floorTableEnv)
	if path == "" {
		t.Skip(floorTableEnv + " names the table of floors to fit (scripts/embed-harness.sh fit-floor); CI leaves it unset")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var table floorTable
	if err := strict(data, &table); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if table.Current.OpenPairs == nil || table.Current.EveryPairs == nil {
		t.Fatalf("%s: current needs open_pairs and every_pairs, the current set's counts of RC8", path)
	}
	scores := make([]FloorScore, len(table.Floors))
	for index, row := range table.Floors {
		if row.Floor == nil || row.NDCG == nil || row.OpenPairs == nil || row.EveryPairs == nil {
			t.Fatalf("%s: floor %d of the table needs floor, ndcg10, open_pairs and every_pairs", path, index+1)
		}
		floor, err := FloorOf(*row.Floor)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		scores[index] = FloorScore{Floor: floor, NDCG: *row.NDCG, OpenPairs: *row.OpenPairs, EveryPairs: *row.EveryPairs}
	}
	current := RelatedCounts{OpenPairs: *table.Current.OpenPairs, EveryPairs: *table.Current.EveryPairs}
	fit, err := FitFloor(scores, current)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the fitted floor is %s: nDCG@10 %v, %d open pairs and %d of every pair, against the current set's %d and %d, over %d floors",
		fit.Chosen.Floor, fit.Chosen.NDCG, fit.Chosen.OpenPairs, fit.Chosen.EveryPairs, current.OpenPairs, current.EveryPairs, len(scores))
	for _, refused := range fit.Refused {
		t.Logf("the floor %s scores a higher nDCG@10, %v, and RC8 does not hold at it: %d open pairs and %d of every pair",
			refused.Floor, refused.NDCG, refused.OpenPairs, refused.EveryPairs)
	}
}
