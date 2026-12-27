package pgmigrate

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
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

//nolint:paralleltest // The check captures the process's default logger.
func TestACommittedSkipIsLoggedWithoutAnotherDatabaseRead(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		repair, reapply, ran bool
	}{
		{name: "new skip"},
		{name: "reapply over skip", reapply: true},
		{name: "repair missing skip", repair: true},
		{name: "preserve applied L", ran: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			conn := connect(t, ctx, testpg.URL(t))
			if _, err := conn.Exec(ctx, "create table versions(version bigint primary key, "+IdentityColumns+")"); err != nil {
				t.Fatal(err)
			}
			old := Migration{Version: 1, Name: "0001_l.up.sql", Checksum: sha256Hex("L")}
			id := old.Identity()
			newer := Migration{Version: 2, Name: "0002_n.up.sql", Checksum: sha256Hex("N"), Supersedes: &id}
			set := []Migration{old, newer}
			if tc.reapply || tc.ran {
				row := old
				if tc.reapply {
					row.AppliedAs = newer.Checksum
				}
				if err := Record(ctx, conn, "versions", row); err != nil {
					t.Fatal(err)
				}
			}
			if tc.repair {
				if err := Record(ctx, conn, "versions", newer); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			var result RecordResult
			if tc.repair {
				result, err = RepairSuperseded(ctx, tx, "versions", set, newer)
			} else {
				result, err = RecordSuperseding(ctx, tx, "versions", set, newer)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			var logs logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
			LogSuperseded(cancelled, "versions", result.Skip)
			line := logs.Lines(old.Name)
			want := 1
			if tc.ran {
				want = 0
			}
			if got := strings.Count(line, "skipped a superseded migration"); got != want || want == 1 && !strings.Contains(line, newer.Name) {
				t.Fatalf("committed skip lines=%d; want %d naming L and N: %s", got, want, logs.String())
			}
		})
	}
}
