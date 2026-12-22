package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type refusingMixCredentialTarget struct{ copyTarget }

func (refusingMixCredentialTarget) guard(context.Context, copyTargetProbe) (copyTargetInfo, error) {
	return copyTargetInfo{}, fmt.Errorf("credential target refused")
}

func TestReplayCredentialMintGuardsBeforeWritingAndKeepsFilesPrivate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into people(email) values ('loadgen@example.test')`); err != nil {
		t.Fatal(err)
	}
	target := newStoreTestCopyTarget(t, database)
	rec := copyRecord{ProjectSpans: []copyProjectSpan{{Project: "MINT", Issues: 1}}}
	parent := t.TempDir()
	out := filepath.Join(parent, "credentials")
	if err := mintMixCredentials(ctx, refusingMixCredentialTarget{target}, rec, out, time.Hour); err == nil || !strings.Contains(err.Error(), "credential target refused") {
		t.Fatalf("a refused target was used: %v", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("the refused mint touched its output directory: %v", err)
	}
	count := func() int {
		t.Helper()
		var n int
		if err := database.Pool.QueryRow(ctx, `select count(*) from agent_tokens`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(); n != 0 {
		t.Fatalf("the refused mint stored %d tokens", n)
	}
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := mintMixCredentials(ctx, target, rec, out, time.Hour); err == nil || !strings.Contains(err.Error(), "mode 700") {
		t.Fatalf("a public output directory was accepted: %v", err)
	}
	if n := count(); n != 0 {
		t.Fatalf("the refused output mode stored %d tokens", n)
	}
	if err := os.Chmod(out, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := mintMixCredentials(ctx, target, rec, out, time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"personal-token", "broker-token", "broker-key.pem", "daemon-broker-tokens.json", "introspections.json"} {
		info, err := os.Stat(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %o, want 600", name, info.Mode().Perm())
		}
	}
	if n := count(); n != 1 {
		t.Errorf("the successful mint stored %d personal tokens, want 1", n)
	}
	if err := runMixCredentialsCommand([]string{"-pg", "postgres://secret@invalid/dispatch"}); err == nil || !strings.Contains(err.Error(), "flag provided but not defined") {
		t.Errorf("a database credential argument was not refused: %v", err)
	}
}
