package natslevel

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

func deny(subject string, exempt ...string) Deny { return Deny{Subject: subject, Exempt: exempt} }

func example(subject string) Deny { return Deny{Subject: subject, Example: true} }

func TestCommittedRecordsLoad(t *testing.T) {
	loaded := Records()
	require.NotEmpty(t, loaded)
	require.Equal(t, loaded[len(loaded)-1].Level, Newest())
	require.False(t, Has(0), "level 0 promises nothing and has no record")
	require.False(t, Has(Newest()+1))
	for index, record := range loaded {
		require.Equal(t, index+1, record.Level)
		require.True(t, Has(record.Level))
	}
	require.Empty(t, loaded[0].Accounts)
	require.Empty(t, loaded[0].Rules)

	want := loaded[0].Denies[0].Subject
	loaded[0].Denies[0].Subject = "changed"
	require.Equal(t, want, Records()[0].Denies[0].Subject, "each call returns lists of its own")
}

func TestARecordsCloneSharesNoList(t *testing.T) {
	full := func() Record {
		return Record{
			Level: 1, Denies: []Deny{deny("a.>", "Writer")}, Rules: []Rule{{Name: "reads the hold", Exempt: []string{"service"}}},
			Accounts: map[string]map[string]string{"step": {"daemon": "WORK"}},
		}
	}
	record := full()
	cloned := record.clone()
	require.Equal(t, record, cloned)
	cloned.Denies[0].Subject, cloned.Denies[0].Exempt[0] = "changed", "changed"
	cloned.Rules[0].Name, cloned.Rules[0].Exempt[0] = "changed", "changed"
	cloned.Accounts["step"]["daemon"], cloned.Accounts["changed"] = "changed", nil
	require.Equal(t, full(), record)
}

func TestLoadOrdersTheRecordsByLevel(t *testing.T) {
	const levels = 11
	files := fstest.MapFS{}
	for level := 1; level <= levels; level++ {
		files[fmt.Sprintf("records/%d.json", level)] = &fstest.MapFile{Data: fmt.Appendf(nil, `{"level":%d,"denies":[{"subject":"a.>"}]}`, level)}
	}
	loaded, err := load(files)
	require.NoError(t, err)
	require.Len(t, loaded, levels)
	for index, record := range loaded {
		require.Equal(t, index+1, record.Level)
	}
}

func TestLoadRefusesARecordThatIsNotStrict(t *testing.T) {
	const good = `{"level":1,"denies":[{"subject":"a.>"}]}`
	for _, row := range []struct {
		name  string
		files map[string]string
		wants string
	}{
		{"no record", nil, "no record"},
		{"an unknown field", map[string]string{"1.json": `{"level":1,"denies":[{"subject":"a.>","exemptions":["x"]}]}`}, "unknown field"},
		{"trailing data", map[string]string{"1.json": good + `{}`}, "after"},
		{"another level than its name", map[string]string{"1.json": `{"level":2,"denies":[{"subject":"a.>"}]}`}, "level 2"},
		{"a gap", map[string]string{"1.json": good, "3.json": `{"level":3,"denies":[{"subject":"a.>"}]}`}, "level 2"},
		{"a name that is no level", map[string]string{"01.json": good}, "01.json"},
		{"level 0", map[string]string{"0.json": `{"level":0}`}, "0.json"},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := fstest.MapFS{"records": {Mode: 0o755 | (1 << 31)}}
			for name, content := range row.files {
				files["records/"+name] = &fstest.MapFile{Data: []byte(content)}
			}
			_, err := load(files)
			require.ErrorContains(t, err, row.wants)
		})
	}
}

