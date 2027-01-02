//go:build testhooks

package search_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
)

func copyWords(t *testing.T) string {
	t.Helper()
	words, err := os.ReadFile(os.Getenv("COPY_WORDS"))
	if err != nil {
		t.Skip("COPY_WORDS names no list of words")
	}
	return string(words)
}

// readingLogin is the address of the database for a login that reads every table and writes none.
func readingLogin(t *testing.T, config *pgxpool.Config, run func(what, statement string, arguments ...any)) string {
	t.Helper()
	to := config.ConnConfig
	name := "copyreader" + to.Database[len(to.Database)-16:]
	run("a reading login", "create role "+name+" login password 'copyreader' connection limit 40 in role pg_read_all_data")
	run("its sessions only read", "alter role "+name+" set default_transaction_read_only = on")
	t.Cleanup(func() { run("drop the reading login", "drop role "+name) })
	return fmt.Sprintf("postgres://%s:copyreader@%s:%d/%s", name, to.Host, to.Port, to.Database)
}

// copyWorld holds one project whose documents' and comments' graphs are built and recorded nowhere as read.
func copyWorld(t *testing.T, project string) string {
	t.Helper()
	w := newVectorArmWorld(t, project)
	apitest.SeedExec(t, w.database, "windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers, project_key)
		select e.kind, e.id || '~' || g, e.text_snapshot, e.content_hash, e.embedded_hash,
		       (select array_agg(case when u.n % 7 = g % 7 then sin(g * u.n)::real else u.x end order by u.n) from unnest(e.embedding::real[]) with ordinality u(x, n))::vector,
		       e.model, now(), e.covers, e.project_key
		  from embeddings e cross join generate_series(2, 4000) g
		 where (e.kind = 'comment_block' and split_part(e.id, '#', 1) = 'comment/' || $1 or e.kind = 'document_block' and split_part(e.id, '#', 1) = $2) and e.embedding is not null`,
		w.comment, w.document)
	graphs(t, w.database)
	apitest.SeedExec(t, w.database, "no graph recorded", `truncate meaning_vectors_residency, meaning_vectors_residency_epochs`)
	apitest.SeedExec(t, w.database, "statistics", `analyze meaning_vectors`)
	return readingLogin(t, w.database.Pool.Config(), func(what, statement string, arguments ...any) {
		apitest.SeedExec(t, w.database, what, statement, arguments...)
	})
}

func checkCopyLines(t *testing.T, lines []byte, want int) {
	t.Helper()
	compared, walked := 0, false
	for line := range bytes.Lines(lines) {
		var row struct {
			Equal *bool          `json:"equal"`
			Items map[string]int `json:"items"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		walked = walked || row.Items["untested_walk_document"] > 0
		if row.Equal != nil {
			compared++
			if !*row.Equal {
				t.Errorf("the forms differ: %s", line)
			}
		}
	}
	if compared != want || !walked {
		t.Errorf("compared %d searches, want %d; a search walked a document graph untested: %t", compared, want, walked)
	}
}

