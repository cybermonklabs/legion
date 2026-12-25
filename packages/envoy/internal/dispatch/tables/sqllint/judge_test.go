package sqllint

import (
	"go/token"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
)

func allowance(rule, holder string, sites int, writes ...string) tables.Baseline {
	return tables.Baseline{{Rule: rule, Holder: tables.Holder{Kind: "func", Name: holder}}: {Sites: sites, Writes: writes}}
}

func defaultRules() map[string]bool {
	return map[string]bool{"place": true, "dynamic": true, "owner": true, "import": true, "untyped": true}
}

func TestOnlyShorter(t *testing.T) {
	const source = "packages/envoy/internal/dispatch/api/handler.go"
	key := tables.BaselineKey{Rule: "place", Holder: tables.Holder{Kind: "func", Name: "Old.Run"}}
	original := map[string]tables.Baseline{"api.txt": allowance("place", "Old.Run", 2, "a", "b")}
	for _, test := range []struct {
		name   string
		head   map[string]tables.Baseline
		change func(*base, *lists, *Census)
		fail   string
	}{
		{name: "unchanged", head: original},
		{name: "moved file package and receiver", head: map[string]tables.Baseline{"moved.txt": allowance("place", "New.Run", 2, "a", "b")}},
		{name: "fewer sites and tables", head: map[string]tables.Baseline{"api.txt": allowance("place", "Old.Run", 1, "a")}},
		{name: "raised count", head: map[string]tables.Baseline{"api.txt": allowance("place", "Old.Run", 3, "a", "b")}, fail: "base"},
		{name: "new table", head: map[string]tables.Baseline{"api.txt": allowance("place", "Old.Run", 2, "a", "b", "c")}, fail: "base"},
		{name: "unlisted function", head: map[string]tables.Baseline{"api.txt": allowance("place", "New", 1)}, fail: "New"},
		{name: "second function same own name", head: map[string]tables.Baseline{"api.txt": allowance("place", "Old.Run", 2, "a", "b"), "other.txt": allowance("place", "New.Run", 1, "a")}, fail: "New.Run"},
		{name: "first lines new rule", head: map[string]tables.Baseline{"api.txt": allowance("dynamic", "Fresh", 1)}, change: func(b *base, _ *lists, _ *Census) { delete(b.rules, "dynamic") }},
		{name: "second change new rule", head: map[string]tables.Baseline{"api.txt": allowance("dynamic", "Fresh", 1)}, fail: "base"},
		{name: "removed rule", head: original, change: func(_ *base, h *lists, _ *Census) { delete(h.rules, "place") }, fail: "rule"},
		{name: "raised pull request cutoff", head: original, change: func(_ *base, h *lists, _ *Census) { h.cutoff.PullRequest++ }, fail: "cutoff"},
		{name: "raised migration cutoff", head: original, change: func(_ *base, h *lists, _ *Census) { h.cutoff.Migration++ }, fail: "cutoff"},
		{name: "reowned table", head: map[string]tables.Baseline{"api.txt": allowance("owner", "Write", 1, "a")}, change: func(b *base, _ *lists, c *Census) {
			b.owners["a"] = "alpha"
			c.Set.Records["a"] = tables.Record{Table: "a", Owner: "beta"}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			cutoff := tables.Cutoff{PullRequest: 100, Migration: 200}
			b := &base{
				lists:  lists{files: original, rules: defaultRules(), cutoff: cutoff},
				owners: map[string]string{},
				blobs:  map[string]string{source: blobID([]byte("old"), 40)},
			}
			h := lists{files: test.head, rules: defaultRules(), cutoff: cutoff}
			c := newCensus(fstest.MapFS{source: &fstest.MapFile{Data: []byte("new")}}, &tables.Set{Records: map[string]tables.Record{}})
			c.Sites[Entry{"api.txt", key}] = []sqlsites.Site{{Position: token.Position{Filename: source, Line: 1}}}
			if test.change != nil {
				test.change(b, &h, c)
			}
			got := strings.Join(judge{census: c, head: h, base: b}.onlyShorter(), "\n")
			if test.fail == "" && got != "" || test.fail != "" && !strings.Contains(got, test.fail) {
				t.Fatalf("findings=%s; want %q", got, test.fail)
			}
		})
	}
}

