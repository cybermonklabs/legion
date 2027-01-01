package github

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

var testSigningKey = auth.SingleSigningKey("signing-key")

func signingKeys(t *testing.T, setting string) auth.SigningKeys {
	t.Helper()
	keys, err := auth.ParseSigningKeys(setting)
	if err != nil {
		t.Fatalf("ParseSigningKeys(%q): %v", setting, err)
	}
	return keys
}

func exec(t *testing.T, database *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func captureLogs(t *testing.T) *logtest.Buffer {
	t.Helper()
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	return &logs
}

func linkedReader(t *testing.T, database *store.Store) (*Connections, Reader) {
	t.Helper()
	key := ReaderKey{Issuer: "https://issuer.example", Subject: "alice", GitHubUserID: 10, ConnectionGeneration: 2, TokenGeneration: 3}
	connections := NewConnections(database.Pool, testSigningKey)
	owner := connectionOwner(key)
	access := connections.seal.seal(owner, accessTokenKind, "throwaway_access")
	refresh := connections.seal.seal(owner, refreshTokenKind, "throwaway_refresh")
	exec(t, database, `insert into github_connections
		(issuer,subject,state,github_user_id,github_login,access_token,refresh_token,connection_generation,token_generation)
		values ($1,$2,'connected',$3,'alice',$4,$5,2,3)`, key.Issuer, key.Subject, key.GitHubUserID, access, refresh)
	return connections, Reader{Linked: true, Key: key}
}

func databaseNow(t *testing.T, pool *store.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

type refreshTokenSeal struct {
	aeads []cipher.AEAD
}

func newRefreshTokenSeal(keys auth.SigningKeys) refreshTokenSeal {
	var seal refreshTokenSeal
	for _, key := range keys.Derive("dispatch people.refresh_token v1") {
		block, err := aes.NewCipher(key)
		if err != nil {
			panic(err)
		}
		aead, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			panic(err)
		}
		seal.aeads = append(seal.aeads, aead)
	}
	return seal
}

func (s refreshTokenSeal) seal(email, token string) string {
	return "v1:" + base64.RawURLEncoding.EncodeToString(s.aeads[0].Seal(nil, nil, []byte(token), []byte(email)))
}

func (s refreshTokenSeal) open(email, sealed string) (string, error) {
	encoded, ok := strings.CutPrefix(sealed, "v1:")
	if !ok {
		return "", errors.New("the stored value is not in the sealed format v1:")
	}
	ciphertext, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", errors.New("the sealed value is not base64url")
	}
	for _, aead := range s.aeads {
		if token, err := aead.Open(nil, nil, ciphertext, []byte(email)); err == nil {
			return string(token), nil
		}
	}
	return "", errors.New("the sealed value does not open under any signing key for this person")
}
