package deliveryrank

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/issues"
)

var epoch = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func own(key, board string, minute int) Base {
	project, _, _ := strings.Cut(key, "-")
	return Base{Issue: key, Project: project, Board: board, CreatedAt: epoch.Add(time.Duration(minute) * time.Minute)}
}

func TestCompare(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b Base
		want Order
	}{
		{"board rank first", own("CORE-9", "a", 9), own("CORE-1", "b", 0), Higher},
		{"board rank in byte order", own("CORE-1", "Z", 0), own("CORE-2", "a", 0), Higher},
		{"a board rank before its own extension", own("CORE-1", "a", 5), own("CORE-2", "a0", 0), Higher},
		{"equal board rank, earlier creation", own("CORE-2", "m", 0), own("CORE-1", "m", 1), Higher},
		{"equal board rank and creation, key in byte order", own("CORE-11", "m", 0), own("CORE-2", "m", 0), Higher},
		{"across projects, board rank", own("ZED-1", "a", 9), own("ALPHA-1", "b", 0), Higher},
		{"across projects, equal board rank, earlier creation whatever the keys", own("ZED-1", "m", 0), own("ALPHA-1", "m", 1), Higher},
		{"across projects, equal board rank and creation, key", own("ALPHA-1", "m", 0), own("ZED-1", "m", 0), Higher},
		{"one issue", own("CORE-1", "a", 0), own("CORE-1", "a", 0), Same},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Compare(tc.a, tc.b); got != tc.want {
				t.Fatalf("Compare(a, b) = %v, want %v", got, tc.want)
			}
			if got := Compare(tc.b, tc.a); got != -tc.want {
				t.Fatalf("Compare(b, a) = %v, want %v", got, -tc.want)
			}
		})
	}
}

func TestHighest(t *testing.T) {
	ranks := []Base{own("CORE-3", "m", 0), own("OTHER-1", "c", 5), own("CORE-1", "c", 2), own("CORE-2", "z", 0)}
	if got := Highest(ranks...); got != ranks[2] {
		t.Fatalf("Highest = %+v, want %+v", got, ranks[2])
	}
	if got := Highest(ranks[0]); got != ranks[0] {
		t.Fatalf("Highest of one rank = %+v, want it", got)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("Highest of no ranks did not panic")
		}
	}()
	Highest()
}

func TestCompareRanked(t *testing.T) {
	top := own("OTHER-1", "a", 0)
	inheritor := Ranked{Own: own("CORE-9", "z", 0), Effective: top}
	for _, tc := range []struct {
		name string
		a, b Ranked
		want Order
	}{
		{"an inherited rank above a higher own rank", inheritor, Ranked{own("CORE-1", "b", 0), own("CORE-1", "b", 0)}, Higher},
		{"one effective rank, then own rank", Ranked{own("CORE-2", "y", 0), top}, inheritor, Higher},
		{"the lender above the issue that inherits its rank", Ranked{top, top}, inheritor, Higher},
		{"one issue", inheritor, inheritor, Same},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompareRanked(tc.a, tc.b); got != tc.want {
				t.Fatalf("CompareRanked(a, b) = %v, want %v", got, tc.want)
			}
			if got := CompareRanked(tc.b, tc.a); got != -tc.want {
				t.Fatalf("CompareRanked(b, a) = %v, want %v", got, -tc.want)
			}
		})
	}
}

func TestCompareAdmission(t *testing.T) {
	active := Standing{Active: true, Eligible: true}
	waiting := Standing{Eligible: true}
	at := func(key, board string, minute int, standing Standing) Admission {
		base := own(key, board, minute)
		return Admission{Ranked: Ranked{Own: base, Effective: base}, Standing: standing}
	}
	for _, tc := range []struct {
		name string
		a, b Admission
		want Order
	}{
		{"at one rank the eligible active issue comes before the older issue in todo",
			at("CORE-2", "m", 5, active), at("CORE-1", "m", 0, waiting), Higher},
		{"a higher rank comes before the eligible active issue at the rank below",
			at("CORE-1", "a", 0, waiting), at("CORE-2", "m", 5, active), Higher},
		{"an active issue no blocker of which is met takes no turn from the issue in todo",
			at("CORE-1", "m", 0, waiting), at("CORE-2", "m", 5, Standing{Active: true}), Higher},
		{"at one rank the eligible active issue comes before the older active issue that is blocked",
			at("CORE-2", "m", 5, active), at("CORE-1", "m", 0, Standing{Active: true}), Higher},
		{"two issues of no rank keep the order of their creation",
			at("CORE-1", "", 0, waiting), at("CORE-2", "", 5, active), Higher},
		{"two eligible active issues at one rank keep the order of their creation",
			at("CORE-1", "m", 0, active), at("CORE-2", "m", 5, active), Higher},
		{"an eligible issue of a status that waits for no slot takes no turn from the issue in todo",
			at("CORE-1", "m", 0, waiting), at("CORE-2", "m", 5, Standing{Eligible: true}), Higher},
		{"at one rank the eligible active issue that inherits it comes before the issue in todo",
			Admission{Ranked: Ranked{Own: own("CORE-9", "z", 9), Effective: own("OTHER-1", "m", 0)}, Standing: active},
			at("CORE-1", "m", 0, waiting), Higher},
		{"one issue", at("CORE-1", "m", 0, active), at("CORE-1", "m", 0, active), Same},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompareAdmission(tc.a, tc.b); got != tc.want {
				t.Fatalf("CompareAdmission(a, b) = %v, want %v", got, tc.want)
			}
			if got := CompareAdmission(tc.b, tc.a); got != -tc.want {
				t.Fatalf("CompareAdmission(b, a) = %v, want %v", got, -tc.want)
			}
		})
	}
}