func TestPullRequestAdmission(t *testing.T) {
	const file = "packages/envoy/internal/dispatch/api/new.go"
	for _, test := range []struct {
		name, rule             string
		pr                     int
		numbers                []int
		changed, baseHasNumber bool
		pass                   bool
	}{
		{"own older pull request", "place", 42, []int{42}, true, false, true},
		{"unchanged file", "place", 42, []int{42}, false, false, false},
		{"another pull request number", "place", 41, []int{42}, true, false, false},
		{"newer pull request", "place", 101, []int{101}, true, false, false},
		{"number at cutoff", "place", 100, []int{100}, true, false, false},
		{"no run number", "place", 42, nil, true, false, false},
		{"no line number", "place", 0, []int{42}, true, false, false},
		{"staged group member", "place", 42, []int{40, 42}, true, false, true},
		{"main range member", "owner", 42, []int{41, 42, 43}, true, false, true},
		{"untyped never admitted", "untyped", 42, []int{42}, true, false, false},
		{"same numbered line may only shrink", "place", 42, []int{42}, true, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			key := tables.BaselineKey{Rule: test.rule, Holder: tables.Holder{Kind: "func", Name: "Fresh"}}
			a := tables.Allowance{Sites: 2, PullRequest: test.pr}
			if test.rule == "owner" {
				a.Writes = []string{"foreign"}
			}
			rules := map[string]bool{test.rule: true}
			cutoff := tables.Cutoff{PullRequest: 100, Migration: 200}
			c := newCensus(fstest.MapFS{file: &fstest.MapFile{Data: []byte("new")}}, &tables.Set{Records: map[string]tables.Record{}})
			c.Sites[Entry{"api.txt", key}] = []sqlsites.Site{{Position: token.Position{Filename: file, Line: 4}, Key: key, Writes: a.Writes}}
			h := lists{files: map[string]tables.Baseline{"api.txt": {key: a}}, rules: rules, cutoff: cutoff}
			b := &base{
				lists: lists{files: map[string]tables.Baseline{}, rules: rules, cutoff: cutoff},
				blobs: map[string]string{file: blobID([]byte("old"), 40)},
			}
			if !test.changed {
				b.blobs[file] = blobID([]byte("new"), 40)
			}
			if test.baseHasNumber {
				old := a
				old.Sites = 1
				b.files["api.txt"] = tables.Baseline{key: old}
			}
			got := judge{census: c, head: h, base: b, numbers: test.numbers}.onlyShorter()
			if (len(got) == 0) != test.pass {
				t.Fatalf("got %v; pass=%v", got, test.pass)
			}
		})
	}
}

func TestImportCountFollowsFiles(t *testing.T) {
	key := tables.BaselineKey{Rule: "import", Holder: tables.Holder{Kind: "package", Name: "."}}
	rules := map[string]bool{"import": true}
	cutoff := tables.Cutoff{PullRequest: 100, Migration: 200}
	b := &base{lists: lists{files: map[string]tables.Baseline{"old.txt": {key: {Sites: 2}}}, rules: rules, cutoff: cutoff}}
	h := lists{files: map[string]tables.Baseline{"new.txt": {key: {Sites: 1}}, "other.txt": {key: {Sites: 1}}}, rules: rules, cutoff: cutoff}
	c := newCensus(fstest.MapFS{}, &tables.Set{})
	if got := (judge{census: c, head: h, base: b}).onlyShorter(); len(got) > 0 {
		t.Fatal(got)
	}
	h.files["third.txt"] = tables.Baseline{key: {Sites: 1}}
	if got := (judge{census: c, head: h, base: b}).onlyShorter(); len(got) == 0 {
		t.Fatal("accepted another file importing pgx")
	}
}
