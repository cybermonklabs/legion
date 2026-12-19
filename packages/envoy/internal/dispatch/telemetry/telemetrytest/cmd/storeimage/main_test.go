package main

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
)

// superuserReserve is Postgres's default superuser_reserved_connections, which the image keeps.
const superuserReserve = 3

// setting is the value postgresCommand gives name, and whether it gives one.
func setting(name string) (string, bool) {
	for index, arg := range postgresCommand {
		if arg == "-c" && index+1 < len(postgresCommand) {
			if key, value, ok := strings.Cut(postgresCommand[index+1], "="); ok && key == name {
				return value, true
			}
		}
	}
	return "", false
}

// The helper's Postgres allows what Dispatch's test processes need: testlimits.PoolBudget gives
// them no budget at its max_connections and Postgres's reserve, as on every CI lane's server, where
// a server of the image's default 100 refuses TestDispatchAppliesTheEventStoreAtBoot's processes
// (CI run 50456071127, job 155685838108). It keeps testpg's compression setting and preloads
// pg_textsearch, which Dispatch's migrations use, and allows the prepared transactions CI's servers
// allow. Control: the image's default, 100, which PoolBudget refuses.
func TestThePostgresStartAllowsDispatchsTestProcesses(t *testing.T) {
	raw, ok := setting("max_connections")
	if !ok {
		t.Fatalf("postgresCommand %q sets no max_connections, so the server allows the image's default of 100", postgresCommand)
	}
	maxConnections, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatalf("postgresCommand's max_connections %q is no number", raw)
	}
	if budget, err := testlimits.PoolBudget(maxConnections, superuserReserve); err != nil || budget != 0 {
		t.Errorf("at max_connections=%d testlimits.PoolBudget answers %d, %v; want no budget (0, nil): the server allows less than testlimits.FullSizeServerConnections=%d beyond its reserve",
			maxConnections, budget, err, testlimits.FullSizeServerConnections)
	}
	if _, err := testlimits.PoolBudget(100, superuserReserve); err == nil {
		t.Error("control: testlimits.PoolBudget takes the image's default of 100 connections, so the check above cannot fail")
	}
	for name, want := range map[string]string{
		"max_prepared_transactions":       "10",
		"shared_preload_libraries":        "pg_textsearch",
		"pg_textsearch.compress_segments": "off",
	} {
		if got, ok := setting(name); !ok || got != want {
			t.Errorf("postgresCommand sets %s to %q (set: %t), want %q", name, got, ok, want)
		}
	}
}

// A Postgres start takes PostgresImage, or a loaded tag of it, and refuses a tag of another image.
func TestThePostgresImageIsItsOwnOrATagOfIt(t *testing.T) {
	if image, err := postgresImage(""); err != nil || image != PostgresImage {
		t.Errorf("postgresImage(\"\") = %q, %v; want PostgresImage, %s", image, err, PostgresImage)
	}
	digest := PostgresImage[strings.LastIndex(PostgresImage, ":")+1:][:8]
	if image, err := postgresImage("pgvector-textsearch-" + digest); err != nil || image != "pgvector-textsearch-"+digest {
		t.Errorf("postgresImage of a tag ending in %s = %q, %v; want the tag", digest, image, err)
	}
	if _, err := postgresImage("pgvector-textsearch-00000000"); err == nil || !strings.Contains(err.Error(), digest) {
		t.Errorf("postgresImage of a tag of another image answered %v; want a refusal naming %s", err, digest)
	}
}
