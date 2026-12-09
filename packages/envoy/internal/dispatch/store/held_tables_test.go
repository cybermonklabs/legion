package store

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Every name in held_exempt.txt names a migration the binary embeds and appears once: a typo in
// the file would hold an already-applied migration to heldTables and stop a database that is
// behind from catching up through it.
func TestHeldExemptNamesAreUniqueEmbeddedMigrations(t *testing.T) {
	t.Parallel()
	shipped := shippedMigrations(t)
	known := make(map[string]struct{}, len(shipped))
	for _, m := range shipped {
		known[m.Name] = struct{}{}
	}
	names := strings.Fields(heldExemptFile)
	if len(names) == 0 {
		t.Fatal("held_exempt.txt holds no migration names")
	}
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if _, dup := seen[name]; dup {
			t.Errorf("held_exempt.txt names %q more than once", name)
		}
		seen[name] = struct{}{}
		if _, ok := known[name]; !ok {
			t.Errorf("held_exempt.txt names %q, which is not a migration of migrationFiles", name)
		}
	}
}

// heldTables holds every relation whose free share p, in lockSample or in anyLockSample, is below
// the cut from pgmigrate.AttemptsWithin(pgmigrate.LockTimeout) — where (1 − p)^n >= 0.01 — and
// no other relation: each once, with the measurement of the sample that puts it there, lockSample's
// where both do. The six relations least often free in lockSample are on it, and so are
// priority_tuples and server_processes, which anyLockSample alone puts there.
func TestHeldTablesFollowTheSampleAndTheRunnersConstants(t *testing.T) {
	t.Parallel()
	if len(heldTables.Relations) == 0 {
		t.Fatal("heldTables holds no relations")
	}
	n := pgmigrate.AttemptsWithin(pgmigrate.LockTimeout)
	cut := 1 - math.Pow(heldMiss, 1/float64(n))
	held := make(map[string]pgmigrate.HeldRelation, len(heldTables.Relations))
	for _, r := range heldTables.Relations {
		if _, dup := held[r.Name]; dup {
			t.Errorf("heldTables names %q more than once", r.Name)
		}
		held[r.Name] = r
	}
	// below is the measurement of each relation below the cut in a sample: that of the first
	// sample, oldest first, that finds it there. named is each relation a sample names.
	below := map[string]string{}
	named := map[string]struct{}{}
	for _, sample := range []struct {
		name      string
		relations []sampled
	}{
		{"lockSample", sampledOf(lockSample)},
		{"anyLockSample", sampledOf(anyLockSample)},
	} {
		seen := make(map[string]struct{}, len(sample.relations))
		for _, r := range sample.relations {
			name := r.relation()
			if _, dup := seen[name]; dup {
				t.Errorf("%s names %q more than once", sample.name, name)
			}
			seen[name] = struct{}{}
			named[name] = struct{}{}
			p := r.share()
			missed := math.Pow(1-p, float64(n))
			if (p < cut) != (missed >= heldMiss) {
				t.Errorf("%s: %q has free share %.4f against the cut %.4f, and (1 - p)^%d = %.5f against %.2f", sample.name, name, p, cut, n, missed, heldMiss)
			}
			if _, ok := below[name]; p < cut && !ok {
				below[name] = r.measurement()
			}
		}
	}
	for name, measurement := range below {
		r, listed := held[name]
		switch {
		case !listed:
			t.Errorf("%q has a free share below the cut %.4f (n = %d) in a sample, want it in heldTables", name, cut, n)
		case r.Measurement != measurement:
			t.Errorf("heldTables gives %q the measurement %q, want that of the first sample to find it below the cut, %q", name, r.Measurement, measurement)
		}
	}
	for name := range held {
		if _, ok := below[name]; ok {
			continue
		}
		if _, ok := named[name]; ok {
			t.Errorf("heldTables names %q, whose free share is at or above the cut %.4f (n = %d) in every sample, want it left off", name, cut, n)
		} else {
			t.Errorf("heldTables names %q, which no sample names", name)
		}
	}
	for _, name := range []string{"artifacts", "issues", "comments", "asks", "graph_tuples", "graph_nodes", "priority_tuples", "server_processes"} {
		if _, ok := held[name]; !ok {
			t.Errorf("heldTables leaves off %q, one of the samples' least-free relations", name)
		}
	}
}

