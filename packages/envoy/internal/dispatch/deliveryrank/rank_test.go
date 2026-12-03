package deliveryrank

import (
	"reflect"
	"slices"
	"testing"
)

func TestParseSetting(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  Setting
	}{
		{"priority_first", PriorityFirst},
		{"board_rank_alone", BoardRankAlone},
		{"", ""},
		{"PriorityFirst", ""},
	} {
		t.Run(tc.input, func(t *testing.T) {
			got, err := ParseSetting(tc.input)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("ParseSetting(%q) = %q, %v, want %q", tc.input, got, err, tc.want)
			}
		})
	}
}

func TestCompare(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b Base
		want Order
	}{
		{"priority before board", Base{"CORE-1", "CORE", PriorityFirst, new(0), "z"}, Base{"CORE-2", "CORE", PriorityFirst, new(1), "a"}, Higher},
		{"board breaks equal priority", Base{"CORE-1", "CORE", PriorityFirst, new(2), "A"}, Base{"CORE-2", "CORE", PriorityFirst, new(2), "a"}, Higher},
		{"none below priority", Base{"CORE-1", "CORE", PriorityFirst, nil, "a"}, Base{"CORE-2", "CORE", PriorityFirst, new(3), "z"}, Below},
		{"board alone ignores priority", Base{"CORE-1", "CORE", BoardRankAlone, nil, "a"}, Base{"CORE-2", "CORE", BoardRankAlone, new(0), "z"}, Higher},
		{"same issue", Base{"CORE-1", "CORE", PriorityFirst, new(0), "a"}, Base{"CORE-1", "CORE", PriorityFirst, new(1), "z"}, Same},
		{"same rank", Base{"CORE-1", "CORE", PriorityFirst, nil, "a"}, Base{"CORE-2", "CORE", PriorityFirst, nil, "a"}, Same},
		{"cross-project higher priority", Base{"CORE-1", "CORE", PriorityFirst, new(0), "z"}, Base{"OTHER-1", "OTHER", PriorityFirst, new(2), "a"}, Higher},
		{"cross-project equal priority", Base{"CORE-1", "CORE", PriorityFirst, new(2), "z"}, Base{"OTHER-1", "OTHER", PriorityFirst, new(2), "a"}, None},
		{"cross-project priority above none", Base{"CORE-1", "CORE", PriorityFirst, new(3), "z"}, Base{"OTHER-1", "OTHER", PriorityFirst, nil, "a"}, Higher},
		{"cross-project both without priority", Base{"CORE-1", "CORE", PriorityFirst, nil, "z"}, Base{"OTHER-1", "OTHER", PriorityFirst, nil, "a"}, None},
		{"cross-project board alone", Base{"CORE-1", "CORE", BoardRankAlone, new(0), "a"}, Base{"OTHER-1", "OTHER", PriorityFirst, new(3), "z"}, None},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Compare(tc.a, tc.b); got != tc.want {
				t.Fatalf("Compare(a, b) = %v, want %v", got, tc.want)
			}
			want := tc.want
			if want == Higher || want == Below {
				want = -want
			}
			if got := Compare(tc.b, tc.a); got != want {
				t.Fatalf("Compare(b, a) = %v, want %v", got, want)
			}
		})
	}
}

func TestNormalizeAndAbove(t *testing.T) {
	c := Base{"CORE-1", "CORE", PriorityFirst, new(3), "a"}
	b := Base{"CORE-2", "CORE", PriorityFirst, new(2), "b"}
	d := Base{"CORE-3", "CORE", PriorityFirst, new(1), "c"}
	incomparable := Base{"OTHER-1", "OTHER", BoardRankAlone, new(0), "z"}
	t.Run("transitive inheritance and duplicates", func(t *testing.T) {
		fromB := Normalize([]Base{b, d})
		if got := Normalize(append([]Base{c}, fromB...)); !slices.Equal(got, Effective{d}) {
			t.Fatalf("C inherits D through B, got %v", got)
		}
		want := Effective{d, incomparable}
		if got := Normalize([]Base{c, b, d, d, incomparable}); !slices.Equal(got, want) {
			t.Fatalf("Normalize = %v, want %v", got, want)
		}
	})
	t.Run("one rank must outrank every member", func(t *testing.T) {
		if !Above(Effective{d, incomparable}, Effective{b}) {
			t.Fatal("D should outrank B even with an incomparable rank alongside D")
		}
		if Above(Effective{d}, Effective{b, incomparable}) || Above(Effective{b, incomparable}, Effective{d}) {
			t.Fatal("neither set ranks above the other")
		}
		betterOther := Base{"OTHER-2", "OTHER", BoardRankAlone, nil, "a"}
		if Above(Effective{d, betterOther}, Effective{b, incomparable}) {
			t.Fatal("two witnesses outranking one member each do not establish Above")
		}
	})
}

