package store

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const vectorsThatStand = `select coalesce(string_agg(project_key || ' ' || model || ' ' || round((embedding::real[])[1]::numeric, 2), '; ' order by project_key), '')
	from meaning_vectors where kind = $1 and id = $2`

// A repair can find that a moved window has no vector under its new project, and come to copy it only after a store
// has written one there. The older vector still stands under the project before, and can be of the same model.
func TestMeaningVectorRepairDoesNotOverwriteNewWindow(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "the vector under the owner's project first", true: "control: the other one first"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			const artifact = "33333333-3333-4333-8333-333333333333"
			const window = artifact + "#b1"
			execFixture(t, ctx, db, "make the destination", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@example.test')`)
			execFixture(t, ctx, db, "make the document", `insert into artifacts(id,project_key,slug,name,kind,created_by)
				values ($1::uuid,'LABL','doc','Document','doc','{"kind":"user","id":"alice"}')`, artifact)
			execFixture(t, ctx, db, "embed its window", `insert into embeddings_given(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values ('document_block',$1,'test','v1','v1',`+readableCopiesVector+`,'model',now())`, window)
			execFixture(t, ctx, db, "move the document", `update artifacts set project_key = 'MVTO' where id = $1::uuid`, artifact)
			execFixture(t, ctx, db, "store the window again", storedVectors("document_block", "0.02", "model", window))
			requireSwitchText(t, db.Pool, "the vectors before the repair", "LABL model 0.01; MVTO model 0.02", vectorsThatStand, "document_block", window)
			if control {
				var definition string
				if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_owner_copy(text,text,text)'::regprocedure)`).Scan(&definition); err != nil {
					t.Fatal(err)
				}
				const first = `order by v.project_key = v_owner.project_key desc`
				if strings.Count(definition, first) != 1 {
					t.Fatalf("meaning_vectors_owner_copy does not hold %q once:\n%s", first, definition)
				}
				execFixture(t, ctx, db, "turn the order", strings.Replace(definition, first, strings.TrimSuffix(first, " desc"), 1))
			}
			execFixture(t, ctx, db, "copy the window", `select pg_advisory_xact_lock(hashtextextended('meaning_vectors:document_block/`+artifact+`', 0));
				select meaning_vectors_owner_copy('document_block', '`+artifact+`', '`+window+`')`)
			if control {
				requireSwitchText(t, db.Pool, "control: the vectors after the copy", "LABL model 0.01; MVTO model 0.01", vectorsThatStand, "document_block", window)
				return
			}
			requireSwitchText(t, db.Pool, "the vectors after the copy", "LABL model 0.01; MVTO model 0.02", vectorsThatStand, "document_block", window)
			repairRun(t, db, 20, 1)
			requireSwitchText(t, db.Pool, "the vectors after the repair", "MVTO model 0.02", vectorsThatStand, "document_block", window)
		})
	}
}
