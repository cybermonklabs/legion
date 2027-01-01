package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

func captureLogs(t *testing.T) *logtest.Buffer {
	t.Helper()
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	return &logs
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

func graphTestBuild(t *testing.T, ctx context.Context, s *Store, table string, rows int, needMB int64, predicate string) MeaningGraphBuild {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, fmt.Sprintf(`create table %s (v vector(3), k text);
		insert into %[1]s select array[random(), random(), random()]::vector(3), case when g %% 2 = 0 then 'a' else 'b' end
		from generate_series(1, %d) g`, table, rows)); err != nil {
		t.Fatalf("make %s: %v", table, err)
	}
	definition := "using hnsw (v vector_l2_ops) with (m = 16, ef_construction = 64)"
	if predicate != "" {
		definition += " where " + predicate
	}
	return MeaningGraphBuild{Partition: table, Kind: testGraphKind, Rows: 4 * needMB / 5, Index: pgmigrate.IndexBuild{
		Name: "meaning graph " + table + "_graph", Schema: "public", Table: table, Index: table + "_graph", Definition: definition}}
}

func awaiting(builds ...MeaningGraphBuild) func(context.Context, *pgx.Conn) ([]MeaningGraphBuild, error) {
	return func(context.Context, *pgx.Conn) ([]MeaningGraphBuild, error) { return builds, nil }
}

func readyMeaningFill(t *testing.T, ctx context.Context, s *Store) {
	t.Helper()
	if _, err := s.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`); err != nil {
		t.Fatal(err)
	}
}

func graphIndex(t *testing.T, ctx context.Context, s *Store, b MeaningGraphBuild) (oid uint32, valid bool) {
	t.Helper()
	err := s.Pool.QueryRow(ctx, `select i.indexrelid, `+searchIndexReadable+` from pg_index i where i.indexrelid = to_regclass($1)`,
		"public."+b.Index.Index).Scan(&oid, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return oid, valid
}

func holdSessionLock(t *testing.T, ctx context.Context, s *Store, lock string, snapshot bool) func() {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, lock); err != nil {
		t.Fatalf("%s: %v", lock, err)
	}
	if snapshot {
		if _, err := conn.Exec(ctx, `begin isolation level repeatable read; select 1`); err != nil {
			t.Fatalf("open the holder's snapshot: %v", err)
		}
	}
	released := false
	return func() {
		t.Helper()
		if released {
			return
		}
		released = true
		if snapshot {
			if _, err := conn.Exec(ctx, `rollback`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := conn.Exec(ctx, `select pg_advisory_unlock_all()`); err != nil {
			t.Fatal(err)
		}
	}
}