// sampledOf is sample's relations as sampled, so a test reads every sample alike.
func sampledOf[R sampled](sample []R) []sampled {
	relations := make([]sampled, len(sample))
	for i, r := range sample {
		relations[i] = r
	}
	return relations
}

// measurementIn is the measurement sample gives relation, or "" where sample does not name it.
func measurementIn[R sampled](sample []R, relation string) string {
	for _, r := range sample {
		if r.relation() == relation {
			return r.measurement()
		}
	}
	return ""
}

// The census a deploy takes (Census, through deployCensus) holds a pending migration to heldTables.
// Over a store at the newest shipped migration, a pending migration whose name held_exempt.txt
// does not hold adds a column to one of heldTables' relations: asks, which lockSample puts on the
// list (anyLockSample finds it below the cut too), or server_processes, which anyLockSample alone
// puts there. Its alter table takes ACCESS EXCLUSIVE on the table, and the census refuses it,
// naming the table and quoting the measurement of the sample that put it on heldTables:
// lockSample's for asks, anyLockSample's for server_processes. Control: the same pending
// migration through the same census with no list (census under pgmigrate.CensusOptions{}, which
// deployCensus calls with heldTables) is admitted, so the refusal is heldTables'.
func TestTheDeploysCensusRefusesAnAddedColumnOnAHeldTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const pendingVersion = 29991231235959
	shipped := shippedMigrations(t)
	if newest := shipped[len(shipped)-1]; newest.Version >= pendingVersion {
		t.Fatalf("the newest shipped migration, %s, is not below %d, which must be pending", newest.Name, pendingVersion)
	}
	store := openMigratedTestStore(t, latestVersion)
	url := store.Pool.Config().ConnString()
	for _, row := range []struct {
		table string
		// measured is the measurement of the sample that puts table on heldTables.
		measured string
	}{
		{table: "asks", measured: measurementIn(lockSample, "asks")},
		{table: "server_processes", measured: measurementIn(anyLockSample, "server_processes")},
	} {
		t.Run(row.table, func(t *testing.T) {
			pending := fmt.Sprintf("%d_%s_c.up.sql", pendingVersion, row.table)
			if slices.Contains(heldTables.Exempt, pending) {
				t.Fatalf("held_exempt.txt names %s, so heldTables would not hold it", pending)
			}
			wants := []string{"alter table … add column takes ACCESS EXCLUSIVE on " + row.table}
			if row.measured == "" {
				t.Errorf("the sample that puts %s on heldTables does not name it", row.table)
			} else {
				wants = append(wants, "("+row.measured+")")
			}
			set := migrationsThrough(t, latestVersion)
			set["migrations/"+pending] = &fstest.MapFile{Data: []byte("alter table " + row.table + " add column c integer")}

			report, err := deployCensus(ctx, url, set)
			if err != nil {
				t.Fatalf("census: %v", err)
			}
			text := reportText(report)
			if len(report.Pending) != 1 || report.Pending[0].Migration.Name != pending {
				t.Fatalf("the deploy's census read %d pending migrations, want %s alone:\n%s", len(report.Pending), pending, text)
			}
			refusals := strings.Join(report.Pending[0].Refusals, "\n")
			for _, want := range wants {
				if !strings.Contains(refusals, want) {
					t.Errorf("the deploy's census does not refuse %s with %q:\n%s", pending, want, text)
				}
			}
			t.Logf("the deploy's census:\n%s", text)

			control, err := census(ctx, url, set, pgmigrate.CensusOptions{})
			if err != nil {
				t.Fatalf("census with no list: %v", err)
			}
			if control.Refused() {
				t.Errorf("with no list the census refuses %s, want it admitted:\n%s", pending, reportText(control))
			}
		})
	}
}

