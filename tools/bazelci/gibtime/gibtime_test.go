package gibtime_test

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/gibtime"
)

// fixture is testdata/storage.json: c-replay's storage fixture, with its charges computed by hand.
type fixture struct {
	Window struct {
		Start time.Time `json:"start"`
		End   time.Time `json:"end"`
	} `json:"window"`
	Rules        []gibtime.Rule   `json:"rules"`
	Price        float64          `json:"price_per_gib_hour"`
	StartListing []gibtime.Object `json:"start_listing"`
	Writes       []gibtime.Object `json:"writes"`
	EndListing   []gibtime.Object `json:"end_listing"`
	Want         struct {
		Low     float64 `json:"low_gib_hours"`
		High    float64 `json:"high_gib_hours"`
		LowUSD  float64 `json:"low_dollars"`
		HighUSD float64 `json:"high_dollars"`
		Ranged  int     `json:"ranged"`
	} `json:"want"`
}

func readFixture(t *testing.T) fixture {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "storage.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestStorageFixtureChargesBothEnds(t *testing.T) {
	f := readFixture(t)
	r := gibtime.Compute(f.Window.Start, f.Window.End, f.StartListing, f.Writes, f.EndListing, f.Rules)
	if !near(r.LowGiBHours, f.Want.Low) || !near(r.HighGiBHours, f.Want.High) || r.Ranged != f.Want.Ranged {
		t.Errorf("low %v and high %v GiB-hours, %d objects counted as a range; want %v, %v and %d", r.LowGiBHours, r.HighGiBHours, r.Ranged, f.Want.Low, f.Want.High, f.Want.Ranged)
	}
	if low, high := r.LowGiBHours*f.Price, r.HighGiBHours*f.Price; !near(low, f.Want.LowUSD) || !near(high, f.Want.HighUSD) {
		t.Errorf("charges $%v and $%v, want $%v and $%v", low, high, f.Want.LowUSD, f.Want.HighUSD)
	}
	// The controls c-replay names: holding each object for the whole window, or keeping the
	// overwritten object's first size after the overwrite, gives other numbers.
	whole := 0.0
	for _, o := range append(append([]gibtime.Object{}, f.StartListing...), f.Writes...) {
		whole += float64(o.Size) / (1 << 30) * f.Window.End.Sub(f.Window.Start).Hours()
	}
	firstSize := f.Want.Low - 42 + 2*84 // cas/bbb's 2 GiB held to the end in place of 0.5 GiB
	for _, wrong := range []float64{whole, firstSize} {
		if near(r.LowGiBHours, wrong) || near(r.HighGiBHours, wrong) {
			t.Errorf("a wrong reading (%v GiB-hours) matches the computed one", wrong)
		}
	}
}

func TestADeletionNoRuleExplainsSpansTheWholeRest(t *testing.T) {
	// An object the end listing lacks with no rule for its prefix was deleted at a time no
	// record gives: its low end is its write, its high end the window's end.
	start, end := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	w := []gibtime.Object{{Name: "uploads/x", Generation: 1, Size: 1 << 30, TimeCreated: start.Add(6 * time.Hour)}}
	r := gibtime.Compute(start, end, nil, w, nil, []gibtime.Rule{{Prefix: "ac/", DaysSinceCustomTime: 30}})
	if !near(r.LowGiBHours, 0) || !near(r.HighGiBHours, 18) || r.Ranged != 0 || r.Unexplained != 1 {
		t.Errorf("%+v, want low 0, high 18 GiB-hours and one unexplained deletion", r)
	}
}
