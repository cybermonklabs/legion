package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

const RetryInterval = 5 * time.Minute

type Config struct {
	URL    string
	Schema Login
	Read   Login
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

func Run(ctx context.Context, cfg Config, lock Lock, snapshot func(context.Context) ([]Visibility, error), clk clock.Clock, retry time.Duration) {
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
				return
			}
		}
		if ctx.Err() != nil {
			return
		}
		slog.Error(failed, "applied", applied, "retry", retry.String(), "error", err)
		if clk.Sleep(ctx, retry) != nil {
			return
		}
	}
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
