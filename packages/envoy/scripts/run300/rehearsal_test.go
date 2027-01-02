//go:build testhooks

package main

import (
	"bytes"
	"context"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const rehearsalIssues = 5400

type rehearsalEmbedder struct{}

func (rehearsalEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		h := fnv.New64a()
		_, _ = h.Write([]byte(text))
		sum := h.Sum64()
		own, near := rand.New(rand.NewPCG(sum, 1)), rand.New(rand.NewPCG(sum%8, 2))
		out[i] = make([]float32, embed.Dimension)
		for j := range out[i] {
			out[i][j] = float32(own.NormFloat64()*0.03 + near.NormFloat64()*0.02)
		}
	}
	return out, nil
}
func (rehearsalEmbedder) Identity() string     { return "azure:model.rehearsal.example/made-up-model" }
func (rehearsalEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

func TestMain(m *testing.M) { os.Exit(testserver.RunTests(m)) }

func TestRehearsal(t *testing.T) {
	pack, out := os.Getenv("RUN300_PACK"), os.Getenv("RUN300_OUT")
	if pack == "" {
		t.Skip("RUN300_PACK names no folder")
	}
	ctx, began := t.Context(), time.Now()
	step := func(what string) { t.Logf("%s after %s", what, time.Since(began).Round(time.Second)) }
	database := storetest.Open(t)
	handler, deps, served, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database, Embedder: rehearsalEmbedder{}})
	words := []string{"ledger", "system", "valve", "branch", "harbour", "signal", "anchor", "review", "page", "account"}
	first := apitest.CreateInteractionIssue(t, handler, "HOME", "Meridian thread", "").Key
	if made := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "PERSONA", "name": "PERSONA"}, "alice"); made.Code != http.StatusCreated {
		t.Fatalf("make the second project: %d", made.Code)
	}
	var writers sync.WaitGroup
	for writer := range 8 {
		writers.Go(func() {
			for n := writer; n < rehearsalIssues; n += 8 {
				project := "HOME"
				if n%90 == 0 {
					project = "PERSONA"
				}
				apitest.CreateSearchIssue(t, handler, project, fmt.Sprintf("The %s of the %s %d", words[n%10], words[(n/10)%10], n), "")
			}
		})
	}
	writers.Wait()
	step("issues made")
	for n := range 48 {
		word, other := words[n%10], words[(n+3)%10]
		testserver.UploadIssueDocument(t, handler, first, fmt.Sprintf("chart-%d.md", n), fmt.Sprintf("# The %s %d\n\nA %s beside the %s of the survey %d.\n", word, n, word, other, n))
		apitest.CreateSearchAsk(t, handler, first, fmt.Sprintf("Does the %s need a %s %d?", word, other, n), "Yes", "No")
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+first+"/comments", map[string]any{"body": fmt.Sprintf("The %s needs a %s, note %d.", word, other, n)}, "alice")
	}
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, deps)
	apitest.ProcessAllPending(t, database, rehearsalEmbedder{})
	apitest.DrainSearchItems(t, ctx, database)
	stop()
	step("texts embedded")
	apitest.SeedExec(t, database, "many windows of each document, comment and question", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select e.kind, split_part(e.id, '#', 1) || '#w' || (1000 + n), 'made up', md5(e.id || n), md5(e.id || n), e.model,
		       (select array_agg(((random() - 0.5) * 0.1 + 0.03 * sin(d * (1 + (n + ascii(e.id)) % 8)))::real order by d) from generate_series(1, 1536) d where n > 0)::vector,
		       now(), e.covers, e.project_key
		  from (select distinct on (kind, split_part(id, '#', 1)) * from embeddings where kind in ('document_block', 'comment_block', 'ask_part') and embedding is not null order by kind, split_part(id, '#', 1), id) e
		 cross join generate_series(1, 260) n`)
	step("windows added")
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the partitions: %v", err)
	}
	apitest.FillMeaningVectors(t, ctx, database)
	apitest.SeedExec(t, database, "the fill done", `update meaning_vectors_fill set done = true, paused = false, backup_ref = 'test'`)
	if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatalf("build the graphs: %v", err)
	}
	apitest.SeedExec(t, database, "analyze", `analyze`)
	searchkit.NewMeaningVectorResidency().Prewarm(ctx, database, 10*time.Minute)
	step("graphs built and read")
	rows, err := database.Pool.Query(ctx, `select project_key || ' ' || kind || ' ' || count(*) from meaning_vectors group by project_key, kind order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	counts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	t.Logf("rows of meaning_vectors: %s (%v)", strings.Join(counts, ", "), err)

	config := database.Pool.Config().ConnConfig
	address := func(user, password string) string {
		where := url.URL{Scheme: "postgres", User: url.UserPassword(user, password), Path: "/" + config.Database}
		query := url.Values{"sslmode": {"disable"}}
		if filepath.IsAbs(config.Host) {
			query.Set("host", config.Host)
			query.Set("port", fmt.Sprint(config.Port))
		} else {
			where.Host = fmt.Sprintf("%s:%d", config.Host, config.Port)
		}
		where.RawQuery = query.Encode()
		return where.String()
	}
	owner := address(config.User, config.Password)
	run := func(name string, database string, after time.Duration, then func(*exec.Cmd), args ...string) (int, string) {
		folder := filepath.Join(out, name)
		command := exec.Command(filepath.Join(pack, "run300"), append([]string{"--searches", filepath.Join(pack, "searches.jsonl"), "--out", folder, "--work", t.TempDir()}, args...)...)
		command.Env = []string{"PATH=" + os.Getenv("PATH"), "DATABASE_URL=" + database}
		var said bytes.Buffer
		command.Stdout, command.Stderr = &said, &said
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		if then != nil {
			time.AfterFunc(after, func() { then(command) })
		}
		_ = command.Wait()
		step(fmt.Sprintf("%s exit %d", name, command.ProcessState.ExitCode()))
		t.Logf("%s said:\n%s", name, said.String())
		return command.ProcessState.ExitCode(), said.String()
	}
	stopIt := func(command *exec.Cmd) { _ = command.Process.Signal(syscall.SIGTERM) }
	closeAll := func(*exec.Cmd) {
		apitest.SeedExec(t, database, "every connection of the server closed", `select pg_terminate_backend(pid) from pg_stat_activity where application_name like 'run300%' and application_name not like 'run300-watch%'`)
	}
	left := func(name string) {
		var n int
		if err := database.Pool.QueryRow(ctx, `select count(*) from search_records where client like 'run300/%'`).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s left %d rows in search_records: %v", name, n, err)
		}
	}
	server := "--server-bin=" + filepath.Join(pack, "envoy-dispatch")

	if os.Getenv("RUN300_MIGRATE") != "" {
		if code, _ := run("not_migrated", owner, 0, nil, server, "--limit=3"); code != exitServer {
			t.Errorf("a database without the release ended with %d", code)
		}
		migrate := exec.Command(filepath.Join(pack, "envoy-dispatch"), "migrate")
		migrate.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "DATABASE_URL=" + owner, "DISPATCH_NATS_DISABLED=1", "DISPATCH_SERVER_URL=http://127.0.0.1:1", "DISPATCH_AGENT_TOKEN=made-up", "DISPATCH_SIGNING_KEY=" + strings.Repeat("ab", 32)}
		said, err := migrate.CombinedOutput()
		t.Logf("migrate: %v\n%s", err, said[max(0, len(said)-3000):])
		if code, _ := run("migrated", owner, 0, nil, server, "--limit=12"); code != 0 {
			t.Errorf("a migrated database ended with %d", code)
		}
		left("migrated")
		return
	}

	if code, said := run("full", owner, 0, nil, server); code != 0 || !strings.Contains(said, "counted: 900 searches") {
		t.Errorf("the full run ended with %d", code)
	}
	left("full")
	if code, _ := run("stopped", owner, 100*time.Second, stopIt, server); code == 0 {
		t.Errorf("a stopped run ended with 0")
	}
	left("stopped")
	if code, said := run("short", owner, 110*time.Second, closeAll, server, "--most=75s"); code != 0 || !strings.Contains(said, "because --most allows") || !strings.Contains(said, "so it runs again") {
		t.Errorf("a run with a short time ended with %d", code)
	}
	left("short")
	if earlier := filepath.Join(pack, "envoy-dispatch-main"); exists(earlier) {
		if code, _ := run("earlier_server", owner, 0, nil, "--server-bin="+earlier, "--limit=3"); code != exitForms && code != exitServer {
			t.Errorf("a server from before the forms ended with %d", code)
		}
		left("earlier_server")
	}

	plain := "run300_plain"
	apitest.SeedExec(t, database, "a login that is no superuser", fmt.Sprintf(`drop role if exists %[1]s; create role %[1]s login password 'plain' in role %[2]s`, plain, pgx.Identifier{config.User}.Sanitize()))
	t.Cleanup(func() {
		_, _ = database.Pool.Exec(context.Background(), `revoke all on function pg_read_file(text) from `+plain)
		_, _ = database.Pool.Exec(context.Background(), `drop role `+plain)
	})
	may := func() error {
		conn, err := pgx.Connect(ctx, address(plain, "plain"))
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close(ctx) }()
		return conn.QueryRow(ctx, `select pg_read_file($1)`, stampFile).Scan(new(string))
	}
	t.Logf("pg_read_file without a grant: %v", may())
	if code, said := run("no_grant", address(plain, "plain"), 0, nil, server, "--limit=6"); code != 0 || !strings.Contains(said, "WARNING: no processor time of the database") {
		t.Errorf("the run without the grant ended with %d", code)
	}
	left("no_grant")
	apitest.SeedExec(t, database, "execute", `grant execute on function pg_read_file(text) to `+plain)
	t.Logf("pg_read_file with execute alone: %v", may())
	apitest.SeedExec(t, database, "both", `grant pg_read_server_files to `+plain)
	t.Logf("pg_read_file with execute and pg_read_server_files: %v", may())
	apitest.SeedExec(t, database, "role alone", `revoke execute on function pg_read_file(text) from `+plain)
	t.Logf("pg_read_file with pg_read_server_files alone: %v", may())

	apitest.SeedExec(t, database, "the fill not done", `update meaning_vectors_fill set done = false`)
	if code, _ := run("not_filled", owner, 0, nil, server); code != exitDatabase {
		t.Errorf("a database that is not filled ended with %d", code)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
