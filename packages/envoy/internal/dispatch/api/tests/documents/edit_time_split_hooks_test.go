//go:build !race && testhooks

package documents_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const splitEdits = 6

func shortened(t *testing.T, markdown string, wanted int) string {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the given document: %v", err)
	}
	size := 0
	var kept []*pmdoc.Node
	for _, block := range tree.Children {
		one := *tree
		one.Children = []*pmdoc.Node{block}
		length := len(markdownOf(t, &one))
		if length > wanted/3 || size+length > wanted {
			continue
		}
		kept, size = append(kept, block), size+length
	}
	tree.Children = kept
	return markdownOf(t, tree)
}

func splitPlaces(t *testing.T, state []byte) []editPlace {
	t.Helper()
	tree := treeOf(t, decodedState(t, state))
	places := manyPlaces(markdownOf(t, tree), tree, splitEdits, 1)
	if len(places) < splitEdits {
		t.Fatalf("the document has %d places, want %d", len(places), splitEdits)
	}
	return places
}

func withoutTypedBlocks(markdown string) string {
	var kept []string
	for _, line := range strings.Split(markdown, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), ":::") {
			line = ""
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

//nolint:paralleltest // it times the work of the whole process.
func TestTheInsertOfAVersionByItsTriggers(t *testing.T) {
	file := os.Getenv(givenFileEnv)
	if file == "" {
		t.Skip("no given document")
	}
	text, err := os.ReadFile(file) //nolint:gosec // G304: the file that the caller names.
	if err != nil {
		t.Fatal(err)
	}
	runs, err := strconv.Atoi(os.Getenv(editTimeRunsEnv))
	if err != nil {
		t.Fatal(err)
	}
	issue := os.Getenv(givenSpecEnv)
	plain := withoutTypedBlocks(string(text))
	small := shortened(t, plain, 100_000)
	const (
		documentOff = "alter table artifact_versions disable trigger artifact_versions_document_search"
		vectorOff   = "alter table artifact_versions disable trigger artifact_versions_search"
		buildOnly   = `create or replace function artifact_versions_search() returns trigger language plpgsql as $$
			begin
				perform search_vector('', search_document_text(new.markdown));
				new.search := null;
				return new;
			end $$`
	)
	for _, shape := range []struct{ name, spec, text string }{
		{"spec-920KB", issue, string(text)}, {"document-920KB", "", plain}, {"spec-100KB", issue, small}, {"document-100KB", "", small},
	} {
		t.Run(shape.name, func(t *testing.T) {
			t.Setenv(givenSpecEnv, shape.spec)
			filled := givenDocument(t, shape.name, shape.text)
			took, logs, holds := map[string][]time.Duration{}, map[string][]time.Duration{}, map[string][]time.Duration{}
			variants := []struct {
				name string
				sql  []string
			}{
				{"nothing", nil},
				{"document-search", []string{documentOff}},
				{"document-search,vector-in-the-row", []string{documentOff, buildOnly}},
				{"document-search,vector-in-the-row,build", []string{documentOff, vectorOff}},
			}
			for run := 1; run <= runs; run++ {
				for _, variant := range variants {
					t.Run(fmt.Sprintf("%s/%d", variant.name, run), func(t *testing.T) {
						rig := newEditRig(t, storetest.OpenFilled(t, filled))
						warmUp(t, rig, rig.named(t, warmUpDocument))
						given := rig.given(t)
						places := splitPlaces(t, rig.stored(t, given))
						ctx := context.Background()
						for _, statement := range variant.sql {
							if _, err := rig.database.Pool.Exec(ctx, statement); err != nil {
								t.Fatalf("switch off %s: %v", variant.name, err)
							}
						}
						if _, err := rig.database.Pool.Exec(ctx, "vacuum (analyze)"); err != nil {
							t.Fatal(err)
						}
						for number, place := range places {
							seen := 0
							report := func(sql string, arguments int, spent time.Duration, logged int64) {
								sql = strings.Join(strings.Fields(sql), " ")
								if !strings.HasPrefix(sql, "with head as (select coalesce(") {
									return
								}
								seen++
								took[variant.name] = append(took[variant.name], spent)
								logs[variant.name] = append(logs[variant.name], time.Duration(logged))
								fmt.Printf("SPLIT shape=%s without=%s run=%d edit=%d took=%.1fms arguments=%d logged=%d\n", shape.name, variant.name, run, number+1, float64(spent.Microseconds())/1000, arguments, logged)
							}
							store.OneByOne.Store(&report)
							timed := rig.edit(t, given, editRequest{ops: []model.EditOp{{Op: "replace", Find: place.phrase, With: place.phrase + " again"}}})
							store.OneByOne.Store(nil)
							if seen != 1 {
								t.Fatalf("edit %d inserted %d versions, want 1", number+1, seen)
							}
							holds[variant.name] = append(holds[variant.name], timed.hold)
						}
						if run == 1 && variant.name == "nothing" {
							var markdown, kept, inRow, inDocument, inIssue int64
							if err := rig.database.Pool.QueryRow(ctx, `select octet_length(v.markdown), pg_column_size(v.markdown), coalesce(pg_column_size(v.search), 0),
								coalesce((select pg_column_size(d.search) from document_search d where d.artifact_id = v.artifact_id), 0),
								coalesce((select pg_column_size(i.search) from issues i join artifacts a on a.issue_key = i.key where a.id = v.artifact_id and a.is_primary), 0)
								from artifact_versions v where v.artifact_id = $1 order by v.number desc limit 1`, given.id).Scan(&markdown, &kept, &inRow, &inDocument, &inIssue); err != nil {
								t.Fatal(err)
							}
							fmt.Printf("SPLIT-SIZES shape=%s markdown=%d stored-markdown=%d vector-in-the-version=%d in-document-search=%d in-the-issue=%d\n", shape.name, markdown, kept, inRow, inDocument, inIssue)
						}
					})
				}
			}
			for _, variant := range variants {
				if len(took[variant.name]) > 0 {
					fmt.Printf("SPLIT-MEDIAN shape=%s without=%s edits=%d took=%.1fms logged=%.0f hold=%.3f\n", shape.name, variant.name, len(took[variant.name]),
						medianSeconds(took[variant.name])*1000, medianSeconds(logs[variant.name])*1e9, medianSeconds(holds[variant.name]))
				}
			}
		})
	}
}