func TestBandOf(t *testing.T) {
	own := Base{"CORE-1", "CORE", PriorityFirst, new(3), "a"}
	for _, tc := range []struct {
		name    string
		setting Setting
		lender  Base
		want    Band
	}{
		{"foreign priority raises band", PriorityFirst, Base{"OTHER-1", "OTHER", PriorityFirst, new(1), "a"}, P1},
		{"board-only lender does not raise band", PriorityFirst, Base{"OTHER-1", "OTHER", BoardRankAlone, new(1), "a"}, P3},
		{"board rank alone has one band", BoardRankAlone, Base{"OTHER-1", "OTHER", PriorityFirst, new(1), "a"}, All},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := own
			base.Setting = tc.setting
			if got := BandOf(tc.setting, Normalize([]Base{base, tc.lender})); got != tc.want {
				t.Fatalf("BandOf = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStartOrderExactSubset(t *testing.T) {
	x := Base{"CORE-1", "CORE", PriorityFirst, new(2), "z"}
	y := Base{"CORE-2", "CORE", PriorityFirst, new(2), "a"}
	z := Base{"CORE-3", "CORE", PriorityFirst, new(2), "m"}
	xRank := Normalize([]Base{x, {"CORE-4", "CORE", PriorityFirst, new(2), "A"}})
	zRank := Normalize([]Base{z, {"BOARD-1", "BOARD", BoardRankAlone, nil, "a"}})
	xc, yc, zc := Candidate{x, xRank}, Candidate{y, Effective{y}}, Candidate{z, zRank}
	for _, tc := range []struct {
		name string
		set  []Candidate
		want []string
	}{
		{"full set", []Candidate{xc, yc, zc}, []string{z.Issue, x.Issue, y.Issue}},
		// Negative control: ordering the whole project once and filtering it to {Y,Z} gives Z,Y.
		{"without X", []Candidate{zc, yc}, []string{y.Issue, z.Issue}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StartOrder(tc.set); !slices.Equal(got, tc.want) {
				t.Fatalf("StartOrder = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStartOrderKeyTieBreak(t *testing.T) {
	t.Run("numeric suffix within same prefix", func(t *testing.T) {
		var candidates []Candidate
		for _, key := range []string{"CORE-100", "CORE-11", "CORE-2"} {
			base := Base{key, "CORE", BoardRankAlone, nil, "a"}
			candidates = append(candidates, Candidate{base, Effective{base}})
		}
		want := []string{"CORE-2", "CORE-11", "CORE-100"}
		if got := StartOrder(candidates); !slices.Equal(got, want) {
			t.Fatalf("StartOrder = %v, want %v", got, want)
		}
	})
	t.Run("whole key across prefixes", func(t *testing.T) {
		if !issueKeyLess("AA-10", "AB-1") || issueKeyLess("AB-1", "AA-10") {
			t.Fatal("AA-10 must sort before AB-1 in byte order")
		}
	})
}

func TestBuildAnswer(t *testing.T) {
	for _, tc := range []struct {
		setting Setting
		want    []BandEntries
		holders []Holder
	}{
		{PriorityFirst, []BandEntries{
			{P0, []string{}, []string{"CORE-4"}},
			{P1, []string{"CORE-3", "CORE-1"}, []string{"CORE-5", "CORE-2"}},
			{P3, []string{"CORE-6"}, []string{}},
			{Unprioritized, []string{}, []string{"CORE-7"}},
		}, []Holder{
			{Issue: "CORE-6", Above: []string{"CORE-4", "CORE-3", "CORE-1", "CORE-5", "CORE-2"}},
			{Issue: "CORE-4", Above: []string{}},
		}},
		{BoardRankAlone, []BandEntries{
			{All, []string{"CORE-3", "CORE-6", "CORE-1"}, []string{"CORE-4", "CORE-5", "CORE-2", "CORE-7"}},
		}, []Holder{
			{Issue: "CORE-6", Above: []string{"CORE-3", "CORE-1", "CORE-4", "CORE-5", "CORE-2"}},
			{Issue: "CORE-4", Above: []string{"CORE-3", "CORE-1"}},
		}},
	} {
		t.Run(string(tc.setting), func(t *testing.T) {
			data := Loaded{Setting: tc.setting, candidates: map[string]Candidate{}, readSet: ReadSet{
				Issues: map[string]int64{"CORE-1": 11}, Projects: map[string]int64{"CORE": 1},
			}, hiddenInputs: true}
			for _, base := range []Base{
				{"CORE-1", "CORE", tc.setting, new(1), "a"},
				{"CORE-2", "CORE", tc.setting, new(1), "e"},
				{"CORE-3", "CORE", tc.setting, new(1), "b"},
				{"CORE-4", "CORE", tc.setting, new(0), "c"},
				{"CORE-5", "CORE", tc.setting, new(1), "d"},
				{"CORE-6", "CORE", tc.setting, new(3), "f"},
				{"CORE-7", "CORE", tc.setting, nil, "g"},
			} {
				data.candidates[base.Issue] = Candidate{base, Effective{base}}
			}
			got := BuildAnswer("CORE", []string{"CORE-3", "CORE-6", "CORE-1"},
				[]string{"CORE-2", "CORE-7", "CORE-5", "CORE-4"}, []string{"CORE-6", "CORE-4"}, data)
			want := Answer{Project: "CORE", Setting: tc.setting, Bands: tc.want, Holders: tc.holders, ReadSet: data.readSet, HiddenInputs: true}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("BuildAnswer = %+v, want %+v", got, want)
			}
		})
	}
	t.Run("empty input has no bands or holders", func(t *testing.T) {
		if got := BuildAnswer("CORE", nil, nil, nil, Loaded{Setting: BoardRankAlone}); got.Bands == nil || len(got.Bands) != 0 || got.Holders == nil || len(got.Holders) != 0 {
			t.Fatalf("BuildAnswer = %+v, want empty slices of bands and holders", got)
		}
	})
}
