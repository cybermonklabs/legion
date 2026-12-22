package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log"
	"net/netip"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// neighbourTestGroup is a group of this test's own name, so tests beside each other on one server
// make databases of their own, with the size and targets given.
func neighbourTestGroup(t *testing.T, bytes int64) neighbourGroup {
	t.Helper()
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return neighbourGroup{Name: "t" + hex.EncodeToString(b[:]), Bytes: bytes,
		Databases: []neighbourMember{{Name: "legion_t" + hex.EncodeToString(b[:])}}}
}

// neighbourTestSeedOptions is a seed of group on admin.
func neighbourTestSeedOptions(admin string, group neighbourGroup) neighbourSeedOptions {
	return neighbourSeedOptions{
		dsn:       admin,
		profile:   neighbourProfile{Multiple: 10, Groups: []neighbourGroup{group}},
		batchRows: 40000,
		guard:     func(context.Context, *pgx.Conn) error { return nil },
		logger:    log.New(io.Discard, "", 0),
	}
}

// seedNeighbourTestGroup seeds a group of bytes on the test server, its database dropped when the
// test ends, and answers its record, the admin URL and the group.
func seedNeighbourTestGroup(t *testing.T, bytes int64) (neighbourSeedGroup, string, neighbourGroup) {
	t.Helper()
	admin, _ := restoreTestServer(t)
	group := neighbourTestGroup(t, bytes)
	t.Cleanup(func() {
		ctx, cancel := testdb.DropContext(t)
		defer cancel()
		conn, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Errorf("connect to drop the test database: %v", err)
			return
		}
		defer conn.Close(ctx)
		if err := testdb.Drop(ctx, conn, neighbourTestDatabase(group.Name)); err != nil {
			t.Errorf("drop the test database: %v", err)
		}
	})
	record, err := seedNeighbours(context.Background(), neighbourTestSeedOptions(admin, group))
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if len(record.Groups) != 1 {
		t.Fatalf("the record holds %d groups, want 1", len(record.Groups))
	}
	return record.Groups[0], admin, group
}

// TestTheNeighbourSeedFillsTheGroupsTableToItsSize: the seed makes the group's database and fills
// the harness's table until the table and its index reach the group's size, overshooting by less
// than one batch of rows; its rows are a dense run of keys from 1, from which the read script draws
// its keys.
func TestTheNeighbourSeedFillsTheGroupsTableToItsSize(t *testing.T) {
	const size = 40 << 20
	seeded, admin, group := seedNeighbourTestGroup(t, size)
	if seeded.TestDatabase != neighbourDatabasePrefix+group.Name || seeded.TargetBytes != size {
		t.Errorf("the record is %+v, want the group's database and its size", seeded)
	}
	got := seeded.TableBytes + seeded.IndexBytes
	if got < size || got > size+size/4 {
		t.Errorf("the table and its index hold %d bytes, want at least the group's %d and within a quarter of it", got, size)
	}
	if seeded.SeededBytes < got || seeded.Rows < neighbourSeedFloorRows {
		t.Errorf("the database holds %d bytes and %d rows, want at least the table's %d and %d rows", seeded.SeededBytes, seeded.Rows, got, neighbourSeedFloorRows)
	}
	ctx := context.Background()
	dsn, err := neighbourDSN(admin, neighbourTestDatabase(group.Name))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var rows, lo, hi int64
	if err := conn.QueryRow(ctx, "select count(*), min(aid), max(aid) from neighbour_accounts").Scan(&rows, &lo, &hi); err != nil {
		t.Fatal(err)
	}
	if rows != seeded.Rows || lo != 1 || hi != seeded.Rows {
		t.Errorf("the table holds %d rows from %d to %d, want the record's %d from 1", rows, lo, hi, seeded.Rows)
	}
}

// TestTheNeighbourSeedFillsASmallGroupToItsFloor: a group smaller than the floor's rows still takes
// the floor, so the read script's scattered lookups land on distinct rows.
func TestTheNeighbourSeedFillsASmallGroupToItsFloor(t *testing.T) {
	seeded, _, _ := seedNeighbourTestGroup(t, 1)
	if seeded.Rows != neighbourSeedFloorRows {
		t.Errorf("a group of 1 byte took %d rows, want the floor of %d", seeded.Rows, neighbourSeedFloorRows)
	}
}

// TestTheNeighbourSeedRefusesAnExistingDatabaseWithoutReplace: a test-owned database that already
// exists is refused without -replace and made again with it; a group the profile does not hold is
// refused by name.
func TestTheNeighbourSeedRefusesAnExistingDatabaseWithoutReplace(t *testing.T) {
	_, admin, group := seedNeighbourTestGroup(t, 1)
	ctx := context.Background()
	opt := neighbourTestSeedOptions(admin, group)
	if _, err := seedNeighbours(ctx, opt); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a second seed without -replace answered %v, want the existing database refused", err)
	}
	opt.replace = true
	if _, err := seedNeighbours(ctx, opt); err != nil {
		t.Errorf("a second seed with -replace answered %v", err)
	}
	opt.only = []string{"nosuchgroup"}
	if _, err := seedNeighbours(ctx, opt); err == nil || !strings.Contains(err.Error(), "nosuchgroup") {
		t.Errorf("-groups nosuchgroup answered %v, want it refused by name", err)
	}
}

// TestTheNeighbourSeedGuardRefusesProductionsDatabases: the seed's guard refuses a server that holds
// any production database the profile names, before anything is written, and one whose address is
// not the DSN host.
func TestTheNeighbourSeedGuardRefusesProductionsDatabases(t *testing.T) {
	admin, _ := restoreTestServer(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var current, addr string
	if err := conn.QueryRow(ctx, "select current_database(), host(inet_server_addr())").Scan(&current, &addr); err != nil {
		t.Fatal(err)
	}
	host, err := netip.ParseAddr(addr)
	if err != nil {
		t.Fatal(err)
	}
	profile := neighbourProfile{Groups: []neighbourGroup{{Name: neighbourGroupDaemons, Databases: []neighbourMember{{Name: current}}}}}
	if err := neighbourSeedGuard(host, profile)(ctx, conn); err == nil || !strings.Contains(err.Error(), current) {
		t.Errorf("the guard on a server holding %s answered %v, want a refusal naming it", current, err)
	}
	other := netip.MustParseAddr("198.51.100.20")
	if err := neighbourSeedGuard(other, neighbourProfile{})(ctx, conn); err == nil || !strings.Contains(err.Error(), "is not the DSN host") {
		t.Errorf("the guard on another server than the DSN's answered %v, want a refusal", err)
	}
	if err := neighbourSeedGuard(host, neighbourProfile{})(ctx, conn); err != nil {
		t.Errorf("the guard on the DSN's server holding no production database answered %v", err)
	}
}
