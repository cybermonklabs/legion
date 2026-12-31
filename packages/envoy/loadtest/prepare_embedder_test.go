package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func startDumpDispatch(t *testing.T, databaseURL string, embedder ...string) *cmdtest.Process {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Target: "../cmd/dispatch"})
	home := t.TempDir()
	port := cmdtest.HoldPort(t)
	server := exec.Command(binary)
	server.Dir = home
	server.Env = append([]string{
		"HOME=" + home, "TMPDIR=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + databaseURL, "DISPATCH_AGENT_TOKEN=" + rand.Text(),
		"DISPATCH_IDENTITY=header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1", "DISPATCH_PORT=" + strconv.Itoa(port.Port), "DISPATCH_WEB_DIST=" + home,
		"DISPATCH_NATS_DISABLED=1",
	}, embedder...)
	port.Pass(server, "DISPATCH_LISTEN_FD")
	process := cmdtest.Start(t, "envoy-dispatch", server)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("envoy-dispatch's output:\n%s", process.Output.String())
		}
	})
	testwait.Until(t, "envoy-dispatch to answer /healthz", func() (string, bool) {
		select {
		case <-process.Exited:
			t.Fatal("envoy-dispatch exited before it served")
		default:
		}
		response, err := http.Get("http://" + port.Addr + "/healthz")
		if err != nil {
			return err.Error(), false
		}
		_ = response.Body.Close()
		return response.Status, response.StatusCode == http.StatusOK
	})
	return process
}

// TestADumpsServerReadsItsGraphsAndKeepsEachVector serves a small copy of a dump as cluster.sh prepare does: a Dispatch
// built from this tree starts with the stand-in embedder once copy-vectors -phase serve has held its settings to the
// copy's vectors. The dump is what another such Dispatch left: each text's vector under one identity, and, as after a
// restore, no graph recorded as read. A server named another deployment is refused before it starts. The one that is
// let through records the copy's meaning graphs as read, which prepare waits for, and gives a vector to the text that
// waited for one; the rows stay as many as they were, and each vector is the one that the dump held, untouched.
func TestADumpsServerReadsItsGraphsAndKeepsEachVector(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "DMP", 2)
	certificate := filepath.Join(t.TempDir(), "stub-embed.pem")
	endpoint, _, _ := serveStubEmbed(t, stubEmbedOptions{key: "stub-key", certOut: certificate})
	const made, other = "embed-v-4-0", "embed-v-9"
	identity := embedIdentityPrefix + strings.TrimPrefix(endpoint, "https://") + "/" + made
	databaseURL := database.Pool.Config().ConnString()
	start := func(deployment string) *cmdtest.Process {
		t.Helper()
		return startDumpDispatch(t, databaseURL, "DISPATCH_EMBEDDER=azure", "DISPATCH_AZURE_EMBED_ENDPOINT="+endpoint, "DISPATCH_AZURE_EMBED_DEPLOYMENT="+deployment,
			"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=1000000", "DISPATCH_AZURE_EMBED_KEY=stub-key", "SSL_CERT_FILE="+certificate)
	}
	maker := start(made)
	testwait.Until(t, "the source's server to give each text its vector", func() (said string, whole bool) {
		if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(format('%s: %s of %s', kind, held, n), ', ' order by kind), 'none'), count(*) = 3 and bool_and(held = n and n >= 2)
			from (select kind, count(*) n, count(*) filter (where embedded_hash = content_hash and model = $1) held from embeddings group by kind) k`, identity).Scan(&said, &whole); err != nil {
			t.Fatal(err)
		}
		return said, whole
	})
	maker.Terminate(t)
	maker.WaitExit(t, "SIGTERM")
	if _, err := database.Pool.Exec(ctx, `update embeddings set embedded_at = now() - interval '1 day', embedding = $1::vector`, copyTestVector(1)); err != nil {
		t.Fatal(err)
	}
	var waiting string
	if err := database.Pool.QueryRow(ctx, `update embeddings set embedded_hash = null, model = null, embedded_at = null, embedding = null
		where (kind, id) = (select kind, id from embeddings where kind = 'comment_block' order by id limit 1) returning id`).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
		select kind, id, text_snapshot, content_hash, covers, project_key from embeddings where kind = 'comment_block' and id = $1`, waiting); err != nil {
		t.Fatal(err)
	}
	if err := buildCopyMeaningGraphs(ctx, database); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `truncate meaning_vectors_residency`); err != nil {
		t.Fatal(err)
	}
	dumped := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select concat_ws(' ', kind, id, coalesce(model, 'dropped'), embedded_hash = content_hash, embedded_at, md5(embedding::text))
			from embeddings where (kind, id) <> ('comment_block', $1) order by kind, id`, waiting)
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	residency := func() (state string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, imageResidencySQL).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := dumped()
	if state := residency(); len(before) < 4 || !strings.HasPrefix(state, "pending:") {
		t.Fatalf("the copy holds %d vectors and its graphs are %q, so the test proves nothing", len(before), state)
	}
	pgFile := credentialFileAt(t, "pg-url", databaseURL)
	serve := func(deployment string) error {
		t.Helper()
		var kept bytes.Buffer
		if err := copyVectorsCommand(ctx, []string{"-pg-file", pgFile, "-phase", "serve", "-embedder", "azure", "-endpoint", endpoint, "-deployment", deployment}, &kept); err != nil {
			return err
		}
		if want := "each of the copy's " + strconv.Itoa(len(before)) + " vectors"; !strings.Contains(kept.String(), want) {
			t.Errorf("the check says %q, want %q", kept.String(), want)
		}
		start(deployment).WaitForOutput(t, "dispatch embedqueue: coverage pass")
		return nil
	}
	err := serve(other)
	if err == nil || !strings.Contains(err.Error(), other) || !strings.Contains(err.Error(), made) || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("a server of another deployment is told %v, want it refused with both deployments and no host named", err)
	}
	if after := dumped(); !slices.Equal(after, before) {
		t.Fatalf("a server of another deployment left the dump's vectors as\n%s\nwant\n%s", strings.Join(after, "\n"), strings.Join(before, "\n"))
	}
	if err := serve(made); err != nil {
		t.Fatalf("the server of the dump's own embedder was refused: %v", err)
	}
	testwait.Until(t, "the server to read the copy's meaning graphs", func() (string, bool) {
		state := residency()
		return state, state == "ready"
	})
	testwait.Until(t, "the text that waited to get its vector", func() (string, bool) {
		var model string
		if err := database.Pool.QueryRow(ctx, `select coalesce(model, 'none') from embeddings where kind = 'comment_block' and id = $1`, waiting).Scan(&model); err != nil {
			t.Fatal(err)
		}
		return model, model == identity
	})
	if after := dumped(); !slices.Equal(after, before) {
		t.Errorf("the prepare's server left the dump's vectors as\n%s\nwant\n%s", strings.Join(after, "\n"), strings.Join(before, "\n"))
	}
}
