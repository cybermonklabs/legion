package pgmigrate

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRepairSupersededUsesTheRecordedSupersederText(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, "create table versions(version bigint primary key, applied_at timestamptz not null default now(), "+IdentityColumns+")"); err != nil {
		t.Fatal(err)
	}
	old := Migration{Version: 1, Name: "0001_l.up.sql", Checksum: sha256Hex("L")}
	id := old.Identity()
	first := Identity{Name: "0002_n.up.sql", Checksum: sha256Hex("earlier N")}
	newer := Migration{Version: 2, Name: first.Name, Checksum: sha256Hex("N comment edit"), Replaces: []Identity{first}, Supersedes: &id}
	set := []Migration{old, newer}
	recordedN := newer
	recordedN.AppliedAs = first.Checksum
	if err := Record(ctx, conn, "versions", recordedN); err != nil {
		t.Fatal(err)
	}
	if _, err := RepairSuperseded(ctx, conn, "versions", set, newer); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadRecorded(ctx, conn, "versions")
	if err != nil {
		t.Fatal(err)
	}
	want := []Recorded{{Version: 1, Identity: id, Applied: first.Checksum}, {Version: 2, Identity: first, Applied: first.Checksum}}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows=%+v; want %+v", rows, want)
	}
	if _, err := conn.Exec(ctx, "update versions set applied_checksum=$1, applied_at='2002-01-01 UTC' where version=1", old.Checksum); err != nil {
		t.Fatal(err)
	}
	if _, err := RepairSuperseded(ctx, conn, "versions", set, newer); err != nil {
		t.Fatal(err)
	}
	var preserved bool
	if err := conn.QueryRow(ctx, "select applied_checksum=$1 and applied_at='2002-01-01 UTC' from versions where version=1", old.Checksum).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("existing L preserved=%t: %v", preserved, err)
	}
}
