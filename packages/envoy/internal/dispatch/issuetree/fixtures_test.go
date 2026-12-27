package issuetree

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

type productionTreeShape struct {
	name                                                  string
	comments, asks, docs, files, images, children, blocks int
	spec, plan, verification                              int
}

var productionTreeShapes = []productionTreeShape{
	{name: "issue-page", comments: 705, asks: 78, docs: 71, files: 52, images: 581, children: 82, blocks: 1108, spec: 638, plan: 199, verification: 271},
	{name: "document-heavy", comments: 113, asks: 5, docs: 69, blocks: 45738, spec: 663},
	{name: "comment-heavy", comments: 9252},
}

func TestTreeProductionFixtureBounds(t *testing.T) {
	for _, shape := range productionTreeShapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			ctx := t.Context()
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := tx.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`set local jit=off`)
			exec(`insert into projects (key,name,default_assignee) values ('TREE','Tree fixtures','alice')`)
			exec(`insert into issues (key,project_key,number,title,parent_key,created_by,rank)
				select 'TREE-'||n,'TREE',n,'Issue '||n,case when n>1 then 'TREE-1' end,
				'{"kind":"user","id":"alice"}'::jsonb,lpad(n::text,8,'0') from generate_series(1,1+$1::int) n`, shape.children)
			// The triggers cost each comment some milliseconds and write rows that no tree reads. So they fire for the
			// first comment, and the others are copies of it, written with the triggers off.
			exec(`insert into comments (issue_key,author,body)
				values ('TREE-1','{"kind":"user","id":"alice"}','Comment 1'||repeat(' words',24))`)
			exec(`set local session_replication_role = replica`)
			const batch = 3000
			for first := 2; first <= shape.comments; first += batch {
				exec(`insert into comments select copied.*
					from (select c as comment from comments c where c.issue_key='TREE-1' limit 1) stamped
					cross join generate_series($1::int,$2::int) n
					cross join lateral (select 'Comment '||n||repeat(' words',24) as text) body
					cross join lateral jsonb_populate_record(stamped.comment, jsonb_build_object(
						'id',gen_random_uuid(),'body',body.text,'search',search_vector('',search_text(body.text)))) copied`,
					first, min(first+batch-1, shape.comments))
			}
			exec(`set local session_replication_role = origin`)
			exec(`insert into asks (issue_key,author,question)
				select 'TREE-1','{"kind":"user","id":"alice"}'::jsonb,'Question '||n||repeat(' words',24)
				from generate_series(1,$1::int) n`, shape.asks)
			exec(`insert into artifacts (issue_key,project_key,slug,name,kind,is_primary,role,created_by)
				select 'TREE-1','TREE','doc-'||n,'Document '||n,'doc',n=1,
				case when n=2 and $2::int>0 then 'plan' when n=3 and $3::int>0 then 'verification' end,
				'{"kind":"user","id":"alice"}'::jsonb from generate_series(1,$1::int) n`, shape.docs, shape.plan, shape.verification)
			exec(`insert into artifacts (issue_key,project_key,slug,name,kind,created_by)
				select 'TREE-1','TREE',kind||'-'||n,kind||' '||n,kind,'{"kind":"user","id":"alice"}'::jsonb
				from (values ('file',$1::int),('image',$2::int)) k(kind,count)
				cross join lateral generate_series(1,k.count) n`, shape.files, shape.images)
			if shape.blocks > 0 {
				divisor := max(1, shape.docs-3)
				if shape.plan == 0 && shape.verification == 0 {
					divisor = max(1, shape.docs-1)
				}
				exec(`with docs as (
					select id,ref_key,split_part(slug,'-',2)::int as n from artifacts where issue_key='TREE-1' and kind='doc'
				), amount as (
					select id,ref_key,case when n=1 then $1::int when n=2 and $2::int>0 then $2 when n=3 and $3::int>0 then $3
					else ($4::int-$1-$2-$3)/$5::int + case when n-case when $2+$3>0 then 4 else 2 end < ($4-$1-$2-$3)%$5 then 1 else 0 end end as count
					from docs
				)
				insert into document_blocks (artifact_id,block_id,node_id,type,text_sha256,excerpt,changed_version,changed_at,position)
				select a.id,'b-'||n,a.ref_key||'#b-'||n,'requirement','', 'Statement '||n||repeat(' words',24),1,now(),n
				from amount a cross join lateral generate_series(1,a.count) n`, shape.spec, shape.plan, shape.verification, shape.blocks, divisor)
				exec(`insert into document_block_texts (artifact_id,block_id,version,text)
					select d.artifact_id,d.block_id,1,d.excerpt from document_blocks d join artifacts a on a.id=d.artifact_id where a.issue_key='TREE-1'`)
			}
			got := []int{0, 0, 0, 0, 0, 0}
			if err := tx.QueryRow(ctx, `select (select count(*) from comments where issue_key='TREE-1'),
				(select count(*) from asks where issue_key='TREE-1'),(select count(*) from artifacts where issue_key='TREE-1' and kind='doc'),
				(select count(*) from artifacts where issue_key='TREE-1'),(select count(*) from issues where parent_key='TREE-1'),
				(select count(*) from document_blocks d join artifacts a on a.id=d.artifact_id where a.issue_key='TREE-1')`).Scan(&got[0], &got[1], &got[2], &got[3], &got[4], &got[5]); err != nil {
				t.Fatal(err)
			}
			want := []int{shape.comments, shape.asks, shape.docs, shape.docs + shape.files + shape.images, shape.children, shape.blocks}
			if !slices.Equal(got, want) {
				t.Fatalf("fixture counts comments/asks/docs/artifacts/children/blocks = %v, want %v", got, want)
			}
			exec(`analyze comments`)
			exec(`analyze asks`)
			exec(`analyze artifacts`)
			exec(`analyze document_blocks`)
			source := NewStoreSource(tx, "TREE-1", model.Actor{Kind: "user", ID: "alice"}, model.Viewer{Open: true, All: true})
			at := Position{Kind: "issue", ID: "TREE-1"}
			root := displaymodel.IssueTreeNode{ID: at.ID, Kind: at.Kind, Text: "Issue 1"}
			cursor := func(p Position) *string { return &p.After }
			var took [2][]time.Duration
			for n := range 205 {
				pos := at
				for pass := range 2 {
					start := time.Now()
					frame := displaymodel.IssueTreeRead{Issue: at.ID}
					var top *displaymodel.IssueTreeNode
					if pass == 0 {
						window, err := source.LoadCommentWindow(ctx)
						if err != nil {
							t.Fatal(err)
						}
						source.UseCommentWindow(window)
						frame.Documents, frame.DocumentNodes, err = source.Documents(ctx)
						if err != nil {
							t.Fatal(err)
						}
						top = &root
					}
					answer, err := Page(ctx, source, pos, top, frame, cursor, MaxChildren)
					if err != nil {
						t.Fatal(err)
					}
					encoded, err := json.Marshal(answer)
					if err != nil {
						t.Fatal(err)
					}
					elapsed := time.Since(start)
					if n >= 5 {
						took[pass] = append(took[pass], elapsed)
					}
					if len(answer.Nodes) == 0 || len(answer.Nodes) > MaxNodes || len(encoded)+1 > MaxBytes {
						t.Fatalf("page %d nodes=%d bytes=%d", pass, len(answer.Nodes), len(encoded)+1)
					}
					if pass == 0 {
						if answer.Cursor == nil {
							t.Fatal("fixture had no continuation")
						}
						pos.After = *answer.Cursor
					}
				}
			}
			for pass, reads := range took {
				slices.Sort(reads)
				p95, p99 := reads[189], reads[197]
				t.Logf("%s page=%d reads=%d p95=%s p99=%s", shape.name, pass+1, len(reads), p95, p99)
				if p95 > 300*time.Millisecond || p99 > time.Second {
					t.Error(fmt.Errorf("latency budget exceeded for page %d", pass+1))
				}
			}
		})
	}
}