// TestTheSortKeyOfAnAdmissionOrdersAsCompareAdmission holds the byte order of two sort keys to
// CompareAdmission, over each pair of a set whose boards, times and keys start with one another.
func TestTheSortKeyOfAnAdmissionOrdersAsCompareAdmission(t *testing.T) {
	var bases []Base
	for _, board := range []string{"", "Z", "a", "a0", "aZ"} {
		for _, key := range []string{"A-1", "A-10", "AB-1"} {
			first := own(key, board, 0)
			second := first
			second.CreatedAt = first.CreatedAt.Add(time.Microsecond).In(time.FixedZone("west", -3600))
			bases = append(bases, first, second)
		}
	}
	var admissions []Admission
	for _, standing := range []Standing{{Eligible: true}, {Active: true}, {Active: true, Eligible: true}} {
		for index, base := range bases {
			for _, effective := range []Base{base, bases[0], bases[index/2], bases[len(bases)-1-index]} {
				admissions = append(admissions, Admission{Ranked: Ranked{Own: base, Effective: effective}, Standing: standing})
			}
		}
	}
	for _, a := range admissions {
		for _, b := range admissions {
			if got, want := Order(strings.Compare(a.SortKey(), b.SortKey())), CompareAdmission(a, b); got != want {
				t.Fatalf("the sort keys %q and %q compare as %v, and the admissions as %v", a.SortKey(), b.SortKey(), got, want)
			}
		}
	}
}

func TestOneRankHasOneOrderWhateverOrderItsIssuesAreReadIn(t *testing.T) {
	data := buildTestLoaded(own("CORE-1", "m", 0), own("CORE-2", "m", 1), own("CORE-3", "m", 2))
	data.standing = map[string]Standing{
		"CORE-1": {Eligible: true},
		"CORE-2": {Active: true},
		"CORE-3": {Active: true, Eligible: true},
	}
	want := []string{"CORE-3", "CORE-1", "CORE-2"}
	for _, keys := range [][]string{
		{"CORE-1", "CORE-2", "CORE-3"}, {"CORE-1", "CORE-3", "CORE-2"}, {"CORE-2", "CORE-1", "CORE-3"},
		{"CORE-2", "CORE-3", "CORE-1"}, {"CORE-3", "CORE-1", "CORE-2"}, {"CORE-3", "CORE-2", "CORE-1"},
	} {
		if got := data.inRankOrder(keys); !slices.Equal(got, want) {
			t.Errorf("order of %v = %v, want %v", keys, got, want)
		}
	}
}

func buildTestLoaded(bases ...Base) Loaded {
	data := Loaded{ranked: map[string]Ranked{}, readSet: issues.RankReadSet{
		Issues: map[string]int64{"CORE-1": 11}, Projects: map[string]int64{"CORE": 1},
	}}
	for _, base := range bases {
		data.ranked[base.Issue] = Ranked{base, base}
	}
	return data
}

func coreBases() []Base {
	return []Base{
		own("CORE-1", "a", 0), own("CORE-2", "e", 0), own("CORE-3", "b", 0), own("CORE-4", "c", 0),
		own("CORE-5", "d", 0), own("CORE-6", "f", 0), own("CORE-7", "g", 0),
	}
}

var (
	coreReturned = []string{"CORE-3", "CORE-6", "CORE-1"}
	coreStarting = []string{"CORE-2", "CORE-7", "CORE-5", "CORE-4"}
)

