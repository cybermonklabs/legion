package telemetry

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheEventStoreRefusesASupersedesLineBeforeApplyingAnything(t *testing.T) {
	t.Parallel()
	const old = "create table old (id Int32);"
	const name = "0001_old.up.sql"
	set, err := pgmigrate.LoadBuilt(fstest.MapFS{
		"schema/" + name:         {Data: []byte(old)},
		"schema/0002_new.up.sql": {Data: []byte("-- pgmigrate:supersedes " + name + " sha256:" + pgmigrate.Checksum([]byte(old)) + "\nselect 2;")},
	}, "schema")
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeClickHouse{}
	applied, err := migrate(testwait.Context(t), startFake(t, fake), fake.lock, set)
	if err == nil || !strings.Contains(err.Error(), "0002_new.up.sql") || !strings.Contains(err.Error(), "cannot skip") || len(applied) != 0 {
		t.Fatalf("applied=%v error=%v", applied, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.statements) != 0 {
		t.Fatalf("refused set sent SQL: %v", fake.statements)
	}
}
