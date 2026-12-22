//go:build testhooks

package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The fleet guard reads another build by the schema version each live process registered, never
// by the commits among themselves: a process below the version at which answers left the markdown
// (the `decision` type's since) is one whose pages read an ask's state and answer from its block.
// So a fleet of base processes alone, as the registry stands before this process registers or
// after its heartbeat lapses, reads two builds; a fleet of two commits that both read this build's
// version, as a later release deployed over this one serves, reads one; and a process that
// registers no schema number, a build older than the fleet columns, reads two builds wherever it
// stands. A registry holding no process, or this build alone, reads one. And the bound is fixed,
// not this build's own version: a later build at the next schema version, which still holds this
// guard, reads a process of this release beside it as one build, and a base process as two.
//
//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest, in its subtests of a build at the next schema version).
func TestTheFleetGuardReadsAnotherBuildByTheSchemaVersionTheProcessesRegister(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	// version nil is a row that registers no schema number, which holds the column's default.
	type process struct {
		commit  string
		version *int
	}
	current, base := pmdoc.SchemaVersion(), pmdoctest.MarkdownAnswersSchemaVersion
	next := current + 1
	for _, test := range []struct {
		name      string
		fleet     []process
		twoBuilds bool
		// later runs the guard as a build of the next schema version, one that declares an
		// element this build's manifest does not (pmdoc.UseStagedBlockForTest).
		later bool
	}{
		{name: "no process registered"},
		{name: "this build alone", fleet: []process{{"this-release", &current}}},
		{name: "base processes alone", fleet: []process{{"the-release-before", &base}, {"the-release-before", &base}}, twoBuilds: true},
		{name: "this build beside a base process", fleet: []process{{"this-release", &current}, {"the-release-before", &base}}, twoBuilds: true},
		{name: "two commits both at this build's schema version", fleet: []process{{"this-release", &current}, {"the-release-after", &current}}},
		{name: "a process that registers no schema number alone", fleet: []process{{"the-release-before", nil}}, twoBuilds: true},
		{name: "a process that registers no schema number beside this build", fleet: []process{{"this-release", &current}, {"an-older-release", nil}}, twoBuilds: true},
		{name: "a later build at the next schema version beside this build", fleet: []process{{"the-release-after", &next}, {"this-release", &current}}, later: true},
		{name: "a later build at the next schema version beside a base process", fleet: []process{{"the-release-after", &next}, {"the-release-before", &base}}, twoBuilds: true, later: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.later {
				restore, err := pmdoc.UseStagedBlockForTest("future", true)
				if err != nil {
					t.Fatalf("act as a build of the next schema version: %v", err)
				}
				defer restore()
				if pmdoc.SchemaVersion() != next {
					t.Fatalf("the staged schema is at version %d, want %d", pmdoc.SchemaVersion(), next)
				}
			}
			if _, err := database.Pool.Exec(ctx, `delete from server_processes`); err != nil {
				t.Fatalf("empty the registry: %v", err)
			}
			for _, process := range test.fleet {
				var err error
				if process.version == nil {
					// The fixture leaves the schema numbers at their defaults.
					_, err = database.Pool.Exec(ctx, `
						insert into server_processes (instance, commit, heartbeat_at, owner_lock_protocol)
						values (gen_random_uuid(), $1, now() + interval '1 hour', $2)`, process.commit, store.OwnerLockProtocol)
				} else {
					// The base release, this one and the one after register this build's owner
					// lock protocol.
					_, err = database.Pool.Exec(ctx, `
						insert into server_processes (instance, commit, schema_version, schema_creatable, heartbeat_at, owner_lock_protocol)
						values (gen_random_uuid(), $1, $2, $2, now() + interval '1 hour', $3)`, process.commit, *process.version, store.OwnerLockProtocol)
				}
				if err != nil {
					t.Fatalf("register a process of %s: %v", process.commit, err)
				}
			}
			twoBuilds, err := anotherBuildServes(ctx, database.Pool)
			if err != nil {
				t.Fatalf("read the fleet: %v", err)
			}
			if twoBuilds != test.twoBuilds {
				t.Fatalf("anotherBuildServes = %t, want %t", twoBuilds, test.twoBuilds)
			}
		})
	}
}
