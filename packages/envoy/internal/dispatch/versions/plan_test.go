package versions_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// fileText marks a file version in a planModel's texts.
const fileText = -1

// planForm is a stored row's form in a planModel: whole, a delta on base, or a file.
type planForm struct {
	form string
	base int
}

// planModel is the stored forms of one document's versions, numbered from 1, beside the text each
// holds (fileText for a file), as the pass would leave them after the saves and changes applied.
// hops and planRows are the buffers steps and rows reuse.
type planModel struct {
	texts    []int
	forms    []planForm
	hops     []int
	planRows []versions.PlanRow
}

// save appends a version whose text is text, or a file, stored whole as every write stores it.
func (m *planModel) save(text int) {
	m.texts = append(m.texts, text)
	if text == fileText {
		m.forms = append(m.forms, planForm{form: "file"})
		return
	}
	m.forms = append(m.forms, planForm{form: "whole"})
}

// document reports whether version number is a document version.
func (m *planModel) document(number int) bool {
	return number >= 1 && number <= len(m.texts) && m.texts[number-1] != fileText
}

// equalsNext reports whether version number and version number+1 are document versions of equal
// text.
func (m *planModel) equalsNext(number int) bool {
	return m.document(number) && m.document(number+1) && m.texts[number-1] == m.texts[number]
}

func (m *planModel) rows() []versions.PlanRow {
	m.planRows = m.planRows[:0]
	for i, form := range m.forms {
		m.planRows = append(m.planRows, versions.PlanRow{Number: i + 1, Form: form.form, Base: form.base, EqualsNext: m.equalsNext(i + 1)})
	}
	return m.planRows
}

// apply writes c as RepointStatement and DemoteStatement write it.
func (m *planModel) apply(c versions.Change) error {
	if c.Repoint {
		for number := c.Number; number < c.Base; number++ {
			if form := &m.forms[number-1]; form.form == "delta" && form.base < c.Base {
				form.base = c.Base
			}
		}
		return nil
	}
	if m.forms[c.Number-1].form != "whole" {
		return fmt.Errorf("demote %d onto %d: the row is %+v, not whole", c.Number, c.Base, m.forms[c.Number-1])
	}
	m.forms[c.Number-1] = planForm{form: "delta", base: c.Base}
	return nil
}

// steps is the most steps a read of any version walks to a whole row, and the version it is read
// from, as artifact_version_text walks it: a delta's base is a document version above it, and one
// whose base is not the version after it holds its base's text. It fails on a read the function
// refuses.
func (m *planModel) steps() (worst, from int, err error) {
	m.hops = slices.Grow(m.hops[:0], len(m.forms)+1)[:len(m.forms)+1]
	for number := len(m.forms); number >= 1; number-- {
		m.hops[number] = 0
		form := m.forms[number-1]
		if form.form != "delta" {
			continue
		}
		base := form.base
		switch {
		case base <= number || !m.document(base):
			return 0, 0, fmt.Errorf("version %d names base %d, which is not a document version above it", number, base)
		case base != number+1 && m.texts[base-1] != m.texts[number-1]:
			return 0, 0, fmt.Errorf("version %d names base %d, which is not the version after it and holds other text", number, base)
		}
		m.hops[number] = 1 + m.hops[base]
		if m.hops[number] > worst {
			worst, from = m.hops[number], number
		}
	}
	return worst, from, nil
}

// requireWithinSteps fails t where a read of some version walks more than 15 steps or is refused.
func (m *planModel) requireWithinSteps(t *testing.T, when func() string) {
	t.Helper()
	worst, from, err := m.steps()
	if err != nil {
		t.Fatalf("%s: %v", when(), err)
	}
	if worst > 15 {
		t.Fatalf("%s: a read of version %d walks %d steps to a whole row, past 15", when(), from, worst)
	}
}

// pass applies Plan's changes to m one at a time, holding every read within 15 steps after each,
// then holds the rule's properties against the forms before them, and a second application to
// change nothing.
func (m *planModel) pass(t *testing.T, label func() string) {
	t.Helper()
	before := slices.Clone(m.forms)
	changes := versions.Plan(m.rows())
	for i, c := range changes {
		if err := m.apply(c); err != nil {
			t.Fatalf("%s: change %d of %d: %v", label(), i+1, len(changes), err)
		}
		m.requireWithinSteps(t, func() string { return fmt.Sprintf("%s, after change %d of %d (%+v)", label(), i+1, len(changes), c) })
	}
	m.requireTheRule(t, label, before)
	if again := versions.Plan(m.rows()); len(again) > 0 {
		t.Fatalf("%s: a second application changes %v", label(), again)
	}
}

// requireTheRule holds m, after a whole application of Plan, to the rule's properties: the newest
// document version is whole, every delta names the version after it (a top) or its run's top (a
// member), no member is whole, every read is within 15 steps, and since before no delta became
// whole, no top's base moved and no member's base went down.
func (m *planModel) requireTheRule(t *testing.T, label func() string, before []planForm) {
	t.Helper()
	top := 0
	for number := len(m.forms); number >= 1; number-- {
		member := m.equalsNext(number)
		if !member {
			top = number
		}
		form := m.forms[number-1]
		if !m.document(number) {
			continue
		}
		if member && form.form != "delta" {
			t.Fatalf("%s: member %d is %+v, holding a body", label(), number, form)
		}
		if form.form == "delta" {
			want := number + 1
			if member {
				want = top
			}
			if form.base != want {
				t.Fatalf("%s: version %d is a delta on %d, want %d", label(), number, form.base, want)
			}
		}
		if number > len(before) || before[number-1].form != "delta" {
			continue
		}
		was := before[number-1]
		switch {
		case form.form != "delta":
			t.Fatalf("%s: version %d was a delta on %d and is now %+v", label(), number, was.base, form)
		case !member && form.base != was.base:
			t.Fatalf("%s: top %d moved from base %d to %d", label(), number, was.base, form.base)
		case member && form.base < was.base:
			t.Fatalf("%s: member %d moved down from base %d to %d", label(), number, was.base, form.base)
		}
	}
	for number := len(m.forms); number >= 1; number-- {
		if m.document(number) {
			if m.forms[number-1].form != "whole" {
				t.Fatalf("%s: the newest document version %d is %+v, not whole", label(), number, m.forms[number-1])
			}
			break
		}
	}
	m.requireWithinSteps(t, label)
}

