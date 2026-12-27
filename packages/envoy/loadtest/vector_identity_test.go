package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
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
	exec(`update embeddings set text_snapshot = 'edited', content_hash = 'h2' where id = 'EX-1'`)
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
	if _, err := count(t.TempDir(), "before"); err == nil || !strings.Contains(err.Error(), "2 identities") || strings.Contains(err.Error(), "example") {
		t.Errorf("a copy of two identities ended with %v, want it refused with no host named", err)
	}
}
