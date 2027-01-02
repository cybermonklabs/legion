package storeshape

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/eventstoreaccess"
)

const FreshFile = "fresh-shape.json"

var anyUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

var fixtureSyncSettings = []string{"fsync_after_insert", "fsync_part_directory"}

func Read(ctx context.Context, admin *eventstoreaccess.Client) (map[string]string, error) {
	q := func(statement string) (string, error) {
		answer, err := admin.Query(ctx, statement)
		if err != nil {
			return "", fmt.Errorf("read the store's shape: %s: %w", statement, err)
		}
		return strings.TrimSpace(answer), nil
	}
	views, err := q("SELECT view FROM system.view_refreshes WHERE database = 'events' ORDER BY view")
	if err != nil {
		return nil, err
	}
	for _, view := range strings.Fields(views) {
		if _, err := q("SYSTEM WAIT VIEW events.`" + view + "`"); err != nil {
			return nil, err
		}
	}
	engine, err := q("SELECT engine FROM system.databases WHERE name = 'events'")
	if err != nil {
		return nil, err
	}
	shape := map[string]string{"database": engine}
	snapshots, err := q("SELECT table FROM system.columns WHERE database = 'events' AND name IN ('snapshot_at', 'snapshot_id', 'snapshot_rows') GROUP BY table HAVING count() = 3 ORDER BY table")
	if err != nil {
		return nil, err
	}
	snapshotTables := strings.Fields(snapshots)
	if len(snapshotTables) == 0 {
		return nil, fmt.Errorf("the store holds no table of snapshots")
	}
	tables, err := q("SELECT name, engine, ifNull(total_rows, 0), replaceRegexpAll(create_table_query, '[[:space:]]+', ' ') FROM system.tables WHERE database = 'events' ORDER BY name FORMAT TSVRaw")
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(tables, "\n") {
		fields := strings.SplitN(line, "\t", 4)
		if len(fields) != 4 {
			return nil, fmt.Errorf("a row of system.tables is not a name, an engine, a row count and a statement: %q", line)
		}
		name, engine, rows, create := fields[0], fields[1], fields[2], fields[3]
		shape["table "+name] = engine + "\t" + withoutSyncSettings(anyUUID.ReplaceAllString(create, "<uuid>"))
		table := "events.`" + name + "`"
		var read string
		switch {
		case rows == "0":
			continue
		case name == "legion_schema_versions":
			read, err = q("SELECT * EXCEPT applied_at FROM " + table + " FINAL")
			read = sortedLines(read)
		case slices.Contains(snapshotTables, name):
			read, err = q("SELECT toString(snapshot_id), * EXCEPT (snapshot_at, snapshot_id) FROM " + table +
				" WHERE (snapshot_at, toString(snapshot_id)) = (SELECT argMax((snapshot_at, toString(snapshot_id)), (snapshot_at, snapshot_id))" +
				" FROM (SELECT snapshot_at, snapshot_id FROM " + table + " GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows)))")
			read = snapshotContents(read)
		default:
			read, err = q("SELECT * FROM " + table)
			read = sortedLines(read)
		}
		if err != nil {
			return nil, err
		}
		shape["rows "+name] = read
	}
	roles, err := q("SELECT name FROM system.roles ORDER BY name")
	if err != nil {
		return nil, err
	}
	for _, role := range strings.Fields(roles) {
		create, err := q("SHOW CREATE ROLE `" + role + "`")
		if err != nil {
			return nil, err
		}
		grants, err := q("SHOW GRANTS FOR `" + role + "`")
		if err != nil {
			return nil, err
		}
		shape["role "+role] = create
		shape["grants "+role] = sortedLines(grants)
	}
	for _, key := range []string{"rows legion_schema_versions", "grants " + eventstoreaccess.RoleReader} {
		if _, ok := shape[key]; !ok {
			return nil, fmt.Errorf("the store's shape lacks %q, which the migrations make", key)
		}
	}
	return shape, nil
}

func Differences(got, want map[string]string) []string {
	keys := slices.Sorted(maps.Keys(want))
	for key := range got {
		if _, ok := want[key]; !ok {
			keys = append(keys, key)
		}
	}
	var differences []string
	for _, key := range keys {
		g, inGot := got[key]
		w, inWant := want[key]
		if inGot && inWant && g == w {
			continue
		}
		differences = append(differences, fmt.Sprintf("%s differs (in this store: %t, in a fresh migration: %t):\n  this store:         %.1000s\n  a fresh migration:  %.1000s", key, inGot, inWant, g, w))
	}
	return differences
}

func withoutSyncSettings(create string) string {
	at := strings.LastIndex(create, " SETTINGS ")
	if at < 0 {
		return create
	}
	head, tail, comment := create[:at], create[at+len(" SETTINGS "):], ""
	if i := strings.Index(tail, " COMMENT "); i >= 0 {
		tail, comment = tail[:i], tail[i:]
	}
	kept := slices.DeleteFunc(strings.Split(tail, ", "), func(setting string) bool {
		name, _, _ := strings.Cut(setting, " = ")
		return slices.Contains(fixtureSyncSettings, name)
	})
	if len(kept) == 0 {
		return head + comment
	}
	return head + " SETTINGS " + strings.Join(kept, ", ") + comment
}

func sortedLines(text string) string {
	lines := strings.Split(text, "\n")
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func snapshotContents(text string) string {
	snapshots := map[string][]string{}
	for _, line := range strings.Split(text, "\n") {
		id, row, _ := strings.Cut(line, "\t")
		snapshots[id] = append(snapshots[id], row)
	}
	var contents []string
	for _, rows := range snapshots {
		slices.Sort(rows)
		contents = append(contents, strings.Join(rows, "\n"))
	}
	slices.Sort(contents)
	return strings.Join(slices.Compact(contents), "\n--\n")
}
