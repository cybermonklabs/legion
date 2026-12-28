package main

import (
	"bytes"
	"errors"
	"net"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBackupTimestampDoesNotChangeFixtureBytes(t *testing.T) {
	const entry = `<contents><file><name>metadata/events.sql</name><size>19</size><checksum>54eebb2d0af01234c3656fe26f29314c</checksum></file></contents>`
	manifest := func(timestamp, contents string) []byte {
		return []byte(`<config><version>1</version><timestamp>` + timestamp + `</timestamp><uuid>12e1370e-ac88-43ac-92f4-737db6c97779</uuid>` + contents + `</config>`)
	}
	first, err := normalizeBackup(manifest("2026-12-25 12:00:00", entry))
	if err != nil {
		t.Fatal(err)
	}
	second, err := normalizeBackup(manifest("2026-12-26 01:23:45", entry))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) || !bytes.Contains(first, []byte(entry)) {
		t.Fatalf("dates changed the normalized manifest or normalization changed the backup entry: %s / %s", first, second)
	}
	changed, err := normalizeBackup(manifest("2026-12-25 12:00:00", `<contents><file><name>metadata/events.sql</name><size>20</size><checksum>9755892dd6b8b7d44d4158589c178213</checksum></file></contents>`))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, changed) {
		t.Fatal("normalizing the timestamp hid a changed database definition")
	}
	if _, err := normalizeBackup([]byte(`<config>` + entry + `</config>`)); err == nil {
		t.Fatal("manifest without a timestamp was accepted")
	}
}

func TestFixtureIdentitiesKeepNamesAndDistinctReplacements(t *testing.T) {
	const databaseDDL = "CREATE DATABASE events ENGINE = Replicated('/clickhouse/databases/events_0123456789abcdef0123456789abcdef', '{shard}', '{replica}')"
	otherDDL := strings.Replace(databaseDDL, "0123456789abcdef0123456789abcdef", strings.Repeat("f", 32), 1)
	database := (&fixtureIDs{}).pin(databaseDDL)
	if other := (&fixtureIDs{}).pin(otherDDL); database != other ||
		!strings.HasPrefix(database, "CREATE DATABASE events UUID '") ||
		!strings.HasSuffix(database, ", '{shard}', '{replica}')") {
		t.Fatalf("database identity varies or changed the replica parameters: %q / %q", database, other)
	}
	const ddl = "-- view definition\nCREATE OR REPLACE VIEW events.visible AS SELECT 1"
	var first, second fixtureIDs
	a, b := first.pin(ddl), first.pin(ddl)
	_, suffix, ok := strings.Cut(a, "events.visible UUID '")
	id, remaining, closed := strings.Cut(suffix, "'")
	if !ok || !closed || remaining != " AS SELECT 1" || !regexp.MustCompile(`^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$`).MatchString(id) || !strings.HasPrefix(a, "-- view definition\nCREATE OR REPLACE VIEW ") {
		t.Fatalf("replacement did not add a UUID to the view without changing its definition: %q", a)
	}
	if a == b || a != second.pin(ddl) || b != second.pin(ddl) {
		t.Fatalf("replacement UUIDs collide or vary between builds: %q / %q", a, b)
	}
	const insert = "INSERT INTO events.visible SELECT 'CREATE VIEW events.example'"
	if got := second.pin(insert); got != insert {
		t.Fatalf("pin rewrote a value: %q", got)
	}
}