// wholes is the numbers of the whole rows.
func (m *planModel) wholes() []int {
	var out []int
	for i, form := range m.forms {
		if form.form == "whole" {
			out = append(out, i+1)
		}
	}
	return out
}

// planHistory draws the texts of one history from seed: a version is a file with probability 1/20,
// and otherwise repeats the text before it with probability 1/4, a run of 1 to maxRepeat versions,
// or holds a text of its own.
func planHistory(seed uint64, minVersions, maxVersions, maxRepeat int) []int {
	r := rand.New(rand.NewPCG(seed, 7363))
	n := minVersions + r.IntN(maxVersions-minVersions+1)
	texts := make([]int, 0, n)
	next := 0
	for len(texts) < n {
		last := len(texts) - 1
		switch {
		case r.IntN(20) == 0:
			texts = append(texts, fileText)
		case last >= 0 && texts[last] != fileText && r.IntN(4) == 0:
			for range 1 + r.IntN(maxRepeat) {
				texts = append(texts, texts[last])
			}
		default:
			next++
			texts = append(texts, next)
		}
	}
	return texts[:n]
}

// TestThePlanKeepsEveryReadWithinFifteenSteps saves random histories one version at a time and
// applies Plan's changes after each save (after every 10th in the longer histories). After each
// prefix of the changes a read of every version reaches a whole row within 15 steps; after all of
// them the newest version is whole, every delta names the version after it (a top) or its run's
// top (a member), no member holds a body, no delta became whole, no top's base moved and no
// member's base went down, and a second application changes nothing. Its table rows give the forms
// the rule leaves.
func TestThePlanKeepsEveryReadWithinFifteenSteps(t *testing.T) {
	t.Parallel()
	type family struct {
		name                     string
		first, last              uint64
		minVersions, maxVersions int
		maxRepeat, every         int
	}
	families := []family{
		{"short histories", 1, 20_000, 1, 200, 1, 1},
		{"long histories", 20_001, 20_500, 200, 1_100, 600, 10},
	}
	const shards = 4
	for _, f := range families {
		for shard := range uint64(shards) {
			t.Run(fmt.Sprintf("%s, shard %d", f.name, shard+1), func(t *testing.T) {
				t.Parallel()
				for seed := f.first + shard; seed <= f.last; seed += shards {
					texts := planHistory(seed, f.minVersions, f.maxVersions, f.maxRepeat)
					var m planModel
					for i, text := range texts {
						m.save(text)
						if (i+1)%f.every == 0 || i == len(texts)-1 {
							m.pass(t, func() string { return fmt.Sprintf("seed %d after save %d", seed, i+1) })
						}
					}
				}
			})
		}
	}

	distinct := func(n int) []int {
		texts := make([]int, n)
		for i := range texts {
			texts[i] = i + 1
		}
		return texts
	}
	equalRun := func(texts []int, from, to int) []int {
		for number := from; number <= to; number++ {
			texts[number-1] = from
		}
		return texts
	}
	repeat := func(text, n int) []int { return slices.Repeat([]int{text}, n) }

	rows := []struct {
		name   string
		texts  []int
		wholes []int
		bases  map[int]int
	}{
		{"33 distinct versions", distinct(33), []int{16, 32, 33}, map[int]int{15: 16, 17: 18, 31: 32}},
		{"33 versions whose 16 to 21 hold one text", equalRun(distinct(33), 16, 21), []int{15, 33},
			map[int]int{14: 15, 16: 21, 18: 21, 20: 21, 21: 22, 32: 33}},
		{"one version, 300 equal versions and one more", slices.Concat([]int{1}, repeat(2, 300), []int{3}), []int{302},
			map[int]int{1: 2, 2: 301, 150: 301, 300: 301, 301: 302}},
		{"20 equal versions and one more", slices.Concat(repeat(1, 20), []int{2}), []int{21}, map[int]int{1: 20, 19: 20, 20: 21}},
		{"101 distinct versions", distinct(101), []int{16, 32, 48, 64, 80, 96, 101}, map[int]int{100: 101}},
		{"101 distinct versions and an unchanged save", append(distinct(101), 101), []int{16, 32, 48, 64, 80, 96, 102},
			map[int]int{100: 101, 101: 102}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var m planModel
			for i, text := range row.texts {
				m.save(text)
				m.pass(t, func() string { return fmt.Sprintf("after save %d", i+1) })
			}
			if got := m.wholes(); !slices.Equal(got, row.wholes) {
				t.Errorf("whole versions %v, want %v", got, row.wholes)
			}
			for number, base := range row.bases {
				if got := m.forms[number-1]; got.form != "delta" || got.base != base {
					t.Errorf("version %d is %+v, want a delta on %d", number, got, base)
				}
			}
		})
	}
}