func TestARecordKeepsWhatTheOnesBeforeItHold(t *testing.T) {
	first := Record{
		Level:    1,
		Denies:   []Deny{deny("a.>", "Writer"), deny("b.>")},
		Accounts: map[string]map[string]string{"step": {"daemon": "WORK", "edge": "EDGE"}},
		Rules:    []Rule{{Name: "reads the hold"}},
	}
	next := func(edit func(*Record)) []Record {
		second := first.clone()
		second.Level = 2
		edit(&second)
		return []Record{first, second}
	}
	require.NoError(t, check(next(func(*Record) {})))
	require.NoError(t, check(next(func(r *Record) {
		r.Denies = append(r.Denies, deny("c.>"))
		r.Denies[0].Exempt = nil
		r.Denies[1].Exempt = []string{"Another"}
		r.Rules = append(r.Rules, Rule{Name: "another"})
		delete(r.Accounts["step"], "edge")
	})))

	for _, row := range []struct {
		name  string
		edit  func(*Record)
		wants string
	}{
		{"drops a deny", func(r *Record) { r.Denies = r.Denies[:1] }, `"b.>"`},
		{"narrows a deny", func(r *Record) { r.Denies[1].Subject = "b.*" }, `"b.>"`},
		{"turns a deny into an example", func(r *Record) { r.Denies[1].Example = true }, `"b.>"`},
		{"drops a rule", func(r *Record) { r.Rules = nil }, "reads the hold"},
		{"moves a kind", func(r *Record) { r.Accounts["step"]["daemon"] = "EDGE" }, "daemon"},
		{"holds a deny twice", func(r *Record) { r.Denies = append(r.Denies, deny("b.>")) }, "twice"},
		{"holds a rule twice", func(r *Record) { r.Rules = append(r.Rules, Rule{Name: "reads the hold"}) }, "twice"},
		{"exempts out of order", func(r *Record) { r.Denies[1].Exempt = []string{"b", "a"} }, "sorted"},
		{"exempts a rule's clients out of order", func(r *Record) { r.Rules[0].Exempt = []string{"b", "a"} }, "sorted"},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.ErrorContains(t, check(next(row.edit)), row.wants)
		})
	}

	third := first.clone()
	third.Level, third.Accounts = 3, map[string]map[string]string{"step": {"edge": "WORK"}}
	records := append(next(func(r *Record) { delete(r.Accounts["step"], "edge") }), third)
	require.ErrorContains(t, check(records), "edge", "a kind that comes back keeps the account of the oldest record")
}

func TestABuildOffersOnlyALevelThatItKeeps(t *testing.T) {
	record := Record{
		Level:    1,
		Denies:   []Deny{deny("a.>", "Writer"), example("c.EXAMPLE")},
		Accounts: map[string]map[string]string{"step": {"daemon": "WORK", "edge": "EDGE"}},
		Rules:    []Rule{{Name: "reads the hold", Exempt: []string{"service"}}},
	}
	for _, row := range []struct {
		name  string
		edit  func(*Record)
		wants string
	}{
		{"the same", func(*Record) {}, ""},
		{"one more exempt grant", func(r *Record) { r.Denies[0].Exempt = []string{"Another", "Writer"} }, ""},
		{"one more deny", func(r *Record) { r.Denies = append(r.Denies, deny("b.>")) }, ""},
		{"a kind admitted no more", func(r *Record) { delete(r.Accounts["step"], "edge") }, ""},
		{"a client left out of a rule", func(r *Record) { r.Rules[0].Exempt = []string{"another", "service"} }, ""},
		{"a deny removed", func(r *Record) { r.Denies = r.Denies[1:] }, `"a.>"`},
		{"a deny narrowed", func(r *Record) { r.Denies[0].Subject = "a.b.>" }, `"a.>"`},
		{"an example removed", func(r *Record) { r.Denies = r.Denies[:1] }, "c.EXAMPLE"},
		{"a kind moved", func(r *Record) { r.Accounts["step"]["daemon"] = "EDGE" }, "daemon"},
		{"a rule not kept", func(r *Record) { r.Rules = nil }, "reads the hold"},
		{"no account stated", func(r *Record) { r.Accounts = nil }, "states no kind's account"},
	} {
		t.Run(row.name, func(t *testing.T) {
			code := record.clone()
			row.edit(&code)
			err := MayOffer(code, record)
			if row.wants == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, row.wants)
		})
	}
}

