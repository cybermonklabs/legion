package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

const RetryInterval = 5 * time.Minute

type Config struct {
	// URL is the base URL of ClickHouse's HTTP interface.
	URL string
	// Schema is the login the migrations run as.
	Schema Login
	// Read is the login Dispatch's reads of the views run as (Reader), a user of the role
	// legion_dispatch_reader; with no user, Dispatch reads no view and shows no flow number.
	Read Login
}

func (c Config) Enabled() bool { return c.URL != "" }

func (c Config) Reads() bool { return c.URL != "" && c.Read.User != "" }

const (
	currentLine        = "dispatch: the ClickHouse event store is at its newest migration"
	SnapshotLine       = "dispatch: the ClickHouse event store holds each project's visibility as of this boot"
	FailedLine         = "dispatch: the ClickHouse migrations did not all apply; Dispatch serves without the event store and tries again"
	SnapshotFailedLine = "dispatch: the ClickHouse event store holds no snapshot of each project's visibility; Dispatch serves on and tries again"
)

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

type snapshotRow struct {
	ProjectKey   string   `json:"project_key"`
	Visibility   string   `json:"visibility"`
	EventID      uint64   `json:"event_id"`
	IsSnapshot   uint8    `json:"is_snapshot"`
	Repositories []string `json:"repositories"`
}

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
