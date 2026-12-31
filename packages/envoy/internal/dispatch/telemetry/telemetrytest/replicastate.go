package telemetrytest

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// The aspects of a store of two replicas that StoreDigest reads from each replica: what the
// migrations make in the events database, in the access entities and in Keeper. The two_replicas
// target's equivalence check compares each one of a restored pair with the pair a live migration
// left.
const (
	AspectTables          = "tables"
	AspectColumns         = "columns"
	AspectUsers           = "users"
	AspectRoles           = "roles"
	AspectRoleGrants      = "role grants"
	AspectGrants          = "grants"
	AspectProfiles        = "settings profiles"
	AspectProfileElements = "settings profile elements"
	AspectRowPolicies     = "row policies"
	AspectQuotas          = "quotas"
	AspectQuotaLimits     = "quota limits"
	AspectDatabaseKeeper  = "keeper database"
	AspectReplicaKeeper   = "keeper replicas"
	AspectRows            = "rows"
	AspectLedger          = "ledger"
)

// Aspects lists the aspects of a StoreDigest in the order a check compares them.
var Aspects = []string{
	AspectTables, AspectColumns, AspectUsers, AspectRoles, AspectRoleGrants, AspectGrants,
	AspectProfiles, AspectProfileElements, AspectRowPolicies, AspectQuotas, AspectQuotaLimits,
	AspectDatabaseKeeper, AspectReplicaKeeper, AspectRows, AspectLedger,
}

// ReplicaDigest holds one replica's aspects, each a sorted list of lines in ClickHouse's
// TabSeparated text, with every UUID and the events database's Keeper path written as a
// placeholder, since a store made again gets new ones.
type ReplicaDigest map[string][]string

// StoreDigest holds the ReplicaDigest of each replica of a store, by replica name.
type StoreDigest map[string]ReplicaDigest

var accessQueries = []struct{ aspect, query string }{
	{AspectUsers, "SELECT * EXCEPT (id) FROM system.users"},
	{AspectRoles, "SELECT * EXCEPT (id) FROM system.roles"},
	{AspectRoleGrants, "SELECT * FROM system.role_grants"},
	{AspectGrants, "SELECT * FROM system.grants"},
	{AspectProfiles, "SELECT * EXCEPT (id) FROM system.settings_profiles"},
	{AspectProfileElements, "SELECT * FROM system.settings_profile_elements"},
	{AspectRowPolicies, "SELECT * EXCEPT (id) FROM system.row_policies"},
	{AspectQuotas, "SELECT * EXCEPT (id) FROM system.quotas"},
	{AspectQuotaLimits, "SELECT * FROM system.quota_limits"},
}

var (
	anyUUID          = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	anyDatabasePath  = regexp.MustCompile(`/clickhouse/databases/events_[0-9a-z_]+`)
	refreshTarget    = regexp.MustCompile(`REFRESH EVERY .* APPEND TO events\.([A-Za-z0-9_]+)`)
	keeperPartName   = regexp.MustCompile(`^([^_]+)_([0-9]+)_([0-9]+)_[0-9]+(?:_[0-9]+)?$`)
	replicaKeeperKey = []string{"columns", "metadata", "metadata_version"}
)

func normalized(line string) string {
	return anyDatabasePath.ReplaceAllString(anyUUID.ReplaceAllString(line, "<uuid>"), "/clickhouse/databases/events_<path>")
}

// DigestStore reads the StoreDigest of servers. Each server answers for itself: what it holds of
// events, of the access entities it reads from Keeper, and of Keeper's metadata of its replica.
func DigestStore(ctx context.Context, servers []Server) (StoreDigest, error) {
	digest := make(StoreDigest, len(servers))
	for _, server := range servers {
		replica, err := digestReplica(ctx, telemetry.NewClient(server.URL, Admin))
		if err != nil {
			return nil, fmt.Errorf("digest the store's replica %s: %w", server.Name, err)
		}
		digest[server.Name] = replica
	}
	return digest, nil
}

