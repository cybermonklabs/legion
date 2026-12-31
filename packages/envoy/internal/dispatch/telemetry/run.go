package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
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
// Schema is the login that writes the store: the migrations and the list of projects. ProjectsOnly
// says that the worker keeps that list and applies no migration, so Run sends the store nothing.
type Config struct {
	// URL is the base URL of ClickHouse's HTTP interface.
	URL          string
	Schema       Login
	ProjectsOnly bool
	// Read is the login Dispatch's reads of the views run as (Reader), a user of the role
	// legion_dispatch_reader; with no user, Dispatch reads no view and shows no flow number.
	Read Login
}

// Enabled reports whether the deployment configures ClickHouse.
func (c Config) Enabled() bool { return c.URL != "" }

// Reads reports whether Dispatch reads the views: the deployment configures ClickHouse and a read
// login.
func (c Config) Reads() bool { return c.URL != "" && c.Read.User != "" }

// The log lines of a run: the store at the embedded set's newest version, and a run whose
// migrations did not all apply, which says Dispatch serves on.
// DISPATCH_CLICKHOUSE_URL's description (cmd/dispatch/settings_clickhouse.go) quotes FailedLine
// word for word.
const (
	currentLine = "dispatch: the ClickHouse event store is at its newest migration"
	FailedLine  = "dispatch: the ClickHouse migrations did not all apply; Dispatch serves without the event store and tries again"
)

// Visibility is one project's visibility as Dispatch's boot reads it: the project's key, public or
// private, and EventID, the id of the newest of the project's events that state its visibility
// (project.created, project.access_changed) the read saw, 0 for none. A project's events of
// visibility are in commit order, since each write of it takes the project's lock before it takes
// its event's id, so a change the read did not see carries an id above EventID and outranks the
// snapshot in events.project_visibility. Repositories are the project's GitHub repositories as
// Dispatch counts them, its default repository and each repository one of its issues names,
// `owner/name` in lower case, by which the store keeps a private project's GitHub and CI rows from
// legion_reader. A private project's list leaves out the repositories that the deployment names public.
type Visibility struct {
	Project, Visibility string
	EventID             uint64
	Repositories        []string
}

