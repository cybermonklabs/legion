package telemetry

import (
	"context"
	"encoding/json"
	"errors"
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
	Read Login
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
// pauses retry on clk and runs again, and Run returns the Snapshot that keeps the store current once
// a run does both, or nil when ctx ends first.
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
				return &Snapshot{client: client, rows: byProject(projects), proofBudget: recordProofBudget}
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

// Snapshot keeps the snapshot rows of events.project_visibility at what Dispatch's database holds.
// rows is each project as the last pass that stored its visibility, or else the boot, read it; the
// next pass captures the private records of the projects that are public there.
type Snapshot struct {
	client      *Client
	rows        map[string]Visibility
	proofBudget time.Duration
}

func byProject(projects []Visibility) map[string]Visibility {
	rows := make(map[string]Visibility, len(projects))
	for _, project := range projects {
		rows[project.Project] = project
	}
	return rows
}

// Update stores a snapshot row for each project that read answers otherwise than the store holds
// it, or that has no snapshot row yet, and returns how many it stored. It compares with the store,
// not with what this process stored before, since several processes write these rows and ClickHouse
// keeps the later insert, which can be of an earlier read: any process whose pass succeeds then
// corrects such a row, whether or not its writer still does. It reads the store first, so read is
// later than the read behind every row it saw. It returns zero where a read or the visibility write
// fails.
//
// Two processes can store a project's snapshot at one event id in one millisecond. Where such rows
// are the project's newest and list different repositories, Update stores the project again even
// when the list it read of them is right: the views can take the other row, and a merge can keep it.
//
// Between the two reads it captures the private records that have no proof (captureRecords), so read
// is later than each of them, and after the visibility write it stores the proofs of those whose
// project read answers public. A failed capture or proof never skips the visibility write. read must
// begin its source observation when called, not return an older one. The records' timelines are
// marked changed before their proofs are stored: a stored proof is never captured again, so a mark
// that came after it and failed would be lost.
func (s *Snapshot) Update(ctx context.Context, read func(context.Context) ([]Visibility, error)) (int, error) {
	held, err := heldVisibilities(ctx, s.client)
	if err != nil {
		return 0, err
	}
	candidates, captureErr := s.captureRecords(ctx)
	current, err := read(ctx)
	if err != nil {
		return 0, errors.Join(captureErr, err)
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
		return 0, errors.Join(captureErr, err)
	}
	s.rows = byProject(current)
	return len(changed), errors.Join(captureErr, s.publishRecords(ctx, candidates, s.rows))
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

const (
	recordProofBudget  = time.Second
	recordCaptureBatch = 1000
)

type recordPublication struct {
	Project    string `json:"project"`
	ProjectKey string `json:"project_key"`
	Issue      string `json:"issue_key"`
	EventID    uint64 `json:"event_id"`
	Type       string `json:"type"`
	Subject    string `json:"subject"`
}

func (s *Snapshot) captureRecords(ctx context.Context) ([]recordPublication, error) {
	var projects []string
	for key, project := range s.rows {
		if project.Visibility == "public" {
			projects = append(projects, quote(key))
		}
	}
	if len(projects) == 0 {
		return nil, nil
	}
	slices.Sort(projects)
	captureCtx, cancel := context.WithTimeout(ctx, s.proofBudget)
	defer cancel()
	answer, err := s.client.Query(captureCtx, fmt.Sprintf(`SELECT DISTINCT project, project_key, issue_key, event_id, type, subject
FROM events.dispatch_records
WHERE project IN (%s)
    AND project_key = project
    AND match(project, '^[A-Z][A-Z0-9]{1,9}$')
    AND match(issue_key, '^[A-Z][A-Z0-9]*-[0-9]+$')
    AND type IN ('plan.recorded', 'step.recorded')
    AND subject = concat('private.', project, '.notifications.dispatch.record.', project, '.', issue_key, '.', type)
    AND (project, project_key, issue_key, event_id, type, subject) NOT IN (
        SELECT project, project_key, issue_key, event_id, type, subject FROM events.dispatch_record_publications WHERE project IN (%s))
ORDER BY project, issue_key, event_id, type, subject
LIMIT %d BY project
SETTINGS max_execution_time = %d, max_result_bytes = 20000000,
    result_overflow_mode = 'throw', timeout_overflow_mode = 'throw'
FORMAT JSONEachRow`, strings.Join(projects, ", "), strings.Join(projects, ", "), recordCaptureBatch, int(s.proofBudget.Seconds())))
	if err != nil {
		return nil, fmt.Errorf("capture private records before the visibility read: %w", err)
	}
	var captured []recordPublication
	decoder := json.NewDecoder(strings.NewReader(answer))
	for decoder.More() {
		if err := captureCtx.Err(); err != nil {
			return nil, fmt.Errorf("decode captured private records: %w", err)
		}
		var row recordPublication
		if err := decoder.Decode(&row); err != nil {
			return nil, fmt.Errorf("decode a captured private record: %w", err)
		}
		captured = append(captured, row)
	}
	if err := captureCtx.Err(); err != nil {
		return nil, fmt.Errorf("decode captured private records: %w", err)
	}
	return captured, nil
}

type timelineMark struct {
	Project string `json:"project"`
	Issue   string `json:"issue_key"`
}

func (s *Snapshot) publishRecords(ctx context.Context, captured []recordPublication, observed map[string]Visibility) error {
	var marks, proofs strings.Builder
	markRows, proofRows := json.NewEncoder(&marks), json.NewEncoder(&proofs)
	marked := make(map[timelineMark]bool)
	for _, record := range captured {
		if observed[record.Project].Visibility != "public" {
			continue
		}
		if mark := (timelineMark{Project: record.Project, Issue: record.Issue}); !marked[mark] {
			marked[mark] = true
			if err := markRows.Encode(mark); err != nil {
				return err
			}
		}
		if err := proofRows.Encode(record); err != nil {
			return err
		}
	}
	if proofs.Len() == 0 {
		return nil
	}
	insert := func(statement string) error {
		insertCtx, cancel := context.WithTimeout(ctx, s.proofBudget)
		defer cancel()
		return s.client.Exec(insertCtx, statement)
	}
	if err := insert("INSERT INTO events.timeline_changes (project, issue_key) FORMAT JSONEachRow\n" + marks.String()); err != nil {
		return fmt.Errorf("mark the timelines of the records to prove: %w", err)
	}
	if err := insert("INSERT INTO events.dispatch_record_publications (project, project_key, issue_key, event_id, type, subject) FORMAT JSONEachRow\n" + proofs.String()); err != nil {
		return fmt.Errorf("store exact public record proofs: %w", err)
	}
	return nil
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
