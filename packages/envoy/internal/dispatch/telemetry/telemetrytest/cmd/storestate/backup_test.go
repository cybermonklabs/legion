package main

import (
	"bytes"
	"errors"
	"os"
	"regexp"
	"strings"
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

func TestAProcessThatExitsBeforePingReturnsAnError(t *testing.T) {
	log, err := os.CreateTemp(t.TempDir(), "server-log")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	called := errors.New("ran work after an unready server")
	done := make(chan error, 1)
	go func() {
		done <- serve(os.DevNull, nil, log, "http://127.0.0.1:0", func() error { return called })
	}()
	if err := testwait.Receive(t, "the exited fixture server to return", done); err == nil || errors.Is(err, called) {
		t.Fatalf("starting an exited process returned %v", err)
	}
}
