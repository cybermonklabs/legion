//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// linesAtTheCape is a text of about 50 bytes a line, each line a paragraph.
func linesAtTheCape(count int) string {
	lines := make([]string, count)
	for index := range lines {
		lines[index] = fmt.Sprintf("Line-%04d crosses the rhumb lines at the cape", index)
	}
	return strings.Join(lines, "\n\n") + "\n"
}

// A write whose trigger makes the search vector of a long text fails with this function in place.
const noLongVectorInATrigger = `create or replace function public.search_vector(head text, body text) returns tsvector
language plpgsql immutable strict as $$
begin
  if pg_trigger_depth() > 0 and length(body) > 10000 then
    raise exception 'the search vector is made under the lock';
  end if;
  return to_tsvector('english', head) || to_tsvector('english', body);
end $$`

func loadWithVector(t *testing.T, service *Service, artifactID string, ops []model.EditOp, precondition *model.EditPrecondition) context.Context {
	t.Helper()
	loaded, load := service.LoadBeforeLock(testwait.Context(t), artifactID, store.ArtifactOwner(artifactID))
	loaded, load = service.VectorBeforeLock(loaded, load, ops, precondition)
	if !load.Needed() {
		t.Fatal("the edit prepares nothing before the lock")
	}
	if err := load.Load(loaded); err != nil {
		t.Fatalf("the load before the lock: %v", err)
	}
	return loaded
}

func TestAnEditOfALargeDocumentMakesItsSearchVectorBeforeTheLock(t *testing.T) {
	t.Parallel()
	const table = "| Key | Value |\n| --- | --- |\n| delete | row |\n| retain | row |\n\n"
	lines := linesAtTheCape(1600)
	replaced := strings.Replace(lines, "Line-0700", "Solstice-0700", 1)
	for _, row := range []struct {
		name                                     string
		before, want                             string
		resident, guarded, deletesRow, overtaken bool
	}{
		{name: "the edit loads the document", before: lines, want: replaced},
		{name: "a page has the document open", before: lines, want: replaced, resident: true},
		{name: "the edit names the document that it read", before: lines, want: replaced, guarded: true},
		{name: "the edit deletes a row of a table", before: table + lines, want: strings.Replace(table, "| delete | row |\n", "", 1) + lines, guarded: true, deletesRow: true},
		{name: "a page writes between the vector and the lock", before: lines, want: replaced + "\nPage paragraph.\n", overtaken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, database, _, artifactID := newPreloadService(t, row.before)
			openPage := func() {
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Fatalf("a page opens the document: %v", err)
				}
			}
			if row.resident {
				openPage()
			}
			ops := replaceOp("Line-0700", "Solstice-0700")
			if row.deletesRow {
				ops = []model.EditOp{{Op: "delete_row", Block: persistedProofTree(t, database, artifactID).Children[0].ID(), Index: []byte("1")}}
			}
			var precondition *model.EditPrecondition
			if row.guarded {
				precondition = &model.EditPrecondition{Document: tokenOfStored(t, database, artifactID)}
			}
			loaded := loadWithVector(t, service, artifactID, ops, precondition)
			if row.overtaken {
				if loaded.Value(expectedTextKey{}).(*expectedText).vector == "" {
					t.Fatal("no vector was made before the page's write, so nothing here can be overtaken")
				}
				openPage()
				if err := browserStyleWrite(service, artifactID, appendBlocks(t, "Page paragraph.\n"), make(chan struct{})); err != nil {
					t.Fatalf("the page edits the document: %v", err)
				}
				waitForLandedAppends(t, service, artifactID)
			} else if _, err := database.Pool.Exec(context.Background(), noLongVectorInATrigger); err != nil {
				t.Fatal(err)
			}

			outcome, _, err := applyLoadedEdit(service, loaded, artifactID, ops, precondition, func() {})
			if err != nil {
				t.Fatalf("the edit after the vector before the lock: %v", err)
			}
			requireEditStored(t, database, artifactID, outcome, row.want)
			var ofItsText, copied bool
			if err := database.Pool.QueryRow(context.Background(), `
				select v.search::text = search_vector('', search_document_text(v.markdown))::text, v.search::text = d.search::text
				  from artifact_versions v join document_search d on d.artifact_id = v.artifact_id and d.number = v.number
				 where v.artifact_id = $1 order by v.number desc limit 1`, artifactID).Scan(&ofItsText, &copied); err != nil {
				t.Fatalf("compare the version's vector: %v", err)
			}
			if !ofItsText || !copied {
				t.Errorf("the version's vector is its text's: %t, and its document_search row's: %t; want both", ofItsText, copied)
			}
		})
	}
}