// Digest reads the StoreDigest of the store's servers, and fails the test when one does not answer.
func (s *Store) Digest(t testing.TB) StoreDigest {
	t.Helper()
	digest, err := DigestStore(t.Context(), s.servers)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func digestReplica(ctx context.Context, admin *telemetry.Client) (ReplicaDigest, error) {
	replica := make(ReplicaDigest, len(Aspects))
	for _, aspect := range Aspects {
		replica[aspect] = []string{}
	}
	read := func(aspect, query string) ([]string, error) {
		answer, err := admin.Query(ctx, query+" FORMAT TabSeparated")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", aspect, err)
		}
		var lines []string
		for line := range strings.Lines(answer) {
			lines = append(lines, normalized(strings.TrimSuffix(line, "\n")))
		}
		return lines, nil
	}
	add := func(aspect, query string) error {
		lines, err := read(aspect, query)
		replica[aspect] = append(replica[aspect], lines...)
		return err
	}
	for _, each := range []struct{ aspect, query string }{
		{AspectTables, "SELECT name, engine, create_table_query FROM system.tables WHERE database = 'events'"},
		{AspectColumns, "SELECT table, name, position, type, default_kind, default_expression, compression_codec, comment, is_in_partition_key, is_in_sorting_key, is_in_primary_key, is_in_sampling_key FROM system.columns WHERE database = 'events'"},
		{AspectLedger, "SELECT version, name, checksum, applied_checksum FROM events.legion_schema_versions FINAL"},
	} {
		if err := add(each.aspect, each.query); err != nil {
			return nil, err
		}
	}
	for _, each := range accessQueries {
		if err := add(each.aspect, each.query); err != nil {
			return nil, err
		}
	}
	database, err := admin.Query(ctx, "SELECT zookeeper_path FROM system.database_replicas WHERE database = 'events' FORMAT TabSeparated")
	if err != nil {
		return nil, fmt.Errorf("%s: read the events database's Keeper path: %w", AspectDatabaseKeeper, err)
	}
	if database = strings.TrimSpace(database); database == "" || strings.Contains(database, "\n") {
		return nil, fmt.Errorf("%s: the events database has no single Keeper path: %q", AspectDatabaseKeeper, database)
	}
	for _, each := range []struct{ kind, path, value string }{
		{"node", database, "''"},
		{"replica", database + "/replicas", "''"},
		{"metadata", database + "/metadata", "value"},
	} {
		if err := add(AspectDatabaseKeeper, "SELECT '"+each.kind+"', name, "+each.value+" FROM system.zookeeper WHERE path = "+literal(each.path)); err != nil {
			return nil, err
		}
	}
	refreshed, err := refreshedTables(ctx, admin)
	if err != nil {
		return nil, err
	}
	if err := digestReplicaKeeper(ctx, admin, replica, refreshed); err != nil {
		return nil, fmt.Errorf("%s: %w", AspectReplicaKeeper, err)
	}
	if err := digestReplicaRows(ctx, admin, replica, refreshed); err != nil {
		return nil, fmt.Errorf("%s: %w", AspectRows, err)
	}
	for aspect, lines := range replica {
		slices.Sort(lines)
		replica[aspect] = lines
	}
	return replica, nil
}

// refreshedTables names each table of events that a refreshable view appends to, which gets parts
// and rows at each refresh, on the view's own clock.
func refreshedTables(ctx context.Context, admin *telemetry.Client) (map[string]bool, error) {
	views, err := admin.Query(ctx, "SELECT create_table_query FROM system.tables WHERE database = 'events' AND engine = 'MaterializedView' FORMAT TabSeparated")
	if err != nil {
		return nil, fmt.Errorf("list the views of events: %w", err)
	}
	refreshed := map[string]bool{}
	for view := range strings.Lines(views) {
		if match := refreshTarget.FindStringSubmatch(view); match != nil {
			refreshed[match[1]] = true
		}
	}
	return refreshed, nil
}

// digestReplicaRows adds the number of rows that each table of events with a MergeTree engine
// holds, as a read with FINAL counts them for an engine that merges the rows of one key, so that
// no merge changes the number. A table that a refreshable view appends to gets rows at each
// refresh, on its own clock, so its rows are left out and the line says so.
func digestReplicaRows(ctx context.Context, admin *telemetry.Client, replica ReplicaDigest, refreshed map[string]bool) error {
	answer, err := admin.Query(ctx, "SELECT name, engine FROM system.tables WHERE database = 'events' AND engine LIKE '%MergeTree' ORDER BY name FORMAT TabSeparated")
	if err != nil {
		return fmt.Errorf("list the tables of events that store rows: %w", err)
	}
	var counts []string
	for line := range strings.Lines(answer) {
		name, engine, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		if !ok {
			return fmt.Errorf("system.tables answered %q, want a table and its engine", line)
		}
		if refreshed[name] {
			replica[AspectRows] = append(replica[AspectRows], normalized(name)+"\trows\tnot compared: a refreshable view appends to it on its own clock")
			continue
		}
		final := " FINAL"
		if engine == "MergeTree" || engine == "ReplicatedMergeTree" {
			final = ""
		}
		counts = append(counts, "SELECT "+literal(name)+", count() FROM events.`"+quoteIdentifier.Replace(name)+"`"+final)
	}
	if len(counts) == 0 {
		return errors.New("events holds no table with a MergeTree engine")
	}
	rows, err := admin.Query(ctx, strings.Join(counts, " UNION ALL ")+" FORMAT TabSeparated")
	if err != nil {
		return fmt.Errorf("count the rows of each table of events: %w", err)
	}
	read := 0
	for line := range strings.Lines(rows) {
		name, count, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		if !ok {
			return fmt.Errorf("the count of rows answered %q, want a table and its rows", line)
		}
		read++
		replica[AspectRows] = append(replica[AspectRows], normalized(name)+"\trows\t"+count)
	}
	if read != len(counts) {
		return fmt.Errorf("the count of rows answered %d lines for %d tables", read, len(counts))
	}
	return nil
}

