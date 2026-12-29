package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// RetryInterval is the pause between two runs of the migrations that did not apply them all: a
// ClickHouse that is down or refuses a statement costs Dispatch nothing but its event store, so
// the boot goes on serving and tries again at this pace rather than hold the boot or ask
// ClickHouse every few seconds.
const RetryInterval = 5 * time.Minute

// Config is ClickHouse as Dispatch's server reaches it (DISPATCH_CLICKHOUSE_*): for the schema, and
// for the reads of the numbers it shows. A Config with no URL is a deployment without ClickHouse.
type Config struct {
	// URL is the base URL of ClickHouse's HTTP interface.
	URL string
	// Schema is the login the migrations run as.
	Schema Login
	// Read is the login Dispatch's reads of the views run as (Reader), a user of the role
	// legion_dispatch_reader; with no user, Dispatch reads no view and shows no flow number.
	Read                 Login
	ExactExperimentHours bool
}

// Enabled reports whether the deployment configures ClickHouse.
func (c Config) Enabled() bool { return c.URL != "" }

// Reads reports whether Dispatch reads the views: the deployment configures ClickHouse and a read
// login.
func (c Config) Reads() bool { return c.URL != "" && c.Read.User != "" }

// The log lines of a run: the store at the embedded set's newest version; the boot snapshot of
// each project's visibility stored; a run whose migrations did not all apply, and one whose
// migrations applied and whose snapshot did not, each of which says Dispatch serves on.
// DISPATCH_CLICKHOUSE_URL's description (cmd/dispatch/settings_clickhouse.go) quotes FailedLine
// word for word, and Dispatch's boot test reads SnapshotLine.
const (
	currentLine        = "dispatch: the ClickHouse event store is at its newest migration"
	SnapshotLine       = "dispatch: the ClickHouse event store holds each project's visibility as of this boot"
	FailedLine         = "dispatch: the ClickHouse migrations did not all apply; Dispatch serves without the event store and tries again"
	SnapshotFailedLine = "dispatch: the ClickHouse event store holds no snapshot of each project's visibility; Dispatch serves on and tries again"
)

// Visibility is one project's visibility as Dispatch's boot reads it: the project's key, public or
// private, and EventID, the id of the newest of the project's events that state its visibility
// (project.created, project.access_changed) the read saw, 0 for none. A project's events of
// visibility are in commit order, since each write of it takes the project's lock before it takes
// its event's id, so a change the read did not see carries an id above EventID and outranks the
// snapshot in events.project_visibility. Repositories are the project's GitHub repositories as
// Dispatch counts them, its default repository and each repository one of its issues names,
// `owner/name` in lower case, by which the store keeps a private project's GitHub and CI rows from
// legion_reader.
type Visibility struct {
	Project, Visibility string
	EventID             uint64
	Repositories        []string
}

// Run applies the migrations through lock until a run applies every one (Migrate), then stores
// what snapshot reads, each project's visibility as of this boot, as a snapshot row of
// events.project_visibility (StoreSnapshot); a run whose migrations, snapshot read or insert fails
// pauses retry on clk and runs again, and Run returns what it stored once a run does both, or nil
// when ctx ends first.
// Dispatch's server starts it in the background, a step-off server once its Postgres migrations
// have run and a step-on server once its readiness gate has opened, so a ClickHouse that is down,
// slow or refusing never stops the boot or holds readiness: each failed run is one ERROR
// line, FailedLine where the migrations did not all apply and SnapshotFailedLine where only the
// snapshot failed, and everything else serves.
func Run(ctx context.Context, cfg Config, lock Lock, snapshot func(context.Context) ([]Visibility, error), clk clock.Clock, retry time.Duration) *Snapshot {
	client := NewClient(cfg.URL, cfg.Schema)
	for {
		applied, err := Migrate(ctx, client, lock)
		failed := FailedLine
		if err == nil {
			slog.Info(currentLine, "applied", applied)
			failed = SnapshotFailedLine
			var projects []Visibility
			if projects, err = snapshot(ctx); err != nil {
				err = fmt.Errorf("read each project's visibility: %w", err)
			} else if err = StoreSnapshot(ctx, client, projects); err == nil {
				slog.Info(SnapshotLine, "projects", len(projects))
				stored := &Snapshot{client: client, rows: make(map[string]Visibility, len(projects))}
				for _, project := range projects {
					stored.rows[project.Project] = project
				}
				return stored
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		slog.Error(failed, "applied", applied, "retry", retry.String(), "error", err)
		if clk.Sleep(ctx, retry) != nil {
			return nil
		}
	}
}

type Snapshot struct {
	client *Client
	rows   map[string]Visibility
}

func (s *Snapshot) Update(ctx context.Context, current []Visibility) (int, error) {
	var changed []Visibility
	for _, project := range current {
		stored, known := s.rows[project.Project]
		project.EventID = max(project.EventID, stored.EventID)
		if known && project.EventID == stored.EventID && project.Visibility == stored.Visibility && slices.Equal(project.Repositories, stored.Repositories) {
			continue
		}
		changed = append(changed, project)
	}
	if err := StoreSnapshot(ctx, s.client, changed); err != nil {
		return 0, err
	}
	for _, project := range changed {
		s.rows[project.Project] = project
	}
	return len(changed), nil
}

// snapshotRow is one row of events.project_visibility as StoreSnapshot inserts it. Repositories is
// never null: ClickHouse takes an Array column from JSON's array alone.
type snapshotRow struct {
	ProjectKey   string   `json:"project_key"`
	Visibility   string   `json:"visibility"`
	EventID      uint64   `json:"event_id"`
	IsSnapshot   uint8    `json:"is_snapshot"`
	Repositories []string `json:"repositories"`
}

// StoreSnapshot inserts projects into events.project_visibility as snapshot rows (is_snapshot 1),
// each with its repositories, in one insert; none is no insert.
func StoreSnapshot(ctx context.Context, client *Client, projects []Visibility) error {
	if len(projects) == 0 {
		return nil
	}
	var rows strings.Builder
	for _, project := range projects {
		repositories := project.Repositories
		if repositories == nil {
			repositories = []string{}
		}
		row, err := json.Marshal(snapshotRow{ProjectKey: project.Project, Visibility: project.Visibility, EventID: project.EventID, IsSnapshot: 1,
			Repositories: repositories})
		if err != nil {
			return err
		}
		rows.Write(row)
		rows.WriteByte('\n')
	}
	if err := client.Exec(ctx, "INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories) FORMAT JSONEachRow\n"+rows.String()); err != nil {
		return fmt.Errorf("store each project's visibility: %w", err)
	}
	return nil
}