// The census a deploy takes (Census, through deployCensus) follows a foreign key to its other table
// when a pending migration drops the key. Over a store at the newest shipped migration,
// architecture_snapshots, which heldTables does not hold, has the key
// architecture_snapshots_project_key_fkey to projects, which it holds. The drop of the key under
// that name takes ACCESS EXCLUSIVE on projects, and the census refuses it, naming projects through
// the key: the control, which shows the census finds the key in the catalog by that name. The
// drop of the key under a name a pending statement gave it by a rename takes the same lock, but
// the catalog holds the key under its old name alone, so the census fails closed and refuses the
// migration once, naming every relation of heldTables the database holds, projects among them.
func TestTheDeploysCensusRefusesTheDropOfAForeignKeyUnderAPendingName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const pendingVersion, pending = 29991231235959, "29991231235959_architecture_snapshots_key.up.sql"
	shipped := shippedMigrations(t)
	if newest := shipped[len(shipped)-1]; newest.Version >= pendingVersion {
		t.Fatalf("the newest shipped migration, %s, is not below %s, which must be pending", newest.Name, pending)
	}
	if slices.Contains(heldTables.Exempt, pending) {
		t.Fatalf("held_exempt.txt names %s, so heldTables would not hold it", pending)
	}
	holds := func(name string) bool {
		return slices.ContainsFunc(heldTables.Relations, func(r pgmigrate.HeldRelation) bool { return r.Name == name })
	}
	if !holds("projects") || holds("architecture_snapshots") {
		t.Fatal("heldTables must hold projects and not architecture_snapshots, whose own lock would refuse the drop")
	}
	store := openMigratedTestStore(t, latestVersion)
	var key bool
	if err := store.Pool.QueryRow(ctx, `select exists (select from pg_constraint
		where conname = 'architecture_snapshots_project_key_fkey' and contype = 'f'
			and conrelid = 'architecture_snapshots'::regclass and confrelid = 'projects'::regclass)`).Scan(&key); err != nil {
		t.Fatalf("read the key: %v", err)
	}
	if !key {
		t.Fatal("the migrated store holds no foreign key architecture_snapshots_project_key_fkey from architecture_snapshots to projects")
	}
	url := store.Pool.Config().ConnString()
	const unread = "the census cannot read which relations "
	for _, row := range []struct {
		name, sql string
		// refusal begins the refusal that names projects.
		refusal string
	}{
		{
			name:    "the key dropped under its own name (control)",
			sql:     "alter table architecture_snapshots drop constraint architecture_snapshots_project_key_fkey",
			refusal: "alter table … drop constraint (through its foreign key with architecture_snapshots) takes ACCESS EXCLUSIVE on projects, ",
		},
		{
			name:    "the key renamed, then dropped",
			sql:     "alter table architecture_snapshots rename constraint architecture_snapshots_project_key_fkey to k; alter table architecture_snapshots drop constraint k",
			refusal: unread + `the alter table … drop constraint that names the constraint "k" of "architecture_snapshots", which the census does not find in the catalog under those names, as a pending statement renamed, moved or added it or its table (drop or change it in a later release, after the one that renames, moves or adds it), takes ACCESS EXCLUSIVE on`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			set := migrationsThrough(t, latestVersion)
			set["migrations/"+pending] = &fstest.MapFile{Data: []byte(row.sql)}
			report, err := deployCensus(ctx, url, set)
			if err != nil {
				t.Fatalf("census: %v", err)
			}
			text := reportText(report)
			if len(report.Pending) != 1 || report.Pending[0].Migration.Name != pending {
				t.Fatalf("the deploy's census read %d pending migrations, want %s alone:\n%s", len(report.Pending), pending, text)
			}
			refusals := report.Pending[0].Refusals
			found := slices.IndexFunc(refusals, func(r string) bool { return strings.HasPrefix(r, row.refusal) })
			if found < 0 {
				t.Fatalf("the deploy's census does not refuse %s with %q:\n%s", pending, row.refusal, text)
			}
			if strings.HasPrefix(row.refusal, unread) {
				const before, after = "; the database holds ", ", on which the release that serves"
				_, rest, opened := strings.Cut(refusals[found], before)
				list, _, closed := strings.Cut(rest, after)
				if !opened || !closed {
					t.Fatalf("the refusal does not give the held relations the database holds between %q and %q:\n%s", before, after, text)
				}
				if !slices.Contains(strings.Split(list, ", "), "projects") {
					t.Errorf("the refusal does not name projects among the held relations the database holds:\n%s", text)
				}
			} else if slices.ContainsFunc(refusals, func(r string) bool { return strings.HasPrefix(r, unread) }) {
				t.Errorf("the deploy's census fails closed on the drop of the key under its own name, want it to read the key:\n%s", text)
			}
			t.Logf("the deploy's census:\n%s", text)
		})
	}
}
