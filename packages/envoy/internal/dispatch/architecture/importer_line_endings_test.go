package architecture

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/lonecr"
)

// Projected prose replaces lone CRs with LF but preserves CRLF pairs. Rows, fact digests and
// display-tree keys must agree on that text. CR-free and CRLF-only notes keep the digests of the
// original parsed components. Snapshots retain the committed bytes, projection leaves the caller's
// model unchanged, and repeated imports leave component facts unchanged.
func TestAnImportProjectsProseWithItsLoneCRsAsLineFeeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := map[string]string{
		"plain.md": "---\ntitle: Plain\n---\nThe plain note.\nIts second line.\n",
		"crlf.md":  "---\r\ntitle: Windows\r\n---\r\nThe Windows note.\r\nIts second line.\r\n",
		"mixed.md": "---\ntitle: Mixed\n---\nThe mixed note.\rIts second line.\r\nIts last.\r",
	}
	// The prose each component's row holds: the controls' as notes.Parse reads it, and mixed's with
	// each lone CR, the last one included, a line feed and its CR LF kept.
	want := map[string]string{
		"plain": "The plain note.\nIts second line.\n",
		"crlf":  "The Windows note.\r\nIts second line.\r\n",
		"mixed": "The mixed note.\nIts second line.\r\nIts last.\n",
	}
	const mixedAsRead = "The mixed note.\rIts second line.\r\nIts last.\r"
	contents := make(map[string][]byte, len(files))
	for name, content := range files {
		contents[name] = []byte(content)
	}
	parsed, err := notes.Parse(contents)
	if err != nil {
		t.Fatalf("parse the notes: %v", err)
	}
	read := map[string]notes.Component{}
	for _, component := range parsed.Components {
		read[component.ID] = component
	}
	for id, prose := range map[string]string{"plain": want["plain"], "crlf": want["crlf"], "mixed": mixedAsRead} {
		if read[id].Prose != prose {
			t.Fatalf("notes.Parse reads %s's prose as %q, want %q", id, read[id].Prose, prose)
		}
	}

	fake := &fakeSource{t: t, files: files, treeShaFollowsCommit: true}
	importer, database := newImporterFixture(t, fake)
	storedProse := func() map[string]string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select id, prose from components where project_key = 'CORE'`)
		if err != nil {
			t.Fatalf("read the components' prose: %v", err)
		}
		defer rows.Close()
		stored := map[string]string{}
		for rows.Next() {
			var id, prose string
			if err := rows.Scan(&id, &prose); err != nil {
				t.Fatalf("scan a component's prose: %v", err)
			}
			stored[id] = prose
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate the components' prose: %v", err)
		}
		return stored
	}
	importAt := func(commit string) {
		t.Helper()
		fake.commit = commit
		if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
			t.Fatalf("import %s: %v", commit, err)
		}
		var snapshot map[string]string
		if err := database.Pool.QueryRow(ctx,
			`select files from architecture_snapshots where project_key = 'CORE' and commit = $1`, commit).Scan(&snapshot); err != nil {
			t.Fatalf("read the snapshot of %s: %v", commit, err)
		}
		if !reflect.DeepEqual(snapshot, files) {
			t.Errorf("the snapshot of %s holds %q, want the files as committed, %q", commit, snapshot, files)
		}
	}

	importAt(commitOne)
	if stored := storedProse(); !reflect.DeepEqual(stored, want) {
		t.Errorf("the components' rows hold the prose %q, want %q", stored, want)
	}
	// Reproject the same commit through the boundary that takes a caller-owned model. The snapshot
	// is reused and the model must retain the prose notes.Parse read, including mixed's lone CRs.
	source, err := importer.loadSourceByRepo(ctx, "CORE", archRepo)
	if err != nil {
		t.Fatalf("load the source for a repeated projection: %v", err)
	}
	if source.LastTreeSha == nil {
		t.Fatal("the imported source has no tree SHA")
	}
	if _, err := importer.project(ctx, source, commitOne, *source.LastTreeSha, contents, parsed, &syncFlight{startedAt: time.Now()}); err != nil {
		t.Fatalf("project the same commit again: %v", err)
	}
	for _, component := range parsed.Components {
		if component.Prose != read[component.ID].Prose {
			t.Errorf("projection changed %s's caller-owned prose to %q, want %q",
				component.ID, component.Prose, read[component.ID].Prose)
		}
	}
	facts := componentFacts(t, database)
	for id, prose := range want {
		component := read[id]
		asRead := componentDigest(component)
		component.Prose = prose
		asProjected := componentDigest(component)
		if facts[id].Digest != asProjected {
			t.Errorf("%s's facts record the digest %s, want %s, the digest of the prose its row holds", id, facts[id].Digest, asProjected)
		}
		if id == "mixed" {
			if asProjected == asRead {
				t.Errorf("mixed digests alike with its lone CRs and with them read as line feeds: %s", asRead)
			}
		} else if facts[id].Digest != asRead {
			t.Errorf("%s's facts record the digest %s, want %s, the digest of the component notes.Parse read", id, facts[id].Digest, asRead)
		}
	}
	trees := texttrees.New(database.Pool)
	for id, prose := range want {
		key := texttrees.Key{Sum: pmdoc.TextSum(prose), Mode: pmdoc.DisplayLatest}
		stored, err := trees.ReadKeys(ctx, []texttrees.Key{key})
		if err != nil {
			t.Fatalf("read the display tree of %s's prose: %v", id, err)
		}
		tree, held := stored[key]
		if !held {
			t.Errorf("the table holds no display tree of %s's prose %q", id, prose)
		} else if wanted := pmdoc.DisplayJSON(prose, pmdoc.DisplayLatest); !bytes.Equal(tree, wanted) {
			t.Errorf("the stored display tree of %s's prose is\n\t%s\nwant\n\t%s", id, tree, wanted)
		}
	}
	committed := texttrees.Key{Sum: pmdoc.TextSum(mixedAsRead), Mode: pmdoc.DisplayLatest}
	if stored, err := trees.ReadKeys(ctx, []texttrees.Key{committed}); err != nil {
		t.Fatalf("read the display tree of mixed's prose as committed: %v", err)
	} else if _, held := stored[committed]; held {
		t.Errorf("the table holds a display tree of mixed's prose as committed, %q, which no row holds", mixedAsRead)
	}

	// The same files at another commit, projected again in full: every row and fact as it was.
	importAt(commitTwo)
	if stored := storedProse(); !reflect.DeepEqual(stored, want) {
		t.Errorf("the components' rows hold the prose %q after the import again, want %q", stored, want)
	}
	if again := componentFacts(t, database); !reflect.DeepEqual(again, facts) {
		t.Errorf("the component facts after the import again are %+v, want %+v as they were", again, facts)
	}
}

func TestPreparedFailureKeepsNormalizedPriorEventPolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), treeFailure: true}
	importer, database := newImporterFixture(t, fake)
	failedEvents := func(t *testing.T) []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select payload->>'error' from events where type = 'architecture.sync_failed' order by id`)
		if err != nil {
			t.Fatalf("read the sync_failed events: %v", err)
		}
		defer rows.Close()
		var messages []string
		for rows.Next() {
			var message string
			if err := rows.Scan(&message); err != nil {
				t.Fatalf("scan a sync_failed event: %v", err)
			}
			messages = append(messages, message)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate the sync_failed events: %v", err)
		}
		return messages
	}
	requireEvent := func(t *testing.T, before int, want string, raised bool, observed int) {
		t.Helper()
		after := failedEvents(t)
		switch {
		case raised && (len(after) != before+1 || after[len(after)-1] != want || observed != 1):
			t.Fatalf("%d events after %d, the newest %q, %d observed; want one more holding the row's message, observed", len(after), before, after[len(after)-1], observed)
		case !raised && (len(after) != before || observed != 0):
			t.Fatalf("%d events after %d, %d observed; want none", len(after), before, observed)
		}
	}

	for _, step := range []struct {
		name    string
		body    string
		seedRaw bool
		raised  bool
	}{
		{name: "a fresh failure with a lone CR", body: "upstream SIDEAAA\rSIDEBBB", raised: true},
		{name: "the same failure again", body: "upstream SIDEAAA\rSIDEBBB"},
		{name: "the same failure over a prior stored with its raw lone CR", body: "upstream SIDEAAA\rSIDEBBB", seedRaw: true},
		{name: "an LF where the prior's failure had a lone CR", body: "upstream SIDEAAA\nSIDEBBB"},
		{name: "a different failure", body: "upstream SIDECCC\rSIDEDDD", raised: true},
		{name: "a CRLF where the prior had an LF", body: "upstream SIDECCC\r\nSIDEDDD", raised: true},
		{name: "an LF where the prior had a CRLF", body: "upstream SIDECCC\nSIDEDDD", raised: true},
	} {
		t.Run(step.name, func(t *testing.T) {
			if step.seedRaw {
				if _, err := database.Pool.Exec(ctx, `
					update architecture_sources set last_error = replace(last_error, E'SIDEAAA\nSIDEBBB', E'SIDEAAA\rSIDEBBB')
					where project_key = 'CORE' and repo = $1`, archRepo); err != nil {
					t.Fatalf("seed the raw prior: %v", err)
				}
			}
			before := len(failedEvents(t))
			fake.treeFailureBody = step.body
			observed := 0
			observing := events.WithCommittedObserver(ctx, func(int64) { observed++ })
			source, err := importer.Sync(observing, "CORE", archRepo)
			if err == nil || !strings.Contains(err.Error(), step.body) {
				t.Fatalf("Sync = %v, want the failure with GitHub's text", err)
			}
			want := lonecr.LoneCRLineFeeds(capFailureMessage(err))
			if source.LastError == nil {
				t.Fatalf("last_error is null, want %q", want)
			}
			if *source.LastError != want || lonecr.HoldsALoneCR(*source.LastError) {
				t.Fatalf("last_error = %q, want %q", *source.LastError, want)
			}
			requireEvent(t, before, want, step.raised, observed)
		})
	}

	budget := maxFailureMessage - 64
	for _, capped := range []struct {
		name    string
		failure error
	}{
		{"lines past the cap, each with a lone CR", errors.New(strings.Repeat("problem SIDEAAA\rSIDEBBB\n", 400))},
		{"one problem past the cap whose CRLF the cap leaves lone", errors.New(strings.Repeat("a", budget-1) + "\r\n" + strings.Repeat("b", 5000))},
	} {
		t.Run(capped.name, func(t *testing.T) {
			source, err := importer.loadSourceByRepo(ctx, "CORE", archRepo)
			if err != nil {
				t.Fatalf("load the source: %v", err)
			}
			raw := capFailureMessage(capped.failure)
			want := lonecr.LoneCRLineFeeds(raw)
			if want == raw {
				t.Fatalf("the capped message %q holds no lone CR", raw[len(raw)-60:])
			}
			before := len(failedEvents(t))
			flight := &syncFlight{startedAt: time.Now()}
			updated, err := importer.recordFailure(ctx, source, capped.failure, flight)
			if err != nil {
				t.Fatalf("recordFailure: %v", err)
			}
			if updated.LastError == nil {
				t.Fatal("last_error is null")
			}
			if stored := *updated.LastError; stored != want {
				t.Fatalf("last_error = …%q, want …%q", stored[max(0, len(stored)-60):], want[len(want)-60:])
			}
			observed := 0
			if flight.eventID != 0 {
				observed = 1
			}
			requireEvent(t, before, want, true, observed)
		})
	}
}

