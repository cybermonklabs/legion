package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestARunWhoseServersDropTheCopysVectorsIsVoid(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	pgFile := credentialFileAt(t, "pg-url", database.Pool.Config().ConnString())
	count := func(step, phase string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		err := copyVectorsCommand(ctx, []string{"-pg-file", pgFile, "-step", step, "-phase", phase}, &out)
		return out.String(), err
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	add := func(id, model string) {
		t.Helper()
		exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, created_at)
			values ('issue', $1, 'words', 'h', 'h', $2, array_fill(0.1::real, array[1536])::vector, clock_timestamp(), clock_timestamp())`, id, model)
	}
	verdict := func(step string) measure {
		t.Helper()
		r, err := readCopyVectors(step)
		if err != nil {
			t.Fatal(err)
		}
		m := r.measure()
		if m.Gated || strings.Contains(m.Reason, "example") {
			t.Errorf("the line is %+v, want it ungated and naming no host", m)
		}
		return m
	}
	none := filepath.Join(t.TempDir(), "not-made-yet")
	if said, err := count(none, "before"); said != "" || err != nil {
		t.Fatalf("on a copy with no vector it said %q (%v), want nothing", said, err)
	}
	if m := verdict(none); m.State != measureUnmeasured {
		t.Errorf("a step with one count reads %+v, want it unmeasured", m)
	}

	const own = "azure:models.example.test/embed-v-4-0"
	add("EX-1", own)
	add("EX-2", own)
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash) values ('issue', 'EX-3', 'waiting', 'h')`)
	step := t.TempDir()
	said, err := count(step, "before")
	host, deployment, _ := strings.Cut(strings.TrimSpace(said), " ")
	if err != nil || host != "models.example.test" {
		t.Fatalf("it said %q (%v), want the vectors' host and deployment", said, err)
	}
	client, err := embed.NewAzure(embed.AzureConfig{Endpoint: "https://" + host, Deployment: deployment, TokensPerMinute: 1, APIKey: "k"})
	if err != nil || client.Identity() != own {
		t.Errorf("a server given %q has another identity than the copy's vectors (%v), so it would drop them", said, err)
	}
	after := func() measure {
		t.Helper()
		if _, err := count(step, "after"); err != nil {
			t.Fatal(err)
		}
		return verdict(step)
	}
	add("EX-4", own)
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, created_at) values ('issue', 'EX-5', 'new words', 'h', clock_timestamp())`)
	exec(`update embeddings set text_snapshot = 'edited', content_hash = 'h2', pending_since = clock_timestamp() where id in ('EX-1', 'EX-3')`)
	if m := after(); m.State != measurePass || m.Value == nil || *m.Value != 0 {
		t.Errorf("after the replay's own writes the line is %+v (%v), want none dropped", m, shown(m.Value))
	}
	reused := t.TempDir()
	if again, err := count(reused, "before"); err != nil || again != said {
		t.Errorf("a second run on the same copy is told %q (%v), want the first run's %q", again, err, said)
	}
	if _, err := count(reused, "after"); err != nil {
		t.Fatal(err)
	}
	if m := verdict(reused); m.State != measurePass {
		t.Errorf("a second run on the same copy reads %+v, want no vector dropped", m)
	}
	exec(`update embeddings set embedding = null, model = null, embedded_hash = null, embedded_at = null where id = 'EX-1'`)
	if m := after(); m.State != measureFail || m.Value == nil || *m.Value != 1 {
		t.Errorf("after the server dropped a vector the line is %+v (%v), want one", m, shown(m.Value))
	}
	exec(`update embeddings set embedding = (select embedding from embeddings where id = 'EX-2'), model = 'azure:other.example.test/embed-v-4-0', embedded_hash = content_hash where id = 'EX-1'`)
	if m := after(); m.State != measureFail || m.Value == nil || *m.Value != 1 {
		t.Errorf("after it embedded that row again under its own identity the line is %+v (%v), want one", m, shown(m.Value))
	}
	refused := func(want ...string) {
		t.Helper()
		said, err := count(t.TempDir(), "before")
		if err == nil || said != "" || strings.Contains(err.Error(), "example") || strings.Contains(err.Error(), "bedrock-model") {
			t.Errorf("the copy was told %q (%v), want it refused with no embedder named", said, err)
			return
		}
		for _, w := range want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("the refusal is %q, want it to give %q", err, w)
			}
		}
	}
	refused("2 identities", "2 of "+identityHash(own), "1 of "+identityHash("azure:other.example.test/embed-v-4-0"))
	exec(`update embeddings set model = 'bedrock-model' where embedding is not null`)
	refused("3 of "+identityHash("bedrock-model"), "no azure:HOST/DEPLOYMENT")
}

func TestAServerThatWouldDropTheCopysVectorsIsRefusedBeforeItStarts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	pgFile := credentialFileAt(t, "pg-url", database.Pool.Config().ConnString())
	const own, moved = "azure:models.example.test/embed-v-4-0", "azure:other.example.test/embed-v-4-0"
	add := func(model string, rows int) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
			select 'comment_block', $1 || n, 'words', 'h', 'h', $1, array_fill(0.1::real, array[1536])::vector, now() from generate_series(1, $2::int) n`, model, rows); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(args ...string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		err := copyVectorsCommand(ctx, append([]string{"-pg-file", pgFile, "-phase", "serve"}, args...), &out)
		return out.String(), err
	}
	server := func(place, endpoint, deployment string) []string {
		return []string{"-embedder", place, "-endpoint", endpoint, "-deployment", deployment}
	}
	add(own, 3)
	if _, err := database.Pool.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment_block', 'waits', 'words', 'h')`); err != nil {
		t.Fatal(err)
	}
	if said, err := ask(server("azure", "https://Models.example.test/", "embed-v-4-0")...); err != nil || !strings.Contains(said, `3 vectors is of this server's embedder, "embed-v-4-0" (identity `+identityHash(own)+")") {
		t.Errorf("the server of the vectors' own embedder is told %q (%v), want it let through", said, err)
	}
	for _, c := range []struct {
		name string
		args []string
		want []string
	}{
		{"another deployment", server("azure", "https://models.example.test", "other"), []string{`"other" (identity ` + identityHash("azure:models.example.test/other") + ")", `3 of "embed-v-4-0" (identity ` + identityHash(own) + ")"}},
		{"another host", server("azure", "https://other.example.test", "embed-v-4-0"), []string{identityHash(moved), identityHash(own)}},
		{"no embedder", server("", "https://models.example.test", "embed-v-4-0"), []string{`DISPATCH_EMBEDDER is ""`}},
		{"another place", server("bedrock", "https://models.example.test", "embed-v-4-0"), []string{`DISPATCH_EMBEDDER is "bedrock"`}},
		{"no deployment", server("azure", "https://models.example.test", ""), []string{"deployment name"}},
		{"a step", append(server("azure", "https://models.example.test", "embed-v-4-0"), "-step", t.TempDir()), []string{"-phase serve"}},
	} {
		said, err := ask(c.args...)
		if err == nil || said != "" {
			t.Errorf("%s: it said %q, want the server refused", c.name, said)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) || strings.Contains(err.Error(), "example") {
				t.Errorf("%s: the refusal is %q, want it to give %q and no host", c.name, err, w)
			}
		}
	}
	add(moved, 1)
	if said, err := ask(server("azure", "https://models.example.test", "embed-v-4-0")...); err == nil || said != "" || !strings.Contains(err.Error(), "1 of") || !strings.Contains(err.Error(), identityHash(moved)) {
		t.Errorf("on a copy with one vector of another host it said %q (%v), want the server refused with that one named", said, err)
	}
}