// Run applies the migrations through lock until a run applies every one (Migrate): a run that fails
// pauses retry on clk and runs again. It reports whether the store is at its newest migration,
// which is false only where ctx ended first, or where cfg applies no migration (ProjectsOnly): then
// Run answers at once and sends the store nothing.
// Dispatch's server starts it in the background, a step-off server once its Postgres migrations
// have run and a step-on server once its readiness gate has opened, so a ClickHouse that is down,
// slow or refusing never stops the boot or holds readiness: each failed run is one ERROR
// line, FailedLine, and everything else serves.
func Run(ctx context.Context, cfg Config, lock Lock, clk clock.Clock, retry time.Duration) bool {
	if cfg.ProjectsOnly {
		return false
	}
	client := NewClient(cfg.URL, cfg.Schema)
	for {
		applied, err := Migrate(ctx, client, lock)
		if err == nil {
			slog.Info(currentLine, "applied", applied)
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		slog.Error(FailedLine, "applied", applied, "retry", retry.String(), "error", err)
		if clk.Sleep(ctx, retry) != nil {
			return false
		}
	}
}

// ErrNoSnapshot is Update's answer where open is false and the store holds no snapshot row.
var ErrNoSnapshot = errors.New("the event store holds no snapshot row")

// Snapshot keeps the snapshot rows of events.project_visibility at what Dispatch's database holds.
type Snapshot struct{ client *Client }

// NewSnapshot answers the snapshot rows of cfg's ClickHouse. Its Update works beside Run's
// migrations, so a run that waits for a silent replica leaves the rows current. It needs no Run: on
// a store that holds a snapshot row, a caller of Update alone keeps the rows current too.
func NewSnapshot(cfg Config) *Snapshot { return &Snapshot{client: NewClient(cfg.URL, cfg.Schema)} }

// IsUnmigrated reports whether err is ClickHouse's answer about a store whose first migrations have
// not run: it has no such database, or no such table.
func IsUnmigrated(err error) bool { return IsCode(err, 81) || IsCode(err, 60) }

// Update stores a snapshot row for each project that read answers otherwise than the store holds
// it, or that has no snapshot row yet, and returns how many it stored. It compares with the store,
// not with what this process stored before, since several processes write these rows and ClickHouse
// keeps the later insert, which can be of an earlier read: any process whose pass succeeds then
// corrects such a row, whether or not its writer still does. It reads the store first, so read is
// later than the read behind every row it saw. On error, Update returns zero.
// The first snapshot row of a store opens the GitHub and CI public views, and a view in a form that
// a later migration closes shows a private repository's rows. So on a store that holds no snapshot
// row, Update stores nothing and answers ErrNoSnapshot unless open says that every migration has
// applied.
// Two processes can store a project's snapshot at one event id in one millisecond. Where such rows
// are the project's newest and list different repositories, Update stores the project again even
// when the list it read of them is right: the views can take the other row, and a merge can keep it.
func (s *Snapshot) Update(ctx context.Context, read func(context.Context) ([]Visibility, error), open bool) (int, error) {
	held, err := heldVisibilities(ctx, s.client)
	if err != nil {
		return 0, err
	}
	if !open && !slices.ContainsFunc(slices.Collect(maps.Values(held)), func(row heldVisibility) bool { return row.HasSnapshot != 0 }) {
		return 0, ErrNoSnapshot
	}
	current, err := read(ctx)
	if err != nil {
		return 0, err
	}
	var changed []Visibility
	for _, project := range current {
		row, known := held[project.Project]
		if known && row.HasSnapshot != 0 && row.Disagree == 0 && project.EventID <= row.EventID && project.Visibility == row.Visibility && slices.Equal(project.Repositories, row.Repositories) {
			continue
		}
		project.EventID = max(project.EventID, row.EventID)
		changed = append(changed, project)
	}
	if err := StoreSnapshot(ctx, s.client, changed); err != nil {
		return 0, err
	}
	return len(changed), nil
}

const heldVisibilitiesStatement = `SELECT
    project_key AS project,
    if(project_key IN (SELECT project_key FROM events.public_projects), 'public', 'private') AS held_visibility,
    max(event_id) AS newest_event_id,
    argMaxIf(instant_repositories, (event_id, written_at), is_snapshot = 1) AS held_repositories,
    argMaxIf(instant_lists > 1, (event_id, written_at), is_snapshot = 1) AS repositories_disagree,
    max(is_snapshot = 1) AS has_snapshot
FROM (
    SELECT project_key, event_id, is_snapshot, written_at,
        any(repositories) AS instant_repositories, uniqExact(repositories) AS instant_lists
    FROM events.project_visibility
    GROUP BY project_key, event_id, is_snapshot, written_at
)
GROUP BY project_key
FORMAT JSONEachRow`

type heldVisibility struct {
	Project      string   `json:"project"`
	Visibility   string   `json:"held_visibility"`
	EventID      uint64   `json:"newest_event_id"`
	Repositories []string `json:"held_repositories"`
	Disagree     uint8    `json:"repositories_disagree"`
	HasSnapshot  uint8    `json:"has_snapshot"`
}

func heldVisibilities(ctx context.Context, client *Client) (map[string]heldVisibility, error) {
	answer, err := client.Query(ctx, heldVisibilitiesStatement)
	if err != nil {
		return nil, fmt.Errorf("read each project's visibility the event store holds: %w", err)
	}
	held := map[string]heldVisibility{}
	for line := range strings.Lines(answer) {
		var row heldVisibility
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("read each project's visibility the event store holds: a row that is not JSON: %w", err)
		}
		held[row.Project] = row
	}
	return held, nil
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
