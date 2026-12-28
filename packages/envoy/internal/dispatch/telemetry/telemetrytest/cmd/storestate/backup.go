package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const fixtureIDPrefix = "12e1370e-ac88-43ac-92f4-"
const fixtureDatabaseUUID = fixtureIDPrefix + "000000000001"
const fixtureDatabaseKeeperPath = "/clickhouse/databases/events_fixture"
const backupLocation = "File('backup')"

var createObject = regexp.MustCompile(`(?i)^(?:[[:space:]]|--[^\n]*\n|/\*(?s:.*?)\*/)*CREATE\s+(?:(?:OR\s+REPLACE\s+)?(?:TABLE|VIEW|MATERIALIZED\s+VIEW)\s+(?:IF\s+NOT\s+EXISTS\s+)?events\.[a-z_0-9]+|DATABASE\s+events)\b`)
var randomDatabasePath = regexp.MustCompile(`/clickhouse/databases/events_[0-9a-f]{32}`)
var backupTimestamp = regexp.MustCompile(`<timestamp>[^<]+</timestamp>`)

type fixtureIDs struct{ next atomic.Uint64 }

func (ids *fixtureIDs) pin(statement string) string {
	at := createObject.FindStringIndex(statement)
	if at == nil {
		return statement
	}
	head, tail := statement[:at[1]], statement[at[1]:]
	if strings.HasSuffix(head, "DATABASE events") {
		tail = randomDatabasePath.ReplaceAllString(tail, fixtureDatabaseKeeperPath)
	}
	if fields := strings.Fields(tail); len(fields) != 0 && strings.EqualFold(fields[0], "UUID") {
		return head + tail
	}
	return fmt.Sprintf("%s UUID '%s%012x'%s", head, fixtureIDPrefix, ids.next.Add(1), tail)
}

type fixtureTransport struct {
	*http.Transport
	ids fixtureIDs
}