func TestFirstLevels(t *testing.T) {
	records := []Record{
		{Level: 1, Denies: []Deny{deny("kept.>", "Writer"), deny("ended.>"), example("durable.EXAMPLE")}, Rules: []Rule{{Name: "narrowed", Exempt: []string{"service"}}}},
		{Level: 2, Denies: []Deny{deny("kept.>", "Writer"), deny("ended.>", "Passing"), example("durable.EXAMPLE"), deny("added.>")}, Rules: []Rule{{Name: "narrowed", Exempt: []string{"service"}}, {Name: "added"}}},
		{Level: 3, Denies: []Deny{deny("kept.>", "Late", "Writer"), deny("ended.>"), example("durable.EXAMPLE"), deny("added.>")}, Rules: []Rule{{Name: "narrowed"}, {Name: "added"}}},
	}
	for index := range records {
		for deny := range records[index].Denies {
			slices.Sort(records[index].Denies[deny].Exempt)
		}
	}
	require.NoError(t, check(records))
	first := func(subject string) (int, bool) {
		return firstCover(records, func(deny string) bool { return deny == subject })
	}
	for subject, want := range map[string]int{"kept.>": 1, "ended.>": 3, "added.>": 2} {
		level, ok := first(subject)
		require.True(t, ok, subject)
		require.Equal(t, want, level, subject)
	}
	for _, subject := range []string{"durable.EXAMPLE", "kept.x", ""} {
		_, ok := first(subject)
		require.False(t, ok, "%q has no level", subject)
	}
	for name, want := range map[string]int{"narrowed": 3, "added": 2} {
		level, ok := firstRule(records, name)
		require.True(t, ok, name)
		require.Equal(t, want, level, name)
	}
	_, ok := firstRule(records, "unknown")
	require.False(t, ok)
}

func TestTheBucketsRuleHoldsFromLevelNine(t *testing.T) {
	level, ok := FirstRule(RuleBucketsReleasedOnly)
	require.True(t, ok, "no record holds %s", RuleBucketsReleasedOnly)
	require.Equal(t, 9, level)
	loaded := Records()
	require.Greater(t, len(loaded), 8)
	require.Empty(t, loaded[7].Rules)
	require.Equal(t, loaded[7].Denies, loaded[8].Denies, "level 9 adds a rule and changes no deny of level 8")
	require.Equal(t, []Rule{{Name: RuleBucketsReleasedOnly}}, loaded[8].Rules, "no kind or user is exempt from the rule")
}

func TestFirstLevelOfASubjectThatSeveralDeniesCover(t *testing.T) {
	wide, narrow, other := deny("mail.>", "Held", "Writer"), deny("mail.barrier", "Held"), deny("other.>")
	for _, row := range []struct {
		name          string
		first, second []Deny
		want          int
	}{
		{"one deny from the start", []Deny{wide}, []Deny{wide}, 1},
		{"a narrower deny comes later and exempts fewer", []Deny{wide}, []Deny{wide, narrow}, 2},
		{"a wider deny comes later and exempts more", []Deny{narrow}, []Deny{wide, narrow}, 1},
		{"a wider deny comes later and exempts others", []Deny{narrow}, []Deny{deny("mail.>", "Writer"), narrow}, 2},
		{"both from the start", []Deny{wide, narrow}, []Deny{wide, narrow}, 1},
		{"an example covers nothing", []Deny{wide}, []Deny{wide, example("mail.*")}, 1},
		{"covered from the second level on", []Deny{other}, []Deny{other, wide}, 2},
		{"covered by no deny", []Deny{other}, []Deny{other}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := []Record{{Level: 1, Denies: row.first}, {Level: 2, Denies: row.second}}
			require.NoError(t, check(records))
			level, ok := firstCover(records, func(deny string) bool { return strings.HasPrefix(deny, "mail.") })
			require.Equal(t, row.want > 0, ok)
			require.Equal(t, row.want, level)
		})
	}
}
