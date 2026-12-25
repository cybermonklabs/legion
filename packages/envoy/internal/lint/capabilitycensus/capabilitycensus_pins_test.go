package capabilitycensus

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

func editedTree(t *testing.T, tree, file, from, to string) string {
	t.Helper()
	dir := copiedTree(t, filepath.Join(analysistest.TestData(), tree))
	path := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy", filepath.FromSlash(file))
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(text), from) {
		t.Fatalf("%s holds no %q to edit", file, from)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(text), from, to, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAnEditOfAPackageLevelQueryADepsReadSendsMovesItsPin(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "forwards"), newAnalyzer(forwarded), linttest.Unmatched, serverTree),
		servedReports...)
	dir := editedTree(t, "forwards", "internal/dispatch/indexer/indexer.go", `const titleQuery = "select title from rows where key = $1"`,
		`const titleQuery = "select title from rows where key = $1 and title <> ''"`)
	got := linttest.Reported(t, dir, newAnalyzer(forwarded), linttest.Unmatched, serverTree)
	pinned := servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: unread: " + endpointToken + ": Census.DepsReads pins the code beneath main's " +
		"implementation of it that reads rows as " + pinsText(dialReads) + ", and it now hashes to "
	moved := slices.IndexFunc(got, func(line string) bool {
		now, ok := strings.CutPrefix(line, pinned)
		return ok && strings.Contains(now, "indexer.ReadTitle ") && !strings.Contains(now, "indexer.ReadTitle "+dialReads["indexer.ReadTitle"])
	})
	if moved < 0 {
		t.Fatalf("an edit of titleQuery, which indexer.ReadTitle sends, moves no pin of Census.DepsReads: the census reports %q", got)
	}
	linttest.Expect(t, slices.Delete(slices.Clone(got), moved, moved+1), servedReports...)
}

func TestAnEditOfAPackageLevelQueryBeneathAWriterReadsEntryMovesItsBeneathPin(t *testing.T) {
	t.Parallel()
	dir := editedTree(t, "corpus/nostop", "internal/dispatch/api/rows_writer.go", `const keptNamesQuery = "select login from people where project = $1"`,
		`const keptNamesQuery = "select login from people where project = $1 and login <> ''"`)
	table := corpusTables["nostop"]
	pin := table.writerReads["api.server.keptParticipants"].beneath["api.server.keptNames"]
	pinned := "the entry of Census.WriterReads of it pins the code of api.server.keptNames in Beneath as " + pin + ", a function beneath it that reads rows, " +
		"and that code now hashes to "
	moved := func(dir string) bool {
		pins, err := os.ReadFile(filepath.Join(dir, "stops_held.txt"))
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(linttest.Reported(t, dir, newAnalyzer(table.census(string(pins))), linttest.Unmatched, apiTree), func(line string) bool {
			return strings.Contains(line, pinned) && strings.Contains(line, "api.server.keptParticipants")
		})
	}
	if moved(filepath.Join(analysistest.TestData(), "corpus", "nostop")) {
		t.Fatalf("the Beneath pin of api.server.keptNames under api.server.keptParticipants, %s, is not the hash of its code with keptNamesQuery", pin)
	}
	if !moved(dir) {
		t.Fatalf("an edit of keptNamesQuery, which api.server.keptNames sends beneath the entry of api.server.keptParticipants, moves no Beneath pin")
	}
}

func TestAReadBeneathADepsFieldMainFillsWithACallsResultIsPinned(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, store, extra string
		unfollowed         bool
	}{
		{name: "calls-result", store: "options.Made = madeBy()"},
		{name: "unread-main-store", store: `options.Made = madeBy()
	func(value any) { options.Made, _ = value.(func() string) }(nil)`, unfollowed: true},
		{name: "unread-copied-served-store", store: `options.Made = madeBy()
	options.Made = served.AnyWiring(nil).Later`, extra: `package served

func AnyWiring(value any) Wiring {
	var wiring Wiring
	wiring.Later, _ = value.(func() string)
	return wiring
}
`, unfollowed: true},
		{name: "unread-served-store", store: `options.Made = madeBy()
	_ = served.AnyOptions(nil)`, extra: `package served

func AnyOptions(value any) Options {
	var options Options
	options.Made, _ = value.(func() string)
	return options
}
`, unfollowed: true},
		{name: "unread-served-parameter", store: `options.Made = madeBy()
	_ = served.WithMade(madeBy())`, extra: `package served

func WithMade(made func() string) Options {
	return Options{Made: made}
}
`, unfollowed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := filepath.Join(analysistest.TestData(), "forwards")
			if row.unfollowed {
				dir = editedTree(t, "forwards", "cmd/dispatch/main.go", "options.Made = madeBy()", row.store)
			}
			if row.extra != "" {
				path := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy", "internal", "dispatch", "served", "z_pins.go")
				if err := os.WriteFile(path, []byte(row.extra), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			wired := forwarded
			wired.DepsFields = map[string]string{endpointToken: forwarded.DepsFields[endpointToken], "served.Options.Made": "main sets what madeBy answers"}
			wired.MainHashes = map[string]string{endpointToken: dialHash, "served.Options.Made": ""}
			got := linttest.Reported(t, dir, newAnalyzer(wired), linttest.Unmatched, serverTree)
			want := "capabilitycensus: unread: served.Options.Made: Census.DepsReads pins the code beneath main's implementation of it that reads rows as " +
				"none, and it now hashes to indexer.ReadTitle "
			if !slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, want) }) {
				t.Fatalf("main stores in served.Options.Made what madeBy answers, a literal that reads a title, and Census.DepsReads pins none of it: "+
					"the census reports %q", got)
			}
			const unread = "main stores in it a parameter or a value Census.DepsReads cannot follow"
			var gotUnread, wantUnread []string
			for _, line := range got {
				if strings.Contains(line, unread) {
					gotUnread = append(gotUnread, line)
				}
			}
			if row.unfollowed {
				wantUnread = []string{servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: unread: served.Options.Made: " + unread}
			}
			linttest.Expect(t, gotUnread, wantUnread...)
		})
	}
}
