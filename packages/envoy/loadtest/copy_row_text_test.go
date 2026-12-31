package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// TestTheCopyRefusesARowWithoutItsText: a refusal of the copy that a row's text causes says what is
// wrong and where, with a hash in place of a branch, a repository or a key, and without the document
// parser's reason, which quotes the document.
func TestTheCopyRefusesARowWithoutItsText(t *testing.T) {
	t.Parallel()
	const (
		repo      = "a-planted-owner/repo"
		first     = "fix/OLD-1-a-planted-title"
		second    = "fix/NEW-1-a-planted-title"
		malformed = ":::a-planted-title{#a}\nText.\n:::\n"
	)
	renamed := copyVersionMaps{keys: []copyRename{{old: "OLD", new: "NEW"}}}
	spaced := copyVersionMaps{keys: []copyRename{{old: "OLD", new: "NO BRANCH"}}}
	drawn := make([]string, copyRepositoryImageDraws)
	for attempt := range drawn {
		drawn[attempt] = copyRepositoryImage(1, repo, attempt)
	}
	for _, tc := range []struct {
		name string
		run  func() error
		want string
	}{
		{"two branches of one image", func() error {
			branches := newCopyBranchMap(map[string]bool{first: true, second: true})
			if _, err := branches.image(renamed, first); err != nil {
				return fmt.Errorf("the first branch: %w", err)
			}
			_, err := branches.image(renamed, second)
			return err
		}, "the branches " + rowTextHash(first) + " and " + rowTextHash(second) + " would both be copied as one name"},
		{"a branch whose image names none", func() error {
			_, err := newCopyBranchMap(map[string]bool{first: true}).image(spaced, first)
			return err
		}, "the branch " + rowTextHash(first) + " would be copied as a name that is no branch's"},
		{"a branches entry whose image names no branch", func() error {
			_, err := spaced.branchEntry(repo + ":" + first)
			return err
		}, "the branches entry " + rowTextHash(repo+":"+first) + " would be copied as one that names no branch"},
		{"a repository with no free made-up name", func() error {
			_, err := nameCopyRepositories(1, nil, drawn, map[string]bool{repo: true})
			return err
		}, "every made-up repository for " + rowTextHash(repo)},
		{"a path with no name in the copy", func() error { return copyPathRefusal("merge_window_code_owners", repo, "a-planted-title.md") },
			"merge_window_code_owners: the file path " + rowTextHash("a-planted-title.md") + " of " + rowTextHash(repo)},
		{"a key that a stored document's shape lacks", func() error {
			_, err := copyJSONFields(map[string]string{copyJSONNumber: "sequence"}, nil).rewrite([]byte(`{"sequence": 1, "a-planted-title": {}}`), keepJSONValue)
			return err
		}, "its shape names no json.Delim at $.(a key of " + rowTextHash("a-planted-title") + ")"},
		{"a document that seeds no room", func() error {
			_, err := copyDocumentSeed("d-1", malformed)
			return err
		}, "CopySeedUpdate for d-1: its blocks do not read"},
		{"a version that no longer reads once copied", func() error {
			history := copyHistory{
				document: "d-1", text: newCopyDocumentText(copyVersionMaps{}, "d-1", false),
				before: map[int]versions.Stored{3: {Number: 3, Text: "Text.\n"}}, after: map[int]versions.Stored{3: {Number: 3, Text: malformed}},
				blocks: map[copyHistoryVersion]map[string]string{},
			}
			_, err := history.blockTexts(3, true)
			return err
		}, "version 3 of document d-1 reads no blocks once copied, as it did before: its blocks do not read"},
		{"a block that its copy lacks", func() error {
			history := copyHistory{document: "d-1", text: newCopyDocumentText(copyVersionMaps{}, "d-1", false), blocks: map[copyHistoryVersion]map[string]string{}}
			_, err := history.copiedBlock("a-planted-id", 3)
			return err
		}, "block " + rowTextHash("a-planted-id") + " of version 3 of document d-1 is in no block of its copy"},
		{"a block with more texts than the copy makes up", func() error {
			text := newCopyDocumentText(copyVersionMaps{}, "d-1", false)
			one := func(func(int, *rand.Rand) string) string { return "one" }
			if _, err := text.image("a-planted-id", "note", "first", one); err != nil {
				return fmt.Errorf("the first text: %w", err)
			}
			_, err := text.image("a-planted-id", "note", "other", one)
			return err
		}, "block " + rowTextHash("a-planted-id") + " holds more texts of 5 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.run()
			if err == nil {
				t.Fatal("the copy took it")
			}
			if strings.Contains(err.Error(), "planted") {
				t.Errorf("the refusal holds a row's text: %v", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the refusal is %q; want %q in it", err, tc.want)
			}
		})
	}
}

// TestAFailedFillsRecordHoldsNoRow: the reason that copy-fills records in the copy, and prints each
// time it is run again, leaves out the server's message.
func TestAFailedFillsRecordHoldsNoRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	progress := copyProgress{pool: storetest.Open(t).Pool, copyID: "row-text"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	cause := fmt.Errorf("fill the documents: %w", &pgconn.PgError{Severity: "ERROR", Code: "22P02", Message: `invalid input syntax for type json: "a-planted-title"`})
	if err := invalidateCopySearchFill(ctx, progress, t.TempDir(), cause); err == nil {
		t.Fatal("a failed fill answered no error")
	}
	var raw []byte
	if err := progress.pool.QueryRow(ctx, `select record from public.loadtest_copy_progress where step = $1`, copyStepSearchFillFailed).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var recorded string
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(recorded, "planted") || !strings.Contains(recorded, "fill the documents: database error (SQLSTATE 22P02)") {
		t.Errorf("the copy records %q; want the SQLSTATE and no text of the row", recorded)
	}
}