func TestStoredClockPredicate(t *testing.T) {
	tests := []struct {
		name, typ, want string
		refuses         bool
	}{
		{
			name: "nullable timestamp",
			typ:  "LowCardinality(Nullable(DateTime('UTC')))",
			want: "ifNull(col >= fence, 0)",
		},
		{
			name: "stored aggregate value",
			typ:  "SimpleAggregateFunction(min, DateTime64(3, 'UTC'))",
			want: "ifNull(col >= fence, 0)",
		},
		{
			name: "date",
			typ:  "Date32",
			want: "ifNull(col >= toDate32(fence), 0)",
		},
		{
			name: "nested timestamp",
			typ:  "Array(Tuple(`note, other` Enum8('DateTime' = 1, 'none' = 2), at Array(Nullable(DateTime64(9, 'UTC')))))",
			want: "arrayExists(v0 -> arrayExists(v1 -> ifNull(v1 >= fence, 0), tupleElement(v0, 2)), col)",
		},
		{
			name: "type names used as data",
			typ:  "Tuple(Date String, value Enum8('DateTime64' = 1))",
		},
		{
			name: "aggregate state of one value",
			typ:  "AggregateFunction(any, Nullable(DateTime64(3, 'UTC')))",
			want: "ifNull(finalizeAggregation(col) >= fence, 0)",
		},
		{
			name: "aggregate state of every value",
			typ:  "AggregateFunction(groupUniqArray, Tuple(kind String, at DateTime64(3, 'UTC')))",
			want: "arrayExists(v0 -> ifNull(tupleElement(v0, 2) >= fence, 0), finalizeAggregation(col))",
		},
		{
			name:    "aggregate state ordered by a hidden timestamp",
			typ:     "AggregateFunction(argMax, String, DateTime64(3, 'UTC'))",
			refuses: true,
		},
		{
			name:    "opaque timestamp state",
			typ:     "Tuple(recorded_at DateTime, opaque AggregateFunction(argMax, DateTime, UInt64))",
			refuses: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := storedClockPredicate("col", tt.typ, "fence", 0)
			if (err != nil) != tt.refuses {
				t.Fatalf("type %s: got error %v, want refusal %t", tt.typ, err, tt.refuses)
			}
			if got != tt.want {
				t.Fatalf("type %s: predicate %q, want %q", tt.typ, got, tt.want)
			}
		})
	}
}

func TestBuildPortLeaseExcludesAnotherFixtureButAllowsClickHouse(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the ClickHouse fixture build runs on Linux")
	}
	ports, held, err := reservePorts()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePorts(held[:]) })
	other, otherHeld, err := reservePorts()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePorts(otherHeld[:]) })
	seen := make(map[string]bool, 14)
	for _, set := range [2][7]string{ports, other} {
		for _, port := range set {
			if seen[port] {
				t.Fatalf("two fixture endpoints acquired port %s", port)
			}
			seen[port] = true
		}
	}
	for _, port := range ports {
		number, err := strconv.Atoi(port)
		if err != nil {
			t.Fatal(err)
		}
		syscall.ForkLock.RLock()
		fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
		if err == nil {
			syscall.CloseOnExec(fd)
		}
		syscall.ForkLock.RUnlock()
		if err != nil {
			t.Fatal(err)
		}
		err = syscall.Bind(fd, &syscall.SockaddrInet4{Port: number, Addr: [4]byte{127, 0, 0, 1}})
		_ = syscall.Close(fd)
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatalf("ordinary TCP bind to %s: got %v, want EADDRINUSE", port, err)
		}
		address := net.JoinHostPort("127.0.0.1", port)
		server, err := net.Listen("tcp4", address)
		if err != nil {
			t.Fatalf("the reservation prevented a holder with SO_REUSEADDR from binding %s: %v", address, err)
		}
		_ = server.Close()
	}
}

func TestAProcessThatExitsBeforePingReturnsAnError(t *testing.T) {
	log, err := os.CreateTemp(t.TempDir(), "server-log")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	called := errors.New("ran work after an unready server")
	done := make(chan error, 1)
	go func() {
		done <- serve(os.DevNull, nil, log, "http://127.0.0.1:0", func(<-chan error) error { return called })
	}()
	if err := testwait.Receive(t, "the exited fixture server to return", done); err == nil || errors.Is(err, called) {
		t.Fatalf("starting an exited process returned %v", err)
	}
}