func TestBuildAnswer(t *testing.T) {
	waiting := []string{"CORE-1", "CORE-2", "CORE-3", "CORE-5", "CORE-7"}
	data := buildTestLoaded(coreBases()...)
	got := BuildAnswer("CORE", coreReturned, coreStarting, []string{"CORE-6", "CORE-4"}, waiting, data)
	want := Answer{
		Project: "CORE",
		Bands:   []issues.RankBand{{Band: All, Returned: []string{"CORE-3", "CORE-6", "CORE-1"}, Starting: []string{"CORE-4", "CORE-5", "CORE-2", "CORE-7"}}},
		First:   "CORE-3",
		Holders: []issues.RankHolder{{Issue: "CORE-6", BelowFirst: true}, {Issue: "CORE-4", BelowFirst: true}},
		ReadSet: data.readSet,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BuildAnswer = %+v, want %+v", got, want)
	}
	t.Run("one part of the line", func(t *testing.T) {
		for _, tc := range []struct {
			name               string
			returned, starting []string
			want               issues.RankBand
		}{
			{"returned alone", []string{"CORE-6", "CORE-1"}, nil, issues.RankBand{Band: All, Returned: []string{"CORE-6", "CORE-1"}, Starting: []string{}}},
			{"starting alone", nil, []string{"CORE-7", "CORE-1"}, issues.RankBand{Band: All, Returned: []string{}, Starting: []string{"CORE-1", "CORE-7"}}},
		} {
			got := BuildAnswer("CORE", tc.returned, tc.starting, nil, nil, data)
			if !reflect.DeepEqual(got.Bands, []issues.RankBand{tc.want}) {
				t.Errorf("%s: bands = %+v, want the one band %+v", tc.name, got.Bands, tc.want)
			}
		}
	})
	t.Run("empty input has no bands or holders", func(t *testing.T) {
		if got := BuildAnswer("CORE", nil, nil, nil, nil, Loaded{}); got.Bands == nil || len(got.Bands) != 0 || got.Holders == nil || len(got.Holders) != 0 || got.First != "" {
			t.Fatalf("BuildAnswer = %+v, want empty slices of bands and holders and no first", got)
		}
	})
	t.Run("unread", func(t *testing.T) {
		refusal := &issues.RankUnread{Code: RankBound, Reason: "a bound"}
		if got := BuildAnswer("CORE", coreReturned, coreStarting, nil, nil, Loaded{Unread: refusal}); !reflect.DeepEqual(got, Answer{Project: "CORE", Unread: refusal}) {
			t.Fatalf("BuildAnswer = %+v, want only the unread result", got)
		}
	})
}

func TestBuildAnswerFirst(t *testing.T) {
	for _, tc := range []struct {
		name    string
		waiting []string
		want    string
	}{
		{"returned keep the order sent", []string{"CORE-1", "CORE-3"}, "CORE-3"},
		{"returned before a higher starting key", []string{"CORE-4", "CORE-6"}, "CORE-6"},
		{"starting keys in rank order", []string{"CORE-7", "CORE-2"}, "CORE-2"},
		{"no waiting key", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holding := []string{"CORE-6", "CORE-4"}
			got := BuildAnswer("CORE", coreReturned, coreStarting, holding, tc.waiting, buildTestLoaded(coreBases()...))
			if got.First != tc.want {
				t.Fatalf("first = %q, want %q", got.First, tc.want)
			}
			if tc.want == "" && !reflect.DeepEqual(got.Holders, []issues.RankHolder{{Issue: "CORE-6"}, {Issue: "CORE-4"}}) {
				t.Fatalf("holders = %+v, want none below a first that does not exist", got.Holders)
			}
		})
	}
}

func TestBuildAnswerBelowFirst(t *testing.T) {
	z := own("OTHER-1", "30", 0)
	w := own("CORE-2", "50", 0)
	h := own("CORE-3", "60", 0)
	g := own("CORE-4", "90", 0)
	b := own("CORE-5", "70", 0)
	data := buildTestLoaded(w, g)
	data.ranked[h.Issue] = Ranked{h, z}
	data.ranked[b.Issue] = Ranked{b, w}
	starting, holding := []string{w.Issue}, []string{h.Issue, g.Issue, b.Issue}

	got := BuildAnswer("CORE", nil, starting, holding, []string{w.Issue}, data)
	want := []issues.RankHolder{{Issue: h.Issue}, {Issue: g.Issue, BelowFirst: true}, {Issue: b.Issue, BelowFirst: true}}
	if got.First != w.Issue || !reflect.DeepEqual(got.Holders, want) {
		t.Fatalf("first %q, holders %+v; want first %s and holders %+v", got.First, got.Holders, w.Issue, want)
	}
	got = BuildAnswer("CORE", nil, starting, holding, nil, data)
	want = []issues.RankHolder{{Issue: h.Issue}, {Issue: g.Issue}, {Issue: b.Issue}}
	if got.First != "" || !reflect.DeepEqual(got.Holders, want) {
		t.Fatalf("with no waiting key: first %q, holders %+v; want no first and no holder below it", got.First, got.Holders)
	}
}

