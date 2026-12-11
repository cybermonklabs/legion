package architecture

import (
	"bytes"
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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
	if _, err := importer.project(ctx, source, commitOne, *source.LastTreeSha, contents, parsed); err != nil {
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

// On a build that creates math, a note's prose keeps every byte of its display formula's body, a
// CR LF and a lone carriage return among them, and is projected with each other lone carriage
// return a line feed and each other CR LF as committed (pmdoc.DisplayGrammar.LoneCRLineFeeds): the
// component's row holds that text, the display tree stored for it is that text's, and the display
// read of it draws the formula with the source the note wrote.
func TestAnImportKeepsEachCarriageReturnOfAProseDisplayFormula(t *testing.T) {
	// Not parallel: CreateStagedForTest changes pmdoc's process-wide creation policy.
	defer pmdoc.CreateStagedForTest()()
	ctx := context.Background()
	files := map[string]string{"formula.md": "---\ntitle: Formula\n---\nLead.\r\r$$\ra\r\nb\rc\n$$\r\nAfter.\r"}
	const want = "Lead.\n\n$$\na\r\nb\rc\n$$\r\nAfter.\n"
	fake := &fakeSource{t: t, files: files, treeShaFollowsCommit: true}
	importer, database := newImporterFixture(t, fake)
	fake.commit = commitOne
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("import %s: %v", commitOne, err)
	}
	var prose string
	if err := database.Pool.QueryRow(ctx,
		`select prose from components where project_key = 'CORE' and id = 'formula'`).Scan(&prose); err != nil {
		t.Fatalf("read the formula component's prose: %v", err)
	}
	if prose != want {
		t.Fatalf("the component's row holds the prose %q, want %q", prose, want)
	}
	// The tree is read after the same commit is projected again through the boundary that takes a
	// caller-owned model, as the test above reads its trees.
	contents := map[string][]byte{}
	for name, content := range files {
		contents[name] = []byte(content)
	}
	parsed, err := notes.Parse(contents)
	if err != nil {
		t.Fatalf("parse the notes: %v", err)
	}
	source, err := importer.loadSourceByRepo(ctx, "CORE", archRepo)
	if err != nil {
		t.Fatalf("load the source for a repeated projection: %v", err)
	}
	if source.LastTreeSha == nil {
		t.Fatal("the imported source has no tree SHA")
	}
	if _, err := importer.project(ctx, source, commitOne, *source.LastTreeSha, contents, parsed); err != nil {
		t.Fatalf("project the same commit again: %v", err)
	}
	key := texttrees.Key{Sum: pmdoc.TextSum(want), Mode: pmdoc.DisplayLatest}
	stored, err := texttrees.New(database.Pool).ReadKeys(ctx, []texttrees.Key{key})
	if err != nil {
		t.Fatalf("read the display tree of the formula's prose: %v", err)
	}
	if tree, held := stored[key]; !held {
		t.Errorf("the table holds no display tree of the prose %q", want)
	} else if wanted := pmdoc.DisplayJSON(want, pmdoc.DisplayLatest); !bytes.Equal(tree, wanted) {
		t.Errorf("the stored display tree of the prose is\n\t%s\nwant\n\t%s", tree, wanted)
	}
	var sources []string
	pmdoc.Walk(pmdoc.ReadForDisplay(want, pmdoc.DisplayLatest), func(node *pmdoc.Node) bool {
		if node.Type == "math_block" {
			sources = append(sources, pmdoc.MathSource(node))
		}
		return true
	})
	if wanted := []string{"a\r\nb\rc"}; !slices.Equal(sources, wanted) {
		t.Errorf("the prose %q draws the display sources %q, want %q", want, sources, wanted)
	}
}