// digestReplicaKeeper adds what Keeper holds of each replicated table of events: the table's and
// this replica's columns and metadata, this replica's metadata version, and the parts Keeper lists
// for this replica, as each partition's span of block numbers, which merges and mutations of the
// same blocks keep. A table that a refreshable view appends to gets a part at each refresh, on its
// own clock, so its parts are left out and the line says so.
func digestReplicaKeeper(ctx context.Context, admin *telemetry.Client, replica ReplicaDigest, refreshed map[string]bool) error {
	answer, err := admin.Query(ctx, "SELECT table, zookeeper_path, replica_path FROM system.replicas WHERE database = 'events' ORDER BY table FORMAT TabSeparated")
	if err != nil {
		return fmt.Errorf("list the replicated tables of events: %w", err)
	}
	type table struct{ name, path, replicaPath string }
	var tables []table
	byPath := map[string]string{}
	var paths []string
	for line := range strings.Lines(answer) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(fields) != 3 {
			return fmt.Errorf("system.replicas answered %q, want a table, its Keeper path and its replica's path", line)
		}
		tables = append(tables, table{fields[0], fields[1], fields[2]})
		byPath[fields[1]] = fields[0] + "\ttable"
		byPath[fields[2]] = fields[0] + "\treplica"
		byPath[fields[2]+"/parts"] = fields[0] + "\tparts"
		paths = append(paths, literal(fields[1]), literal(fields[2]), literal(fields[2]+"/parts"))
	}
	if len(tables) == 0 {
		return nil
	}
	// A part's node holds its binary header, which the digest does not read; the metadata nodes
	// hold text.
	nodes, err := admin.Query(ctx, "SELECT path, name, if(name IN ('columns', 'metadata', 'metadata_version'), value, '') FROM system.zookeeper WHERE path IN ("+strings.Join(paths, ", ")+") FORMAT TabSeparated")
	if err != nil {
		return fmt.Errorf("read the replicated tables' Keeper metadata: %w", err)
	}
	spans := map[string]map[string][2]uint64{}
	seen := map[string]bool{}
	for line := range strings.Lines(nodes) {
		fields := strings.SplitN(strings.TrimSuffix(line, "\n"), "\t", 3)
		if len(fields) != 3 {
			return fmt.Errorf("system.zookeeper answered %q, want a path, a name and a value", line)
		}
		owner, ok := byPath[fields[0]]
		if !ok {
			return fmt.Errorf("system.zookeeper answered a node of %s, which no replicated table of events has", fields[0])
		}
		name, kind, _ := strings.Cut(owner, "\t")
		switch {
		case kind == "parts":
			if refreshed[name] {
				continue
			}
			match := keeperPartName.FindStringSubmatch(fields[1])
			if match == nil {
				return fmt.Errorf("events.%s lists a part named %q in Keeper, which is no part name", name, fields[1])
			}
			low, _ := strconv.ParseUint(match[2], 10, 64)
			high, _ := strconv.ParseUint(match[3], 10, 64)
			if spans[name] == nil {
				spans[name] = map[string][2]uint64{}
			}
			span, ok := spans[name][match[1]]
			if !ok {
				span = [2]uint64{low, high}
			}
			spans[name][match[1]] = [2]uint64{min(span[0], low), max(span[1], high)}
		case slices.Contains(replicaKeeperKey, fields[1]) && (kind == "replica" || fields[1] != "metadata_version"):
			seen[name+"\t"+kind+"\t"+fields[1]] = true
			replica[AspectReplicaKeeper] = append(replica[AspectReplicaKeeper], normalized(name+"\t"+kind+" "+fields[1]+"\t"+fields[2]))
		}
	}
	for _, each := range tables {
		for _, kind := range []string{"table", "replica"} {
			for _, key := range replicaKeeperKey {
				if (kind == "replica" || key != "metadata_version") && !seen[each.name+"\t"+kind+"\t"+key] {
					return fmt.Errorf("no %s node %s of events.%s in Keeper", kind, key, each.name)
				}
			}
		}
		if refreshed[each.name] {
			replica[AspectReplicaKeeper] = append(replica[AspectReplicaKeeper], each.name+"\tparts\tnot compared: a refreshable view appends to it on its own clock")
			continue
		}
		partitions := spans[each.name]
		names := slices.Sorted(func(yield func(string) bool) {
			for partition := range partitions {
				if !yield(partition) {
					return
				}
			}
		})
		var listed []string
		for _, partition := range names {
			span := partitions[partition]
			listed = append(listed, fmt.Sprintf("%s %d-%d", partition, span[0], span[1]))
		}
		replica[AspectReplicaKeeper] = append(replica[AspectReplicaKeeper], each.name+"\tparts\t"+cmp.Or(strings.Join(listed, " "), "none"))
	}
	return nil
}

// Fingerprint is a short sha256 of lines, for a log line that names what a check compared.
func Fingerprint(lines []string) string {
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:6])
}

func literal(value string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
}

var quoteIdentifier = strings.NewReplacer(`\`, `\\`, "`", "\\`")