func (t *fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodPost {
		return t.Transport.RoundTrip(r)
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if err := r.Body.Close(); err != nil {
		return nil, err
	}
	statement := t.ids.pin(string(data))
	r = r.Clone(r.Context())
	r.Body = io.NopCloser(strings.NewReader(statement))
	r.ContentLength = int64(len(statement))
	params := r.URL.Query()
	params.Set("database_replicated_allow_explicit_uuid", "3")
	r.URL.RawQuery = params.Encode()
	return t.Transport.RoundTrip(r)
}

func fixtureEndpoint(endpoint string) (string, func(), error) {
	target, err := url.Parse(endpoint)
	if err != nil {
		return "", nil, err
	}
	router := httputil.NewSingleHostReverseProxy(target)
	transport := &fixtureTransport{Transport: http.DefaultTransport.(*http.Transport).Clone()}
	router.Transport = transport
	proxy := httptest.NewServer(router)
	return proxy.URL, func() {
		proxy.Close()
		transport.CloseIdleConnections()
	}, nil
}

func normalizeBackup(data []byte) ([]byte, error) {
	if len(backupTimestamp.FindAllIndex(data, 2)) != 1 {
		return nil, fmt.Errorf("the ClickHouse backup must have exactly one timestamp")
	}
	return backupTimestamp.ReplaceAllLiteral(data, []byte(`<timestamp>2000-01-01 00:00:00</timestamp>`)), nil
}

const versionTable = "events.legion_schema_versions"
const timelineChanges = "timeline_changes"
const timelineChangeColumns = "project, issue_key, reconciled"

var freshSnapshots = []struct{ table, view string }{
	{"tree_fact_rows", "tree_fact_rows_refresh"},
	{"issue_blocker_wait_rows", "issue_blocker_wait_rows_refresh"},
	{"issue_blocked_by_edge_rows", "issue_blocked_by_edge_rows_refresh"},
}

type startup struct {
	Roles           []string
	Grants          []string
	Versions        string
	TimelineChanges string `json:",omitempty"`
	Refresh         []string
	Rows            []partCount
}

type partCount struct {
	Table string `json:"table"`
	Rows  uint64 `json:"row_count"`
}

func partRows(ctx context.Context, admin *telemetry.Client, tables []string) ([]partCount, error) {
	query := "SELECT table, sum(rows) AS row_count FROM system.parts WHERE database = 'events' AND active AND rows > 0"
	if len(tables) != 0 {
		names := make([]string, 0, len(tables))
		for _, table := range tables {
			names = append(names, literal(table))
		}
		query += " AND table IN (" + strings.Join(names, ",") + ")"
	}
	text, err := admin.Query(ctx, query+" GROUP BY table ORDER BY table FORMAT JSONEachRow")
	if err != nil {
		return nil, err
	}
	return decodeRows[partCount](text)
}

type storedColumnPart struct {
	Table  string `json:"table"`
	Part   string `json:"name"`
	Column string `json:"column"`
	Type   string `json:"type"`
	Rows   uint64 `json:"rows"`
}

func refuseExpiringRows(ctx context.Context, admin *telemetry.Client) error {
	tables, err := queryLines(ctx, admin, `SELECT DISTINCT p.table FROM system.parts AS p
		JOIN system.tables AS t ON t.database = p.database AND t.name = p.table
		WHERE p.database = 'events' AND p.active AND p.rows > 0 AND match(t.create_table_query, '\\bTTL\\b') ORDER BY p.table`)
	if err != nil {
		return fmt.Errorf("list the tables whose rows expire: %w", err)
	}
	if len(tables) != 0 {
		return fmt.Errorf("the backup would hold rows of events.%s, which a TTL deletes: a store from the cache can be older than the TTL, and its rows would go while a test runs. "+
			"Empty the table before the backup and fill it at each restore, as freshSnapshots and events.%s are", strings.Join(tables, ", events."), timelineChanges)
	}
	return nil
}

func checkStoredClocks(ctx context.Context, admin *telemetry.Client, expected []partCount, buildStart int64) error {
	text, err := admin.Query(ctx, `SELECT table, name, column, type, rows FROM system.parts_columns
		WHERE database = 'events' AND active AND rows > 0 ORDER BY table, column, type, name FORMAT JSONEachRow`)
	if err != nil {
		return fmt.Errorf("list physical columns for the fixture clock check: %w", err)
	}
	columns, err := decodeRows[storedColumnPart](text)
	if err != nil {
		return fmt.Errorf("decode physical columns for the fixture clock check: %w", err)
	}
	fence := fmt.Sprintf("toDateTime(%d, 'UTC')", buildStart)
	for _, table := range expected {
		if table.Table == timelineChanges {
			continue
		}
		end := 0
		for end < len(columns) && columns[end].Table == table.Table {
			end++
		}
		if err := checkTableClocks(ctx, admin, table, columns[:end], fence); err != nil {
			return err
		}
		columns = columns[end:]
	}
	if len(columns) != 0 {
		return fmt.Errorf("fixture clock check: events.%s has columns in active parts but no matching part count", columns[0].Table)
	}
	return nil
}

func checkTableClocks(ctx context.Context, admin *telemetry.Client, table partCount, columns []storedColumnPart, fence string) error {
	parts := make(map[string]uint64)
	for _, column := range columns {
		if column.Part == "" || column.Column == "" || column.Type == "" || column.Rows == 0 {
			return fmt.Errorf("fixture clock check: incomplete physical column metadata for events.%s.%s", table.Table, column.Column)
		}
		parts[column.Part] = column.Rows
	}
	var rows uint64
	for _, count := range parts {
		rows += count
	}
	if rows != table.Rows {
		return fmt.Errorf("fixture clock check: events.%s column catalogue covers %d rows, want %d active part rows", table.Table, rows, table.Rows)
	}

	selects := []string{"count()"}
	var checked []string
	for len(columns) != 0 {
		column := columns[0]
		end := 1
		for end < len(columns) && columns[end].Column == column.Column && columns[end].Type == column.Type {
			end++
		}
		predicate, err := storedClockPredicate(identifier(column.Column), column.Type, fence, 0)
		if err != nil {
			return fmt.Errorf("fixture clock check: events.%s.%s: %w", table.Table, column.Column, err)
		}
		if predicate != "" {
			if table.Table == "github_rate_stream_hours" && column.Column == "first_previous_read_at" &&
				column.Type == "SimpleAggregateFunction(min, DateTime64(9, 'UTC'))" {
				predicate += " AND " + identifier(column.Column) + " != toDateTime64('2105-12-31 00:00:00', 9, 'UTC')"
			}
			if end != len(parts) {
				names := make([]string, 0, end)
				for _, part := range columns[:end] {
					names = append(names, literal(part.Part))
				}
				predicate = "_part IN (" + strings.Join(names, ", ") + ") AND (" + predicate + ")"
			}
			selects = append(selects, "countIf("+predicate+")")
			checked = append(checked, column.Column)
		}
		columns = columns[end:]
	}
	if len(checked) == 0 {
		return nil
	}
	text, err := admin.Query(ctx, "SELECT "+strings.Join(selects, ", ")+" FROM events."+identifier(table.Table)+
		" SETTINGS optimize_use_projections = 0, apply_deleted_mask = 0 FORMAT JSONCompactEachRow")
	if err != nil {
		return fmt.Errorf("scan events.%s for fixture clock values in %v: %w", table.Table, checked, err)
	}
	counts, err := decodeRows[[]uint64](text)
	if err != nil {
		return fmt.Errorf("decode fixture clock counts for events.%s: %w", table.Table, err)
	}
	if len(counts) != 1 || len(counts[0]) != len(selects) {
		return fmt.Errorf("fixture clock check: events.%s did not return one count per check and a row count", table.Table)
	}
	if counts[0][0] != table.Rows {
		return fmt.Errorf("fixture clock check: events.%s scan read %d rows, want %d active part rows", table.Table, counts[0][0], table.Rows)
	}
	for i, name := range checked {
		if count := counts[0][i+1]; count != 0 {
			return fmt.Errorf("fixture clock check: events.%s.%s has %d rows with timestamps at or after the build-start fence", table.Table, name, count)
		}
	}
	return nil
}

const typeQuoted = "'(?:[^'\\\\]|\\\\.)*'|`(?:[^`\\\\]|\\\\.)*`|\"(?:[^\"\\\\]|\\\\.)*\""

var typeDelimiter = regexp.MustCompile(typeQuoted + `|[(),]`)
var tupleMemberName = regexp.MustCompile(`^(?:[[:word:]]+|` + typeQuoted + `) `)
var dateType = regexp.MustCompile(typeQuoted + `|\b(DateTime64|DateTime|Date32|Date)\b`)

func storedClockPredicate(value, typ, fence string, depth int) (string, error) {
	if !strings.Contains(typ, "Date") {
		return "", nil
	}
	base, args, _ := strings.Cut(typ, "(")
	args = strings.TrimSuffix(args, ")")
	switch base {
	case "DateTime", "DateTime64":
		return "ifNull(" + value + " >= " + fence + ", 0)", nil
	case "Date", "Date32":
		return "ifNull(" + value + " >= toDate32(" + fence + "), 0)", nil
	case "Nullable", "LowCardinality":
		return storedClockPredicate(value, args, fence, depth)
	case "SimpleAggregateFunction":
		types := splitTupleTypes(args)
		if len(types) != 2 {
			return "", fmt.Errorf("cannot inspect timestamps in stored type %s", typ)
		}
		return storedClockPredicate(value, types[1], fence, depth)
	case "Array":
		element := fmt.Sprintf("v%d", depth)
		predicate, err := storedClockPredicate(element, args, fence, depth+1)
		if err != nil || predicate == "" {
			return predicate, err
		}
		return "arrayExists(" + element + " -> " + predicate + ", " + value + ")", nil
	case "Tuple":
		var predicates []string
		for i, member := range splitTupleTypes(args) {
			member = strings.TrimPrefix(member, tupleMemberName.FindString(member))
			predicate, err := storedClockPredicate(fmt.Sprintf("tupleElement(%s, %d)", value, i+1), member, fence, depth)
			if err != nil {
				return "", err
			}
			if predicate != "" {
				predicates = append(predicates, predicate)
			}
		}
		return strings.Join(predicates, " OR "), nil
	case "AggregateFunction":
		switch args {
		case "argMax, Tuple(DateTime64(9, 'UTC'), UInt8), UInt64":
			return storedClockPredicate("finalizeAggregation("+value+")", "Tuple(DateTime64(9, 'UTC'), UInt8)", fence, depth)
		case "argMax, UInt8, DateTime64(9, 'UTC')":
			atFence := "CAST(" + fence + " AS DateTime64(9, 'UTC'))"
			compare := func(marker string) string {
				return "finalizeAggregation(arrayReduce('argMaxMergeState', [" + value +
					", initializeAggregation('argMaxState', toUInt8(" + marker + "), " + atFence + ")])) != " + marker
			}
			return "(" + compare("0") + " OR " + compare("1") + ")", nil
		}
		finalized := "finalizeAggregation(" + value + ")"
		if types := splitTupleTypes(args); len(types) == 2 {
			switch types[0] {
			case "any", "min", "max", "groupUniqArrayArray":
				return storedClockPredicate(finalized, types[1], fence, depth)
			case "groupUniqArray":
				return storedClockPredicate(finalized, "Array("+types[1]+")", fence, depth)
			}
		}
		fallthrough
	default:
		for _, match := range dateType.FindAllStringSubmatchIndex(typ, -1) {
			if match[2] >= 0 {
				return "", fmt.Errorf("cannot inspect timestamps in stored type %s", typ)
			}
		}
		return "", nil
	}
}

func splitTupleTypes(args string) []string {
	var types []string
	start, depth := 0, 0
	for _, token := range typeDelimiter.FindAllStringIndex(args, -1) {
		switch args[token[0]:token[1]] {
		case "(":
			depth++
		case ")":
			depth--
		case ",":
			if depth == 0 {
				types = append(types, strings.TrimSpace(args[start:token[0]]))
				start = token[1]
			}
		}
	}
	return append(types, strings.TrimSpace(args[start:]))
}

var quoteIdentifier = strings.NewReplacer(`\`, `\\`, "`", "\\`")

func identifier(name string) string {
	return "`" + quoteIdentifier.Replace(name) + "`"
}

func prepareBackup(ctx context.Context, admin *telemetry.Client) (startup, error) {
	var boot startup
	roles := []string{telemetry.RoleReader, telemetry.RoleDispatchReader, telemetry.RoleBusWriter}
	for _, role := range roles {
		definition, err := queryLines(ctx, admin, "SHOW CREATE ROLE "+role)
		if err != nil {
			return boot, err
		}
		if len(definition) != 1 {
			return boot, fmt.Errorf("expected one definition for role %s, got %d", role, len(definition))
		}
		boot.Roles = append(boot.Roles, definition[0])
	}
	for _, principal := range append(roles, telemetrytest.Schema.User) {
		grants, err := queryLines(ctx, admin, "SHOW GRANTS FOR "+principal)
		if err != nil {
			return boot, err
		}
		slices.Sort(grants)
		boot.Grants = append(boot.Grants, grants...)
	}
	rows, err := admin.Query(ctx, "SELECT version, name, checksum, applied_checksum, YYYYMMDDhhmmssToDateTime64(version, 3, 'UTC') AS applied_at FROM "+versionTable+" FINAL ORDER BY version FORMAT JSONEachRow")
	if err != nil {
		return boot, err
	}
	if rows == "" {
		return boot, fmt.Errorf("the migrated store records no schema versions")
	}
	boot.Versions = "INSERT INTO events.legion_schema_versions (version, name, checksum, applied_checksum, applied_at) FORMAT JSONEachRow\n" + rows
	if err := admin.Exec(ctx, "TRUNCATE TABLE "+versionTable+" SYNC"); err != nil {
		return boot, err
	}
	for _, snapshot := range freshSnapshots {
		present, err := admin.Query(ctx, "EXISTS TABLE events."+snapshot.view+" FORMAT TabSeparated")
		if err != nil {
			return boot, err
		}
		if present == "1\n" {
			boot.Refresh = append(boot.Refresh, "events."+snapshot.view)
			if err := admin.Exec(ctx, "TRUNCATE TABLE events."+snapshot.table+" SYNC"); err != nil {
				return boot, err
			}
		}
	}
	if err := admin.Exec(ctx, "SYSTEM STOP MERGES"); err != nil {
		return boot, err
	}
	return boot, nil
}

func writeBackup(ctx context.Context, admin *telemetry.Client, out string, boot startup, buildStart int64) error {
	identity, err := admin.Query(ctx, `SELECT d.engine, toString(d.uuid), r.zookeeper_path
		FROM system.databases AS d LEFT JOIN system.database_replicas AS r ON d.name = r.database
		WHERE d.name = 'events' FORMAT TabSeparated`)
	if err != nil {
		return fmt.Errorf("read events database identity: %w", err)
	}
	wantIdentity := "Replicated\t" + fixtureDatabaseUUID + "\t" + fixtureDatabaseKeeperPath + "\n"
	if identity != wantIdentity {
		return fmt.Errorf("unpinned events database identity: engine, UUID and Keeper path are %q, want %q", identity, wantIdentity)
	}
	unknown, err := admin.Query(ctx, "SELECT name FROM system.tables WHERE database = 'events' AND NOT startsWith(toString(uuid), '"+fixtureIDPrefix+"') ORDER BY name FORMAT TabSeparated")
	if err != nil {
		return err
	}
	if unknown != "" {
		return fmt.Errorf("tables with unpinned fixture identities: %s", unknown)
	}
	rows, err := partRows(ctx, admin, nil)
	if err != nil {
		return err
	}
	boot.Rows = rows
	if slices.ContainsFunc(rows, func(row partCount) bool { return row.Table == timelineChanges }) {
		logicalRows, err := admin.Query(ctx, "SELECT "+timelineChangeColumns+" FROM events."+timelineChanges+
			" ORDER BY "+timelineChangeColumns+" FORMAT TabSeparated")
		if err != nil {
			return err
		}
		if logicalRows == "" {
			return fmt.Errorf("the ClickHouse fixture found timeline parts but exported no changes")
		}
		boot.TimelineChanges = "INSERT INTO events.timeline_changes (project, issue_key, reconciled) FORMAT TabSeparated\n" + logicalRows
		if err := admin.Exec(ctx, "TRUNCATE TABLE events."+timelineChanges+" SYNC"); err != nil {
			return err
		}
	}
	if err := refuseExpiringRows(ctx, admin); err != nil {
		return err
	}
	if err := checkStoredClocks(ctx, admin, rows, buildStart); err != nil {
		return err
	}
	if err := admin.Exec(ctx, "BACKUP DATABASE events TO "+backupLocation+" SETTINGS id = 'storestate', backup_uuid = '"+fixtureIDPrefix+"000000000000'"); err != nil {
		return err
	}
	manifest := filepath.Join(out, "backup", ".backup")
	data, err := os.ReadFile(manifest)
	if err != nil {
		return err
	}
	data, err = normalizeBackup(data)
	if err != nil {
		return err
	}
	if err := os.WriteFile(manifest, data, 0o644); err != nil {
		return err
	}
	encoded, err := json.Marshal(boot)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, "startup.json"), encoded, 0o644)
}

func restoreBackup(ctx context.Context, endpoint, dir string) (err error) {
	data, err := os.ReadFile(filepath.Join(dir, "startup.json"))
	if err != nil {
		return err
	}
	var boot startup
	if err := json.Unmarshal(data, &boot); err != nil {
		return err
	}
	admin := telemetry.NewClient(endpoint, telemetrytest.Admin)
	if err := admin.Exec(ctx, "CREATE USER "+telemetrytest.Schema.User+" IDENTIFIED WITH sha256_password BY "+literal(telemetrytest.Schema.Password)); err != nil {
		return err
	}
	for _, statement := range append(boot.Roles, boot.Grants...) {
		if err := admin.Exec(ctx, statement); err != nil {
			return err
		}
	}
	if len(boot.Rows) != 0 {
		if err := admin.Exec(ctx, "SYSTEM STOP MERGES ON VOLUME default.default"); err != nil {
			return fmt.Errorf("pause merges during fixture restore: %w", err)
		}
		defer func() {
			if resumeErr := admin.Exec(ctx, "SYSTEM START MERGES ON VOLUME default.default"); resumeErr != nil {
				err = errors.Join(err, fmt.Errorf("resume merges after fixture restore: %w", resumeErr))
			}
		}()
	}
	if err := admin.Exec(ctx, "RESTORE DATABASE events FROM "+backupLocation); err != nil {
		return err
	}
	if boot.TimelineChanges != "" {
		if err := admin.Exec(ctx, boot.TimelineChanges); err != nil {
			return err
		}
	}
	if len(boot.Rows) != 0 {
		tables := make([]string, 0, len(boot.Rows))
		for _, table := range boot.Rows {
			tables = append(tables, table.Table)
		}
		rows, err := partRows(ctx, admin, tables)
		if err != nil {
			return err
		}
		if !slices.Equal(rows, boot.Rows) {
			return fmt.Errorf("restored ClickHouse fixture rows %v, want %v", rows, boot.Rows)
		}
	}
	statements := []string{boot.Versions, "SYSTEM START VIEWS"}
	for _, view := range boot.Refresh {
		statements = append(statements, "SYSTEM REFRESH VIEW "+view)
	}
	for _, view := range boot.Refresh {
		statements = append(statements, "SYSTEM WAIT VIEW "+view)
	}
	for _, statement := range statements {
		if err := admin.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func queryLines(ctx context.Context, admin *telemetry.Client, statement string) ([]string, error) {
	text, err := admin.Query(ctx, statement+" FORMAT JSONCompactEachRow")
	if err != nil {
		return nil, err
	}
	rows, err := decodeRows[[]string](text)
	if err != nil {
		return nil, err
	}
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		if len(row) != 1 {
			return nil, fmt.Errorf("%s returned %d columns, want one", statement, len(row))
		}
		lines = append(lines, row[0])
	}
	return lines, nil
}

func decodeRows[T any](text string) ([]T, error) {
	decoder := json.NewDecoder(strings.NewReader(text))
	var rows []T
	for {
		var row T
		err := decoder.Decode(&row)
		if err == io.EOF {
			return rows, nil
		}
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
}

func literal(value string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
}