type namedEmbedder struct {
	embed.Embedder
	identity string
}

func (n namedEmbedder) Identity() string { return n.identity }

type unansweredEmbedder struct{ embed.Embedder }

func (unansweredEmbedder) Embed(context.Context, []string, embed.InputType) ([][]float32, error) {
	return nil, errors.New("no credential")
}

func TestTheServersQueueDropsTheVectorsOfAnotherHostAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	pgFile := credentialFileAt(t, "pg-url", database.Pool.Config().ConnString())
	if _, err := database.Pool.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
		select 'comment_block', 'EX-' || n, 'words', 'h', 'h', 'azure:models.example.test/embed-v-4-0', array_fill(0.1::real, array[1536])::vector, now() from generate_series(1, 3) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, pending_since)
		select 'comment_block', 'EX-4', 'edited before the run', 'h2', 'h', model, embedding, embedded_at, now() - interval '1 hour' from embeddings where id = 'EX-1'
		union all select 'comment_block', 'EX-5', 'waiting before the run', 'h', null, null, null, null, now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into embedding_queue (kind, id, text_snapshot, content_hash, pending_since)
		select kind, id, text_snapshot, content_hash, pending_since from embeddings where embedded_hash is distinct from content_hash`); err != nil {
		t.Fatal(err)
	}
	step := t.TempDir()
	count := func(phase string) string {
		t.Helper()
		var out bytes.Buffer
		if err := copyVectorsCommand(ctx, []string{"-pg-file", pgFile, "-step", step, "-phase", phase}, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	host, deployment, _ := strings.Cut(strings.TrimSpace(count("before")), " ")
	identityAt := func(host string) string {
		t.Helper()
		client, err := embed.NewAzure(embed.AzureConfig{Endpoint: "https://" + host, Deployment: deployment, TokensPerMinute: 1000000, APIKey: "k"})
		if err != nil {
			t.Fatal(err)
		}
		return client.Identity()
	}
	deps := heldEmbeddingQueue(t, database, nil)
	for _, c := range []struct {
		what     string
		embedder embed.Embedder
		embeds   bool
		state    measureState
		want     float64
	}{
		{"a server given no embedder, whose calls no credential signs", namedEmbedder{unansweredEmbedder{embed.NewDev()}, embed.BedrockModel}, true, measurePass, 0},
		{"a server given the vectors' own host", namedEmbedder{embed.NewDev(), identityAt(host)}, false, measurePass, 0},
		{"a server given the stand-in's own name", namedEmbedder{embed.NewDev(), identityAt("stub-embed.loadtest.svc")}, false, measureFail, 4},
		{"that server once it embedded every waiting row", namedEmbedder{embed.NewDev(), identityAt("stub-embed.loadtest.svc")}, true, measureFail, 5},
	} {
		deps.Embedder = c.embedder
		if err := embedqueue.Cover(ctx, deps); err != nil {
			t.Fatal(err)
		}
		if c.embeds {
			if _, err := database.Pool.Exec(ctx, `update embedding_queue set next_attempt_at = now()`); err != nil {
				t.Fatal(err)
			}
			if _, _, _, _, err := embedqueue.ProcessBatch(ctx, deps); err != nil {
				t.Fatal(err)
			}
		}
		count("after")
		r, err := readCopyVectors(step)
		if err != nil {
			t.Fatal(err)
		}
		if m := r.measure(); m.State != c.state || m.Value == nil || *m.Value != c.want {
			t.Errorf("after a pass of %s the line is %+v (%v), want %s at %g", c.what, m, shown(m.Value), c.state, c.want)
		}
	}
}
