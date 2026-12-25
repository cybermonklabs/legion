package main

import (
	"context"
	"encoding/json"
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
		tail = randomDatabasePath.ReplaceAllString(tail, "/clickhouse/databases/events_fixture")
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
const versionColumns = "version, name, checksum, applied_checksum, applied_at"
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

func prepareBackup(ctx context.Context, admin *telemetry.Client) (startup, error) {
	var boot startup
	unknown, err := admin.Query(ctx, "SELECT name FROM system.tables WHERE database = 'events' AND NOT startsWith(toString(uuid), '"+fixtureIDPrefix+"') ORDER BY name FORMAT TabSeparated")
	if err != nil {
		return boot, err
	}
	if unknown != "" {
		return boot, fmt.Errorf("tables with unpinned fixture identities: %s", unknown)
	}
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
	boot.Versions = "INSERT INTO " + versionTable + " (" + versionColumns + ") FORMAT JSONEachRow\n" + rows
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

func writeBackup(ctx context.Context, admin *telemetry.Client, out string, boot startup) error {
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
		boot.TimelineChanges = "INSERT INTO events." + timelineChanges + " (" + timelineChangeColumns + ") FORMAT TabSeparated\n" + logicalRows
		if err := admin.Exec(ctx, "TRUNCATE TABLE events."+timelineChanges+" SYNC"); err != nil {
			return err
		}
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

func restoreBackup(ctx context.Context, endpoint, dir string) error {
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
