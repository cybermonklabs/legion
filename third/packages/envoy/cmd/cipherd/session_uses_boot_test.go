package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestStoredEffectiveOnRequiresDispatchAddressBeforeServing(t *testing.T) {
	t.Parallel()
	st, err := store.Open(t.Context(), storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	uses := oauthstore.New(st.Pool)
	for _, state := range []struct {
		sql     string
		refused bool
	}{{"null", false}, {"false", false}, {"true", true}} {
		if _, err := st.Pool.Exec(t.Context(), `update oauth_token_facts_delivery set effective_on=`+state.sql); err != nil {
			t.Fatal(err)
		}
		err := sessionUsesStartup(t.Context(), uses, "")
		if (err != nil) != state.refused {
			t.Fatalf("stored %s missing address error=%v", state.sql, err)
		}
		if err != nil && !strings.Contains(err.Error(), "BROKER_PROJECT_ACCESS_URL") {
			t.Fatalf("startup error names wrong setting: %v", err)
		}
		if err := sessionUsesStartup(t.Context(), uses, "https://dispatch.example"); err != nil {
			t.Fatalf("configured address: %v", err)
		}
	}
}

func TestUnreadableStoredEffectiveStateDoesNotStartWithoutAddress(t *testing.T) {
	t.Parallel()
	st, err := store.Open(t.Context(), storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Pool.Exec(t.Context(), `alter table oauth_token_facts_delivery rename to unavailable_delivery`); err != nil {
		t.Fatal(err)
	}
	if err := sessionUsesStartup(t.Context(), oauthstore.New(st.Pool), ""); err == nil {
		t.Fatal("unreadable stored effective state was treated as OFF")
	}
}

func TestBrokerBinaryRefusesStoredOnWithoutDispatchAddressBeforeListening(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	st, err := store.Open(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Pool.Exec(t.Context(), `update oauth_token_facts_delivery set effective_on=true`); err != nil {
		t.Fatal(err)
	}
	memorySecrets := writeTempFile(t, "memory-secrets.json", []byte(`{"secrets":[]}`))
	out := runRefusedBroker(t, buildBroker(t), append(airlockEnv(t),
		"BROKER_DATABASE_URL="+databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE="+memorySecrets,
		"BROKER_PROJECT_ACCESS_URL=",
		"BROKER_PROJECT_ACCESS_TOKEN_FILE=",
	)...)
	if !strings.Contains(out, "BROKER_PROJECT_ACCESS_URL is required") {
		t.Fatalf("broker did not name its missing Dispatch address before serving:\n%s", out)
	}
}