func TestTheCopyReaderOnMadeUpRows(t *testing.T) {
	t.Parallel()
	const project = "VCPY"
	words := copyWords(t)
	address := copyWorld(t, project)
	var out bytes.Buffer
	reader, err := searchkit.OpenCopyReader(t.Context(), address, searchkit.NewCopyOutput(words, &out))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close(t.Context())
	searches := []searchkit.CopySearch{{ID: "a", Vector: apitest.QueryVector()}, {ID: "b", Project: project, Vector: apitest.QueryVector()},
		{ID: "c", Vector: apitest.AngledVector(0.9, 7)}, {ID: "d", Project: project, Vector: apitest.AngledVector(0.9, 7)}}
	if err := reader.Walks(t.Context(), searches[2:3], time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := reader.Read(t.Context(), searches, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	t.Logf("the lines:\n%s", out.String())
	checkCopyLines(t, out.Bytes(), 4)
}

// TestTheCopyFolder runs the visit's only command of the folder COPY_FOLDER on made-up rows.
func TestTheCopyFolder(t *testing.T) {
	folder := os.Getenv("COPY_FOLDER")
	if folder == "" {
		t.Skip("COPY_FOLDER is not set")
	}
	const project = "VCPF"
	address := copyWorld(t, project)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "walks7284-in"), 0o755); err != nil {
		t.Fatal(err)
	}
	var vectors, arguments bytes.Buffer
	source := rand.New(rand.NewPCG(1, 2))
	for n := range 14 {
		vector := make([]float32, 1536)
		for index := range vector {
			vector[index] = float32(source.NormFloat64())
		}
		one := ""
		if n%2 == 1 {
			one = project
		}
		_ = json.NewEncoder(&vectors).Encode(map[string]any{"id": fmt.Sprint("s", n), "vector": vector})
		_ = json.NewEncoder(&arguments).Encode(map[string]any{"id": fmt.Sprint("s", n), "project": one})
	}
	for name, text := range map[string][]byte{"vectors.jsonl": vectors.Bytes(), "args.jsonl": arguments.Bytes()} {
		if err := os.WriteFile(filepath.Join(root, "walks7284-in", name), text, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	visit := func(address string) (numbers, failures []byte) {
		command := exec.Command("bash", filepath.Join(folder, "run.sh"))
		command.Env = append(os.Environ(), "DATABASE_URL="+address, "COPY_ROOT="+root)
		said, err := command.CombinedOutput()
		numbers, _ = os.ReadFile(filepath.Join(root, "results/walks7284/numbers.jsonl"))
		failures, _ = os.ReadFile(filepath.Join(root, "results/walks7284/failures.jsonl"))
		t.Logf("the visit ended %v, said %q, failures %q", err, said, failures)
		if err := os.RemoveAll(filepath.Join(root, "results")); err != nil {
			t.Fatal(err)
		}
		return numbers, failures
	}
	numbers, failures := visit(address)
	t.Logf("the numbers:\n%s", numbers)
	checkCopyLines(t, numbers, 24)
	if len(failures) > 0 || bytes.Contains(numbers, []byte(project)) {
		t.Errorf("the visit failed or names the project: %q", failures)
	}
	if _, failures = visit(address + "_absent"); !bytes.Contains(failures, []byte(`"stage":"connect"`)) && !bytes.Contains(failures, []byte(`"stage":"model"`)) {
		t.Errorf("a visit without its database failed with %q, want the stage connect or model", failures)
	}
}

// TestTheCopyReaderAtSize measures the two forms over nine projects of made-up rows; COPY_WINDOWS gives the
// windows of each project and kind, and COPY_OUT the file of the lines.
func TestTheCopyReaderAtSize(t *testing.T) {
	windows, err := strconv.Atoi(os.Getenv("COPY_WINDOWS"))
	if err != nil {
		t.Skip("COPY_WINDOWS is not set")
	}
	const each = 5
	words := copyWords(t)
	w := newVectorArmWorld(t, "VMONE")
	started := time.Now()
	step := func(what, statement string, arguments ...any) {
		t.Helper()
		apitest.SeedExec(t, w.database, what, statement, arguments...)
		t.Logf("%s after %v", what, time.Since(started))
	}
	step("projects", `insert into projects (key, name, default_assignee) select 'VMORE' || chr(64 + n), 'More', 'alice' from generate_series(1, 8) n`)
	step("issues", `insert into issues (key, project_key, number, title, status, created_by, rank)
		select key || '-1', key, 1, 'Issue', 'todo', '{"kind":"user","id":"alice"}', 'U' from projects where key like 'VMORE%'`)
	step("comments", `insert into comments (issue_key, author, body) select min(i.key), '{"kind":"user","id":"alice"}', 'note ' || n
		from issues i cross join generate_series(1, $1::int) n group by i.project_key, n`, windows/each)
	step("documents", `insert into artifacts (project_key, slug, name, kind, created_by) select p.key, 'sheet-' || n, 'sheet-' || n || '.md', 'doc', '{"kind":"user","id":"alice"}'
		from projects p cross join generate_series(1, $1::int) n`, windows/each)
	step("documents' search rows", `insert into document_search (artifact_id, number, created_at, search) select id, 1, now(), '' from artifacts where slug like 'sheet-%' on conflict do nothing`)
	step("base vectors", `create table zz_base as select n, (select array_agg((random() - 0.5)::real + 0 * n order by i) from generate_series(1, 1536) i)::vector(1536) as v from generate_series(0, 2999) n`)
	step("base key", `alter table zz_base add primary key (n)`)
	step("windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers, project_key)
		select o.kind, o.id || '#w' || g, 'window', 'h', 'h', (subvector(a.v, 1, 768)::vector || subvector(b.v, 769, 768)::vector)::vector(1536), $1, now(), '{}', o.project_key
		  from (select 'comment_block' as kind, 'comment/' || c.id as id, i.project_key, row_number() over (order by c.id) as n from comments c join issues i on i.key = c.issue_key where c.body like 'note %'
		        union all select 'document_block', a.id::text, a.project_key, row_number() over (order by a.id) from artifacts a where a.slug like 'sheet-%') o
		 cross join generate_series(1, $2::int) g
		 join zz_base a on a.n = (o.n * 7 + g * 1013) % 3000 join zz_base b on b.n = (o.n * 11 + g * 517 + o.n / 3000) % 3000`, w.embedder.Identity(), each)
	graphs(t, w.database)
	t.Logf("graphs after %v", time.Since(started))
	step("statistics", `analyze`)
	searchkit.NewMeaningVectorResidency().Prewarm(t.Context(), w.database, time.Minute)
	out, err := os.Create(os.Getenv("COPY_OUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	reader, err := searchkit.OpenCopyReader(t.Context(), readingLogin(t, w.database.Pool.Config(), step), searchkit.NewCopyOutput(words, out))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close(t.Context())
	var searches []searchkit.CopySearch
	source := rand.New(rand.NewPCG(7302, 7284))
	for n := range 26 {
		search := searchkit.CopySearch{Vector: make([]float32, 1536)}
		for index := range search.Vector {
			search.Vector[index] = float32(source.NormFloat64())
		}
		if n%2 == 1 {
			search.Project = "VMOREA"
		}
		searches = append(searches, search)
	}
	if err := reader.Walks(t.Context(), searches[:4], time.Now().Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := reader.Read(t.Context(), searches, time.Now().Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	t.Logf("read after %v", time.Since(started))
}
