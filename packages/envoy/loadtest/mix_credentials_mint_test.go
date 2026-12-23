package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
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

// TestTheMintedCredentialsAreTheBrokersEncoding: each introspection the mint writes decodes as the
// broker's answer (oauthwire.Introspection) and encodes back to the same object, under the broker's
// own names for its client, project scopes, Legion daemon sessions and scopes, and the personal
// token holds the broker's scopes.
func TestTheMintedCredentialsAreTheBrokersEncoding(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `insert into people(email) values ('loadgen@example.test')`); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "credentials")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := copyRecord{ProjectSpans: []copyProjectSpan{{Project: "MINT", Issues: 1}}}
	if err := mintMixCredentials(ctx, newStoreTestCopyTarget(t, database), rec, out, time.Hour); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	written := map[string]map[string]any{}
	if err := json.Unmarshal(read("introspections.json"), &written); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]oauthwire.Introspection
	if err := json.Unmarshal(read("introspections.json"), &decoded); err != nil {
		t.Fatal(err)
	}
	var daemons map[string]string
	if err := json.Unmarshal(read("daemon-broker-tokens.json"), &daemons); err != nil {
		t.Fatal(err)
	}
	broker := strings.TrimSpace(string(read("broker-token")))
	if len(decoded) != 2 || daemons["MINT"] == "" {
		t.Fatalf("the mint wrote %d introspections and daemon tokens %v; want the broker token's and MINT's daemon's", len(decoded), daemons)
	}
	for token, answer := range decoded {
		again, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		var reencoded map[string]any
		if err := json.Unmarshal(again, &reencoded); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(reencoded, written[token]) {
			t.Errorf("an introspection the mint wrote is not the broker's encoding:\n wrote   %v\n broker's %v", written[token], reencoded)
		}
		if !answer.Active || answer.Person != "loadgen@example.test" || answer.ClientID != oauthwire.ExchangeClientID || answer.Thumbprint == "" ||
			answer.ExpiresAt <= time.Now().Unix() {
			t.Errorf("introspection %+v is not an active, bound token of the copy's person from the broker's exchange client", answer)
		}
	}
	if got := decoded[broker]; got.ProjectScope != oauthwire.ProjectScopePerson || got.Session == "" {
		t.Errorf("the broker token's introspection is %+v; want a session with project scope %q", got, oauthwire.ProjectScopePerson)
	}
	if got := decoded[daemons["MINT"]]; got.Session != oauthwire.LegionDaemonSessionPrefix+"MINT" || got.ProjectScope != oauthwire.ProjectScopeNamed ||
		!slices.Equal(got.Projects, []string{"MINT"}) || got.Scope != oauthwire.ScopeLegionStatus {
		t.Errorf("MINT's daemon token's introspection is %+v; want MINT's Legion daemon session, named to MINT, with scope %q", got, oauthwire.ScopeLegionStatus)
	}
	var scopes []string
	if err := database.Pool.QueryRow(ctx, `select scopes from agent_tokens where name = 'loadgen replay'`).Scan(&scopes); err != nil {
		t.Fatal(err)
	}
	if want := []string{oauthwire.ScopePerson, oauthwire.ScopeApprove, oauthwire.ScopeP0, oauthwire.ScopeSettings, oauthwire.ScopeIssueCreate}; !slices.Equal(scopes, want) {
		t.Errorf("the personal replay token holds scopes %v; want each of oauthwire's person scopes, %v", scopes, want)
	}
}
