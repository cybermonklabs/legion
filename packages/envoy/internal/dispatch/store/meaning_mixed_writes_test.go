package store

import (
	"context"
	"strings"
	"testing"
)

// installOldForgetForControl installs the former blind deletion in this test
// database, so the regression control exercises the old statement trigger.
func installOldForgetForControl(t *testing.T, db *Store, set MeaningCodeSet) {
	t.Helper()
	execMeaning(t, db.Pool, `create function public.test_meaning_forget(p_kinds text[], p_ids text[]) returns void
language sql as $$
  with keys as (select distinct k.kind, k.id from unnest(p_kinds, p_ids) as k(kind, id)),
  comments as (delete from `+set.CodeTable(MeaningCodeComment)+` c using keys k where k.kind = 'comment_block' and c.id = k.id),
  documents as (delete from `+set.CodeTable(MeaningCodeDocument)+` c using keys k where k.kind = 'document_block' and c.id = k.id)
  delete from `+set.HalfvecTable()+` h using keys k where h.kind = k.kind and h.id = k.id
$$`)
}

// A statement-level DELETE or UPDATE trigger must not forget a key that a sibling
// INSERT in the same data-modifying CTE has already replaced. Both stores have
// independent set-specific triggers, so exercise the current store and set rows.
func TestMeaningCodesKeepMixedStatementReplacements(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"delete", "update"} {
		for _, otherSet := range []bool{false, true} {
			for _, control := range []bool{false, true} {
				if control && operation == "update" {
					continue
				}
				t.Run(operation+map[bool]string{false: "/current", true: "/set"}[otherSet]+map[bool]string{false: "/fixed", true: "/old-forget"}[control], func(t *testing.T) {
					t.Parallel()
					db := openTestStore(t)
					seed := seedMeaningWindows(t, db, "MXED", 1, 2)
					ctx := context.Background()
					set := currentMeaningCodeSet
					table, columns, predicate := "embeddings", "kind,id,text_snapshot,content_hash,model,embedding,embedded_at,covers", "kind='document_block'"
					values := `kind,id,'replacement','new-hash','review',` + meaningVectorSQL("77") + `,now(),array['replacement']`
					if otherSet {
						execMeaning(t, db.Pool, embeddingSetRowsStandIn)
						execMeaning(t, db.Pool, `select meaning_codes_create_set('_s7',7,'embedding_set_rows','set-seven',256)`)
						execMeaning(t, db.Pool, `insert into embedding_set_rows(set_id,kind,id,text_snapshot,content_hash,embedding,embedded_at,covers)
					 select 7,kind,id,text_snapshot,content_hash,(select array_agg(sin(i)::real) from generate_series(1,256) i)::vector,now(),covers
					 from embeddings where kind='document_block'`)
						id := int64(7)
						var err error
						set, err = db.MeaningCodeSetFor(ctx, &id)
						if err != nil {
							t.Fatal(err)
						}
						table, columns, predicate = "embedding_set_rows", "set_id,kind,id,text_snapshot,content_hash,embedding,embedded_at,covers", "set_id=7 and kind='document_block'"
						values = `7,kind,id,'replacement','new-hash',(select array_agg((-0.5)::real) from generate_series(1,256))::vector,now(),array['replacement']`
					}
					if control {
						prefix := "meaning_codes"
						if otherSet {
							prefix += "_s7"
						}
						def := meaningCodesFunctionDef(t, db, prefix+"_deleted")
						old := "perform public." + prefix + "_write(v_kinds, v_ids);"
						if !strings.Contains(def, old) {
							t.Fatal("delete trigger has no source reconciliation call")
						}
						installOldForgetForControl(t, db, set)
						execMeaning(t, db.Pool, strings.Replace(def, old, "perform public.test_meaning_forget(v_kinds, v_ids);", 1))
					}
					requireMeaningCodesTrue(t, db, set, "before mixed write")
					var first string
					var statement string
					if operation == "delete" {
						statement = `with changed as (delete from ` + table + ` where ` + predicate + ` returning kind,id), made as (insert into ` + table + ` (` + columns + `) select ` + values + ` from changed limit 1 returning id) select id from made`
					} else {
						statement = `with changed as (update ` + table + ` set id=id||'-moved' where ` + predicate + ` and id=$1 returning kind,left(id,length(id)-6) as id), made as (insert into ` + table + ` (` + columns + `) select ` + values + ` from changed returning id) select id from made`
					}
					args := []any{}
					if operation == "update" {
						args = append(args, seed.documentWindows[0])
					}
					if err := db.Pool.QueryRow(ctx, statement, args...).Scan(&first); err != nil {
						t.Fatal(err)
					}
					diffs, err := db.MeaningCodesDifferences(ctx, set)
					if err != nil {
						t.Fatal(err)
					}
					if control {
						if len(diffs) != 1 || !strings.HasSuffix(diffs[0], ": missing") {
							t.Fatalf("old forget control: expected missing replacement; got %v", diffs)
						}
						t.Logf("control: old forget loses replacement: %s", diffs[0])
					} else if len(diffs) != 0 {
						t.Fatalf("%s replacement %s: mirror differences: %v", operation, first, diffs)
					}
				})
			}
		}
	}
}
