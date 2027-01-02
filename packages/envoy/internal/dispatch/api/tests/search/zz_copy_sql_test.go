//go:build testhooks

package search_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	copyParameter = regexp.MustCompile(`\$(\d+)`)
	copyColumn    = regexp.MustCompile(`v\.(\w+) <~>`)
)

func copyLiteral(t *testing.T, value any) string {
	t.Helper()
	v := reflect.ValueOf(value)
	if !v.IsValid() || (v.Kind() == reflect.Pointer || v.Kind() == reflect.Slice) && v.IsNil() {
		return "NULL"
	}
	if at, ok := value.(time.Time); ok {
		return "'" + at.Format(time.RFC3339Nano) + "'"
	}
	switch v.Kind() {
	case reflect.Pointer:
		return copyLiteral(t, v.Elem().Interface())
	case reflect.String:
		return "'" + strings.ReplaceAll(v.String(), "'", "''") + "'"
	case reflect.Bool, reflect.Int, reflect.Int32, reflect.Int64, reflect.Float32, reflect.Float64:
		return fmt.Sprint(value)
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return copyLiteral(t, string(v.Bytes()))
		}
		if v.Type().Elem().Kind() == reflect.String {
			quoted := make([]string, v.Len())
			for n := range quoted {
				quoted[n] = `"` + strings.ReplaceAll(strings.ReplaceAll(v.Index(n).String(), `\`, `\\`), `"`, `\"`) + `"`
			}
			return "'" + strings.ReplaceAll("{"+strings.Join(quoted, ",")+"}", "'", "''") + "'"
		}
	}
	t.Fatalf("no literal for %T %v", value, value)
	return ""
}

func TestZzCopySQL(t *testing.T) {
	w := buildVectorArmWorld(t, "VMONE", testserver.TestServerOptions{EmbedBudget: apitest.PastTheRun})
	ctx := context.Background()
	run := func(what, statement string, arguments ...any) {
		t.Helper()
		if _, err := w.database.Pool.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	run("project", `insert into projects (key, name, default_assignee) values ('VCOPA', 'Copy', 'alice')`)
	run("issues", `insert into issues (key, project_key, number, title, status, created_by, rank) select 'VCOPA-' || n, 'VCOPA', n, 'Issue ' || n, 'todo', '{"kind":"user","id":"alice"}', 'U' from generate_series(1, 8) n`)
	run("comments", `insert into comments (issue_key, author, body) select 'VCOPA-' || 1 + n % 8, '{"kind":"user","id":"alice"}', 'message ' || n from generate_series(1, 1100) n`)
	for n := range 4 {
		apitest.AsOfUpload(t, w.handler, "/api/v1/issues/VCOPA-1", fmt.Sprintf("notes-%d.md", n), fmt.Sprintf("# Notes %d\n\nThe tides of day %d.\n", n, n))
	}
	run("base", `create table zz_base as select n, (select array_agg((random() - 0.311)::real + 0 * n order by i) from generate_series(1, 1536) i)::vector(1536) as v from generate_series(0, 299) n`)
	run("no text waits", `delete from embeddings where project_key = 'VCOPA' or id like 'VCOPA%' or split_part(split_part(id, '/', 2), '#', 1) in (select id::text from comments where body like 'message %')`)
	run("the queue is empty", `delete from embedding_queue`)
	if err := w.database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	run("pieces", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers, project_key)
		select o.kind, o.id, 'window ' || o.id, md5(o.id), md5(o.id), (subvector(a.v, 1, 768)::vector || subvector(b.v, 769, 768)::vector)::vector(1536), $1, now(), '{}', 'VCOPA'
		  from (select 'issue' as kind, key as id, number::bigint as n from issues where project_key = 'VCOPA'
		        union all select 'comment_block', 'comment/' || id || '#w' || g, row_number() over (order by id, g) from comments cross join generate_series(1, 2) g where body like 'message %'
		        union all select 'document_block', id || '#p' || g, row_number() over (order by id, g) from artifacts cross join generate_series(1, 150) g where project_key = 'VCOPA' and name like 'notes-%') o
		  join zz_base a on a.n = (o.n * 7 + length(o.kind)) % 300 join zz_base b on b.n = (o.n * 11 + o.n / 300) % 300`, w.embedder.Identity())
	run("statistics", `analyze`)
	if _, err := w.database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}

	vector := make([]float32, 1536)
	for n := range vector {
		vector[n] = float32(n%7) - 3
	}
	parameters := core.SearchParameters{Text: "how the copy is measured", Project: "VCOPA", Limit: core.SearchDefaultLimit, Viewer: apitest.EveryProjectViewer}
	scan := core.SearchScanSettingsForTest(*core.SearchMeaningScanForTest, time.Minute)
	t.Logf("the settings of a scan: %q", scan)
	var settings []string
	for _, setting := range scan {
		for _, one := range strings.Split(setting, ";") {
			if one = strings.TrimSpace(one); one != "" && !strings.Contains(one, "timeout") {
				settings = append(settings, one)
			}
		}
	}
	type statement struct{ kind, name, settings, body string }
	var statements []statement
	signs := map[string]string{}
	for _, arm := range *core.MeaningVectorArmKindsForTest() {
		q := core.ServerNewMeaningQueueForTest(w.served.Server, parameters, []*core.MeaningVectorArmKindForTest{arm}, nil, time.Now().Add(time.Hour), w.embedder.Identity(), nil)
		core.MeaningQueueSetVectorForTest(q, ctx, vector)
		first := 0
		var common []any
		for _, form := range []struct {
			name     string
			kind     core.MeaningItemKindForTest
			untested bool
		}{{"walk", core.MeaningWalkItemForTest, false}, {"untested walk", core.MeaningWalkItemForTest, true}, {"rows", core.MeaningItemKindForTest(6), false}} {
			item := core.NewMeaningItemForTest(core.MeaningItemFieldsForTest{Kind: form.kind, Arm: arm, Project: "VCOPA", Untested: form.untested})
			built := core.MeaningQueueStatementForTest(q, item)
			sql := core.MeaningItemStatementSqlForTest(&built)
			kind := ""
			for _, one := range []string{"comment", "document"} {
				if strings.Contains(sql, "/* meaning "+form.name+" "+one+" ") {
					kind = one
				}
			}
			if kind == "" {
				continue
			}
			arguments := core.MeaningQueueItemArgumentsForTest(q, built, item)
			own := map[int]string{}
			walkSettings := append([]string{}, settings...)
			if form.name == "rows" {
				for n := range 5 {
					own[first+n] = fmt.Sprintf("%%%d$L", 5+n)
				}
				walkSettings = append(walkSettings, "set local hnsw.ef_search = 400", "set local enable_sort = on")
			} else {
				first, common = len(arguments)-2, arguments
				own[first], own[first+1], own[first+2] = "%3$L", "%4$L", fmt.Sprint(arguments[first+1])
				walkSettings = append(walkSettings, "set local hnsw.ef_search = "+core.MeaningQueueWalkSearchForTest(q, arm), "set local enable_sort = off")
				signs[kind] = copyColumn.FindStringSubmatch(sql)[1]
			}
			own[9], own[11] = "%1$L", "%2$L"
			for n, argument := range common[:first-1] {
				text, _ := json.Marshal(argument)
				t.Logf("%s %s $%d: %T %.100s", kind, form.name, n+1, argument, text)
			}
			body := copyParameter.ReplaceAllStringFunc(strings.ReplaceAll(sql, "%", "%%"), func(found string) string {
				var n int
				fmt.Sscanf(found, "$%d", &n)
				if text, ok := own[n]; ok {
					return text
				}
				if n > len(arguments) {
					t.Fatalf("%s %s: no value for %s", kind, form.name, found)
				}
				return copyLiteral(t, arguments[n-1])
			})
			statements = append(statements, statement{kind, form.name, copyLiteral(t, walkSettings), body})
		}
	}
	if len(statements) != 6 {
		t.Fatalf("%d statements, want 6", len(statements))
	}
	for kind, column := range signs {
		var differ int
		if err := w.database.Pool.QueryRow(ctx, `select count(*) + case when count(*) filter (where true) >= 0 and not exists (select 1 from meaning_vectors where kind = $1 and `+column+` is not null) then 1000000 else 0 end from meaning_vectors where kind = $1 and `+column+` <> binary_quantize(subvector(embedding, 1, 1024))::bit(1024)`, kind+"_block").Scan(&differ); err != nil || differ != 0 {
			t.Fatalf("%s: %d signs differ from %s, %v", kind, differ, column, err)
		}
	}
	frame, err := os.ReadFile(os.Getenv("COPY_FRAME"))
	if err != nil {
		t.Fatal(err)
	}
	for _, form := range []struct {
		name string
		cut  int
	}{{"as-it-is", 1 << 30}, {"700-exact-rows", 700}} {
		var rows []string
		for _, one := range statements {
			if form.cut == 700 {
				if one.name == "walk" {
					continue
				}
				if one.name == "untested walk" {
					with := strings.Replace(one.body, " as meaning_distance", " as meaning_distance, encode(substring(bit_send(v."+signs[one.kind]+") from 5), 'base64') as meaning_signs", 1)
					if with == one.body {
						t.Fatal("no place for the signs")
					}
					one.body = with
				}
			}
			rows = append(rows, fmt.Sprintf("('%s', '%s', %s, $copysql$%s$copysql$)", one.kind, one.name, one.settings, one.body))
		}
		text := strings.NewReplacer("-- STATEMENTS", strings.Join(rows, ",\n"), "CUTROWS", fmt.Sprint(form.cut), "FORMNAME", form.name).Replace(string(frame))
		path := filepath.Join(t.TempDir(), form.name+".sql")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		output, err := exec.Command("psql", w.database.Pool.Config().ConnString(), "-X", "-q", "-v", "project=VCOPA", "-f", path).CombinedOutput()
		t.Logf("%s: %v\n%s", form.name, err, output)
		if err != nil {
			t.Fail()
		}
		output, err = exec.Command("psql", w.database.Pool.Config().ConnString(), "-X", "-q", "-v", "project=VMONE", "-f", path).CombinedOutput()
		t.Logf("GUARD %s on a project without pieces: %v\n%s", form.name, err, output)
		if err == nil {
			t.Errorf("%s runs to its end on a project without pieces", form.name)
		}
		encoded := base64.StdEncoding.EncodeToString([]byte(text))
		for len(encoded) > 0 {
			piece := encoded[:min(len(encoded), 3000)]
			fmt.Printf("COPYFILE %s %s\n", form.name, piece)
			encoded = encoded[len(piece):]
		}
	}
}