func TestPreparedComponentTitlesKeepFactsAndSnapshots(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	note := func(title string) string { return "---\ntitle: " + title + "\n---\nThe note.\n" }
	files := map[string]string{
		"lone.md":      note(`"SIDEAAA\rSIDEBBB"`),
		"mixed.md":     note(`"SIDEAAA\r\r\nSIDEBBB"`),
		"plain.md":     note("Plain"),
		"lf.md":        note(`"SIDECCC\nSIDEDDD"`),
		"crlf.md":      note(`"SIDECCC\r\nSIDEDDD"`),
		"backslash.md": note(`'SIDE\rEEE'`),
		"paths.md":     "---\ntitle: Paths\npaths: [\"dir\\rx/file.go\", \"dir\", \"cmd/*.go\"]\n---\nThe paths.\n",
	}
	wantTitles := map[string]string{
		"lone":      "SIDEAAA\nSIDEBBB",
		"mixed":     "SIDEAAA\n\r\nSIDEBBB",
		"plain":     "Plain",
		"lf":        "SIDECCC\nSIDEDDD",
		"crlf":      "SIDECCC\r\nSIDEDDD",
		"backslash": `SIDE\rEEE`,
		"paths":     "Paths",
	}
	wantPaths := []string{"dir\rx/file.go", "dir", "cmd/*.go"}
	contents := make(map[string][]byte, len(files))
	for name, content := range files {
		contents[name] = []byte(content)
	}
	parsed, err := notes.Parse(contents)
	if err != nil {
		t.Fatalf("parse the notes: %v", err)
	}
	read := map[string]notes.Component{}
	for _, component := range parsed.Components {
		read[component.ID] = component
	}
	if read["lone"].Title != "SIDEAAA\rSIDEBBB" || !reflect.DeepEqual(read["paths"].Paths, wantPaths) {
		t.Fatalf("notes.Parse reads lone's title %q and paths' paths %q", read["lone"].Title, read["paths"].Paths)
	}
	preparedDigest := func(id string) string {
		component := read[id]
		component.Title = wantTitles[id]
		return componentDigest(component)
	}

	fake := &fakeSource{t: t, files: files, treeShaFollowsCommit: true}
	importer, database := newImporterFixture(t, fake)
	importAt := func(t *testing.T, commit string, files map[string]string) time.Time {
		t.Helper()
		fake.commit, fake.files = commit, files
		source, err := importer.Sync(ctx, "CORE", archRepo)
		if err != nil || source.LastSyncAt == nil {
			t.Fatalf("import %s: %+v, %v", commit, source, err)
		}
		var snapshot map[string]string
		if err := database.Pool.QueryRow(ctx,
			`select files from architecture_snapshots where project_key = 'CORE' and commit = $1`, commit).Scan(&snapshot); err != nil {
			t.Fatalf("read the snapshot of %s: %v", commit, err)
		}
		if !reflect.DeepEqual(snapshot, files) {
			t.Fatalf("the snapshot of %s holds other files than the committed ones", commit)
		}
		rows, err := database.Pool.Query(ctx, `select id, title, paths from components where project_key = 'CORE'`)
		if err != nil {
			t.Fatalf("read the components: %v", err)
		}
		defer rows.Close()
		titles := map[string]string{}
		for rows.Next() {
			var id, title string
			var paths []string
			if err := rows.Scan(&id, &title, &paths); err != nil {
				t.Fatalf("scan a component: %v", err)
			}
			titles[id] = title
			if id == "paths" && !reflect.DeepEqual(paths, wantPaths) {
				t.Fatalf("paths' row holds the paths %q, want %q", paths, wantPaths)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate the components: %v", err)
		}
		if !reflect.DeepEqual(titles, wantTitles) {
			t.Fatalf("the components' rows hold the titles %q, want %q", titles, wantTitles)
		}
		return *source.LastSyncAt
	}

	first := importAt(t, commitOne, files)
	afterFirst := componentFacts(t, database)
	for id := range wantTitles {
		if want := (componentFact{stamp(&first), stamp(&first), preparedDigest(id)}); afterFirst[id] != want {
			t.Fatalf("%s's facts after the first import = %+v, want %+v", id, afterFirst[id], want)
		}
	}
	if afterFirst["lone"].Digest == componentDigest(read["lone"]) {
		t.Fatalf("lone's digest is the digest of its title as read")
	}

	source, err := importer.loadSourceByRepo(ctx, "CORE", archRepo)
	if err != nil || source.LastTreeSha == nil {
		t.Fatalf("load the source: %+v, %v", source, err)
	}
	if _, err := importer.project(ctx, source, commitOne, *source.LastTreeSha, contents, parsed, &syncFlight{startedAt: time.Now()}); err != nil {
		t.Fatalf("project the same commit again: %v", err)
	}
	for _, component := range parsed.Components {
		if component.Title != read[component.ID].Title {
			t.Fatalf("projection changed %s's caller-owned title to %q, want %q", component.ID, component.Title, read[component.ID].Title)
		}
	}
	if again := componentFacts(t, database); !reflect.DeepEqual(again, afterFirst) {
		t.Fatalf("the facts after a projection of the same model = %+v, want %+v", again, afterFirst)
	}

	if _, err := database.Pool.Exec(ctx, `
		update component_facts set digest = case id when 'lone' then $1 else null end,
		    made_at = case id when 'lone' then made_at end, changed_at = case id when 'lone' then changed_at end
		where project_key = 'CORE' and id in ('lone', 'mixed')`, componentDigest(read["lone"])); err != nil {
		t.Fatalf("seed lone's raw-title digest and mixed's unrecorded facts: %v", err)
	}
	second := importAt(t, commitTwo, files)
	afterSecond := componentFacts(t, database)
	want := maps.Clone(afterFirst)
	want["lone"] = componentFact{stamp(&first), stamp(&second), preparedDigest("lone")}
	want["mixed"] = componentFact{"null", "null", preparedDigest("mixed")}
	if !reflect.DeepEqual(afterSecond, want) {
		t.Fatalf("the facts after the second import = %+v, want %+v", afterSecond, want)
	}

	lineFed := maps.Clone(files)
	lineFed["lone.md"] = note(`"SIDEAAA\nSIDEBBB"`)
	importAt(t, commitThree, lineFed)
	if again := componentFacts(t, database); !reflect.DeepEqual(again, afterSecond) {
		t.Fatalf("the facts after a title that differs by a lone CR versus an LF = %+v, want %+v", again, afterSecond)
	}
}