func TestAnswerHolders(t *testing.T) {
	data := buildTestLoaded()
	add := func(key, board string) {
		base := own(key, board, 0)
		data.ranked[key] = Ranked{base, base}
	}
	holding := []string{"CORE-901", "CORE-902", "CORE-903"}
	add(holding[0], "a000")
	add(holding[1], "y1")
	add(holding[2], "y2")
	var returned, starting, waiting []string
	line := func(from, to int) {
		for n := from; n <= to; n++ {
			key := fmt.Sprintf("CORE-%d", n)
			add(key, fmt.Sprintf("a%03d", n))
			if n <= 10 {
				returned = append(returned, key)
			} else {
				starting = append(starting, key)
			}
		}
	}
	line(1, 50)
	for n := 31; n <= 50; n++ {
		waiting = append(waiting, fmt.Sprintf("CORE-%d", n))
	}
	want := []issues.RankHolder{{Issue: holding[0]}, {Issue: holding[1], BelowFirst: true}, {Issue: holding[2], BelowFirst: true}}
	answer := BuildAnswer("CORE", returned, starting, holding, waiting, data)
	if answer.First != "CORE-31" || !reflect.DeepEqual(answer.Holders, want) {
		t.Fatalf("first %q, holders %+v; want first CORE-31 and holders %+v", answer.First, answer.Holders, want)
	}
	part, err := json.Marshal(answer.Holders)
	if err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(part, &entries); err != nil {
		t.Fatal(err)
	}
	for i, entry := range entries {
		_, named := entry["issue"].(string)
		_, below := entry["below_first"].(bool)
		if len(entry) != 2 || !named || !below {
			t.Fatalf("holder entry %d = %v, want exactly its issue and below_first", i, entry)
		}
	}
	for _, key := range slices.Concat(returned, starting) {
		if strings.Contains(string(part), `"`+key+`"`) {
			t.Fatalf("the holders' part names line key %s: %s", key, part)
		}
	}

	line(51, 100)
	more := BuildAnswer("CORE", returned, starting, holding, waiting, data)
	again, err := json.Marshal(more.Holders)
	if err != nil {
		t.Fatal(err)
	}
	if more.First != answer.First || !reflect.DeepEqual(more.Holders, answer.Holders) || len(again) != len(part) {
		t.Fatalf("with 50 more line keys: first %q, holders %s (%d bytes); want %q, %s (%d bytes)",
			more.First, again, len(again), answer.First, part, len(part))
	}
}

func TestBuildAcross(t *testing.T) {
	b1, a1, c1, a2 := own("B-1", "10", 0), own("A-1", "90", 0), own("C-1", "95", 0), own("A-2", "50", 0)
	d1 := own("D-1", "20", 0)
	data := buildTestLoaded(b1, a2)
	data.ranked[a1.Issue] = Ranked{a1, b1}
	data.ranked[c1.Issue] = Ranked{c1, d1}
	bInput, dInput := &rankInput{base: b1}, &rankInput{base: d1}
	aInput := &rankInput{base: a1, lenders: []*rankInput{bInput}}
	cInput := &rankInput{base: c1, lenders: []*rankInput{dInput}}
	aInput.resolve()
	cInput.resolve()
	data.explanation = &rankExplanation{inputs: map[string]*rankInput{
		"B-1": bInput, "A-1": aInput, "C-1": cInput, "D-1": dInput, "A-2": {base: a2},
	}}
	got := BuildAcross([]string{"A-2", "C-1", "A-1", "B-1"}, data)
	want := wantAcross(
		OrderEntry{Issue: "B-1"},
		OrderEntry{Issue: "A-1", Inherits: true, RankSource: "B-1",
			RankChain: []RankLink{{"B-1", "A-1"}}, RankInputs: []string{"B-1"}},
		OrderEntry{Issue: "C-1", Inherits: true, RankSource: "D-1",
			RankChain: []RankLink{{"D-1", "C-1"}}, RankInputs: []string{"D-1"}},
		OrderEntry{Issue: "A-2"},
	)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BuildAcross = %+v, want %+v", got, want)
	}
	encoded, err := json.Marshal(got.Order)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(encoded), "rank_source") != 2 {
		t.Fatalf("order %s names a source of an issue that inherits none", encoded)
	}
	if empty := BuildAcross(nil, newLoaded()); empty.Order == nil || len(empty.Order) != 0 || empty.Unread != nil {
		t.Fatalf("BuildAcross of no keys = %+v, want an empty order", empty)
	}
}

func wantAcross(entries ...OrderEntry) Across {
	for i := range entries {
		if entries[i].RankChain == nil {
			entries[i].RankChain = []RankLink{}
		}
		if entries[i].RankInputs == nil {
			entries[i].RankInputs = []string{}
		}
		if entries[i].DoneBoundary == nil {
			entries[i].DoneBoundary = []string{}
		}
	}
	return Across{Order: entries, StackLending: []StackLending{}}
}
