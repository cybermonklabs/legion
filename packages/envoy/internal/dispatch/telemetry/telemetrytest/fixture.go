package telemetrytest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/eventstoreaccess"
)

// FixtureBackup is where a prebuilt store's backup lies, under the backups allowed_path of the
// server that restores it (bazel/clickhouse/run-clickhouse.sh sets that path to the fixture).
const FixtureBackup = "File('backup')"

// FixtureStartup is the startup.json of a prebuilt store (cmd/storestate): what its backup does
// not carry, and what the restore checks.
type FixtureStartup struct {
	Roles           []string
	Grants          []string
	Versions        string
	TimelineChanges string `json:",omitempty"`
	Refresh         []string
	Rows            []PartCount
}

type PartCount struct {
	Table string `json:"table"`
	Rows  uint64 `json:"row_count"`
}

// PartRows counts the rows in the active parts of the events tables, or of tables when it names any.
func PartRows(ctx context.Context, admin *eventstoreaccess.Client, tables []string) ([]PartCount, error) {
	query := "SELECT table, sum(rows) AS row_count FROM system.parts WHERE database = 'events' AND active AND rows > 0"
	if len(tables) != 0 {
		names := make([]string, 0, len(tables))
		for _, table := range tables {
			names = append(names, quote(table))
		}
		query += " AND table IN (" + strings.Join(names, ",") + ")"
	}
	text, err := admin.Query(ctx, query+" GROUP BY table ORDER BY table FORMAT JSONEachRow")
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	var rows []PartCount
	for {
		var row PartCount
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

// RestoreFixture restores the prebuilt store in dir into the server at endpoint, which holds no
// events database and none of the store's logins and roles, and starts the store's refreshable
// views.
func RestoreFixture(ctx context.Context, endpoint, dir string) error {
	return restoreFixture(ctx, endpoint, dir, false)
}

// RestoreHeldFixture restores the prebuilt store as RestoreFixture does, into a server that holds
// its refreshable views from its start (stop_refreshable_materialized_views_on_startup, which
// bazel/clickhouse/run-clickhouse.sh sets for CLICKHOUSE_HOLD_VIEWS=1), and starts none of them:
// there the restore creates every view held. It runs each of the store's snapshot views
// (FixtureStartup.Refresh) once, as it starts it, and holds it again, so that their snapshots are
// there before use, and it fails unless every view of the store is held at its end. A case then
// starts each view it refreshes.
func RestoreHeldFixture(ctx context.Context, endpoint, dir string) error {
	return restoreFixture(ctx, endpoint, dir, true)
}

func restoreFixture(ctx context.Context, endpoint, dir string, held bool) (err error) {
	data, err := os.ReadFile(filepath.Join(dir, "startup.json"))
	if err != nil {
		return err
	}
	var boot FixtureStartup
	if err := json.Unmarshal(data, &boot); err != nil {
		return err
	}
	admin := eventstoreaccess.NewClient(endpoint, Admin)
	if err := admin.Exec(ctx, "CREATE USER "+Schema.User+" IDENTIFIED WITH sha256_password BY "+quote(Schema.Password)); err != nil {
		return err
	}
	grants, err := grantsByGrantee(boot.Grants)
	if err != nil {
		return err
	}
	for _, statement := range append(boot.Roles, grants...) {
		if err := admin.Exec(ctx, statement); err != nil {
			return err
		}
	}
	if err := checkGrants(ctx, admin, boot.Grants); err != nil {
		return err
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
	if err := admin.Exec(ctx, "RESTORE DATABASE events FROM "+FixtureBackup); err != nil {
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
		rows, err := PartRows(ctx, admin, tables)
		if err != nil {
			return err
		}
		if !slices.Equal(rows, boot.Rows) {
			return fmt.Errorf("restored ClickHouse fixture rows %v, want %v", rows, boot.Rows)
		}
	}
	statements := []string{boot.Versions}
	each := func(statement string) {
		for _, view := range boot.Refresh {
			statements = append(statements, statement+" "+view)
		}
	}
	if held {
		// A held view keeps a refresh asked of it until it starts, and runs that refresh as it starts.
		each("SYSTEM REFRESH VIEW")
		each("SYSTEM START VIEW")
		each("SYSTEM WAIT VIEW")
		each("SYSTEM STOP VIEW")
	} else {
		statements = append(statements, "SYSTEM START VIEWS")
		each("SYSTEM REFRESH VIEW")
		each("SYSTEM WAIT VIEW")
	}
	for _, statement := range statements {
		if err := admin.Exec(ctx, statement); err != nil {
			return err
		}
	}
	if held {
		return awaitHeldViews(ctx, admin)
	}
	return nil
}

var grantForm = regexp.MustCompile(`^GRANT (.+ ON \S+) TO (\w+(?: WITH GRANT OPTION)?)$`)

func grantsByGrantee(grants []string) ([]string, error) {
	var grantees []string
	elements := map[string][]string{}
	for _, grant := range grants {
		match := grantForm.FindStringSubmatch(grant)
		if match == nil {
			return nil, fmt.Errorf("a grant of the fixture is not GRANT <privileges> ON <object> TO <grantee>: %q", grant)
		}
		if _, ok := elements[match[2]]; !ok {
			grantees = append(grantees, match[2])
		}
		elements[match[2]] = append(elements[match[2]], match[1])
	}
	statements := make([]string, 0, len(grantees))
	for _, grantee := range grantees {
		if grantee == "legion_reader" {
			elements[grantee] = elements[grantee][:len(elements[grantee])-1]
		}
		statements = append(statements, "GRANT "+strings.Join(elements[grantee], ", ")+" TO "+grantee)
	}
	return statements, nil
}

func checkGrants(ctx context.Context, admin *eventstoreaccess.Client, want []string) error {
	var grantees []string
	wanted := map[string][]string{}
	for _, grant := range want {
		grantee := strings.TrimSuffix(grantForm.FindStringSubmatch(grant)[2], " WITH GRANT OPTION")
		if _, ok := wanted[grantee]; !ok {
			grantees = append(grantees, grantee)
		}
		wanted[grantee] = append(wanted[grantee], grant)
	}
	for _, grantee := range grantees {
		text, err := admin.Query(ctx, "SHOW GRANTS FOR "+grantee+" FORMAT JSONCompactEachRow")
		if err != nil {
			return err
		}
		var got []string
		decoder := json.NewDecoder(strings.NewReader(text))
		for {
			var row []string
			err := decoder.Decode(&row)
			if err == io.EOF {
				break
			}
			if err != nil {
				return fmt.Errorf("SHOW GRANTS FOR %s: %w", grantee, err)
			}
			if len(row) != 1 {
				return fmt.Errorf("SHOW GRANTS FOR %s gave a row of %d columns, want one", grantee, len(row))
			}
			got = append(got, row[0])
		}
		slices.Sort(got)
		slices.Sort(wanted[grantee])
		if !slices.Equal(got, wanted[grantee]) {
			return fmt.Errorf("the restored grants of %s are %q, want the fixture's %q", grantee, got, wanted[grantee])
		}
	}
	return nil
}

const heldViewsWithin = 10 * time.Second

func awaitHeldViews(ctx context.Context, admin *eventstoreaccess.Client) error {
	within, cancel := context.WithTimeout(ctx, heldViewsWithin)
	defer cancel()
	again := time.NewTicker(10 * time.Millisecond)
	defer again.Stop()
	last := "none"
	for {
		running, err := admin.Query(within, "SELECT view, status FROM system.view_refreshes WHERE database = 'events' AND status != 'Disabled' FORMAT TabSeparated")
		if err == nil {
			if running = strings.TrimSpace(running); running == "" {
				return nil
			}
			last = running
			select {
			case <-again.C:
				continue
			case <-within.Done():
				err = within.Err()
			}
		}
		return fmt.Errorf("wait at most %s after their stop for the restored store's refreshable views to be held, as a server that holds them from its start (stop_refreshable_materialized_views_on_startup) has them: views not held at the last answer: %q: %w", heldViewsWithin, last, err)
	}
}
