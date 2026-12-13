package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ruleProjectSnapshotSequence struct {
	LastValue string `json:"last_value"`
	IsCalled  bool   `json:"is_called"`
}

type ruleProjectSnapshotSequenceMetadata struct {
	CacheSize int64
	Increment int64
	Cycle     bool
}

const ruleProjectSnapshotRoute = "POST /api/v2/projects/{key}/related-searches"

const ruleProjectSnapshotSequenceSQL = `select n.nspname::text, c.relname::text, s.seqcache, s.seqincrement, s.seqcycle,
 coalesce(pg_get_expr(d.adbin, d.adrelid)=format('nextval(%L::regclass)', c.oid::regclass::text), false)
 from pg_sequence s join pg_class c on c.oid=s.seqrelid join pg_namespace n on n.oid=c.relnamespace
 join pg_attribute a on a.attrelid='public.search_term_queue'::regclass and a.attname='id' and not a.attisdropped
 left join pg_attrdef d on d.adrelid=a.attrelid and d.adnum=a.attnum
 where s.seqrelid=pg_get_serial_sequence('public.search_term_queue', 'id')::regclass`

type ruleProjectSnapshotQueue struct {
	Row     json.RawMessage `json:"row"`
	Project *string         `json:"project"`
}

type ruleProjectSnapshotCapture struct {
	Totals           []json.RawMessage          `json:"totals"`
	Queue            []ruleProjectSnapshotQueue `json:"queue"`
	RestoredSequence ruleProjectSnapshotSequence
	Metadata         ruleProjectSnapshotSequenceMetadata
	sequenceName     string
	route, project   string
}

func ruleProjectSnapshotSequenceInfo(ctx context.Context, database *store.Store) (string, string, ruleProjectSnapshotSequenceMetadata, error) {
	var schema, name string
	var metadata ruleProjectSnapshotSequenceMetadata
	var defaultMatches bool
	if err := database.Pool.QueryRow(ctx, ruleProjectSnapshotSequenceSQL).
		Scan(&schema, &name, &metadata.CacheSize, &metadata.Increment, &metadata.Cycle, &defaultMatches); err != nil {
		return "", "", metadata, fmt.Errorf("read search-term queue sequence metadata: %w", err)
	}
	if schema != "public" || !defaultMatches {
		return "", "", metadata, fmt.Errorf("search-term queue id default does not allocate from its restored public owned sequence")
	}
	return schema, name, metadata, nil
}

func captureRuleProjectSnapshots(ctx context.Context, database *store.Store, origin *ruleProjectSnapshot, route string, sending *http.Request) (*ruleProjectSnapshotCapture, error) {
	if route != ruleProjectSnapshotRoute || sending == nil || sending.Method != http.MethodPost || sending.URL == nil {
		return nil, nil
	}
	project, ok := strings.CutPrefix(sending.URL.Path, "/api/v2/projects/")
	if !ok {
		return nil, nil
	}
	project, ok = strings.CutSuffix(project, "/related-searches")
	if !ok || !projectKeyPattern.MatchString(project) {
		return nil, nil
	}
	if origin == nil {
		return nil, fmt.Errorf("search-term snapshot proof has no restored origin")
	}
	schema, name, metadata, err := ruleProjectSnapshotSequenceInfo(ctx, database)
	if err != nil {
		return nil, err
	}
	var restored ruleProjectSnapshotSequence
	found := false
	for _, sequence := range origin.sequences {
		if sequence.name != name {
			continue
		}
		if found {
			return nil, fmt.Errorf("duplicate queue sequence in restored origin")
		}
		restored = ruleProjectSnapshotSequence{LastValue: strconv.FormatInt(sequence.last, 10), IsCalled: sequence.called}
		found = true
	}
	if !found {
		return nil, fmt.Errorf("search-term queue sequence is absent from the restored origin")
	}
	var capture ruleProjectSnapshotCapture
	if err := database.Pool.QueryRow(ctx, `select jsonb_build_object(
 'totals', coalesce((select jsonb_agg(to_jsonb(t) order by t.project_key) from public.search_term_totals t), '[]'::jsonb),
 'queue', coalesce((select jsonb_agg(jsonb_build_object('row', to_jsonb(r) - 'resolved_project', 'project', r.resolved_project) order by r.id)
   from (select q.id, q.kind, q.issue_key, q.artifact_id, q.item_id, q.old_search, q.xid::text as xid,
                `+searchTermQueueProjectSQL+` as resolved_project from public.search_term_queue q) r), '[]'::jsonb))`).Scan(&capture); err != nil {
		return nil, fmt.Errorf("capture pre-request search-term state: %w", err)
	}
	capture.RestoredSequence, capture.Metadata = restored, metadata
	capture.sequenceName = pgx.Identifier{schema, name}.Sanitize()
	capture.route, capture.project = route, project
	return &capture, nil
}

func (capture *ruleProjectSnapshotCapture) sequenceAfter(ctx context.Context, database *store.Store) (ruleProjectSnapshotSequence, error) {
	var sequence ruleProjectSnapshotSequence
	schema, name, metadata, err := ruleProjectSnapshotSequenceInfo(ctx, database)
	if err != nil {
		return sequence, err
	}
	if (pgx.Identifier{schema, name}).Sanitize() != capture.sequenceName || metadata != capture.Metadata ||
		metadata != (ruleProjectSnapshotSequenceMetadata{CacheSize: 1, Increment: 1}) {
		return sequence, fmt.Errorf("search-term queue sequence identity/metadata does not preserve cache-one monotone allocation")
	}
	if err := database.Pool.QueryRow(ctx, `select last_value::text, is_called from `+capture.sequenceName).
		Scan(&sequence.LastValue, &sequence.IsCalled); err != nil {
		return sequence, fmt.Errorf("read post-request search-term queue sequence: %w", err)
	}
	return sequence, nil
}

func (capture *ruleProjectSnapshotCapture) rows() map[string][]json.RawMessage {
	rows := map[string][]json.RawMessage{"search_term_totals": capture.Totals, "search_term_queue": nil}
	for _, queued := range capture.Queue {
		rows["search_term_queue"] = append(rows["search_term_queue"], queued.Row)
	}
	return rows
}

type ruleProjectSnapshotProof struct {
	Valid                   bool    `json:"valid"`
	NonNull                 bool    `json:"non_null"`
	ModePredicate           bool    `json:"mode_predicate"`
	SequenceUnchanged       bool    `json:"sequence_unchanged"`
	DrainedQueueIDs         []int64 `json:"drained_queue_ids"`
	RetainedProjectQueueIDs []int64 `json:"retained_project_queue_ids"`
}

type ruleProjectSnapshotTotal struct {
	Project     string  `json:"project_key"`
	Snapshot    *string `json:"snapshot"`
	RefreshedAt string  `json:"refreshed_at"`
	SnapshotAt  *string `json:"snapshot_at"`
	stored      json.RawMessage
	raw         json.RawMessage
}

func ruleProjectSnapshotTotals(rows []json.RawMessage) (map[string]ruleProjectSnapshotTotal, error) {
	totals := make(map[string]ruleProjectSnapshotTotal, len(rows))
	for _, raw := range rows {
		var total ruleProjectSnapshotTotal
		if err := json.Unmarshal(raw, &total); err != nil {
			return nil, err
		}
		if total.Project == "" {
			return nil, fmt.Errorf("search-term totals row has no project")
		}
		if _, duplicate := totals[total.Project]; duplicate {
			return nil, fmt.Errorf("duplicate search-term totals project %s", total.Project)
		}
		total.raw = ruleProjectWriteJSON(ruleProjectFields(raw))
		total.stored = raw
		totals[total.Project] = total
	}
	return totals, nil
}

func ruleProjectSnapshotMode(total ruleProjectSnapshotTotal) (bool, error) {
	if total.Snapshot == nil || total.SnapshotAt == nil {
		return false, nil
	}
	at, err := ruleProjectSnapshotTime(total.RefreshedAt)
	if err != nil {
		return false, err
	}
	snapshotAt, err := ruleProjectSnapshotTime(*total.SnapshotAt)
	if err != nil {
		return false, err
	}
	return at.Equal(snapshotAt), nil
}

func ruleProjectSnapshotTime(stamp string) (time.Time, error) {
	if ruleProjectTimestamp.FindString(stamp) != stamp {
		return time.Time{}, fmt.Errorf("search-term timestamp %q is outside the existing timestamp correspondence", stamp)
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid search-term timestamp %q: %w", stamp, err)
	}
	return at, nil
}

func ruleProjectSnapshotBounds(snapshot string) error {
	parts := strings.Split(snapshot, ":")
	if len(parts) != 3 {
		return fmt.Errorf("invalid pg_snapshot structure %q", snapshot)
	}
	xmin, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		return fmt.Errorf("invalid pg_snapshot xmin: %w", err)
	}
	xmax, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return fmt.Errorf("invalid pg_snapshot xmax: %w", err)
	}
	if xmin > xmax {
		return fmt.Errorf("pg_snapshot xmin exceeds xmax")
	}
	if parts[2] == "" {
		return nil
	}
	var previous uint64
	for index, member := range strings.Split(parts[2], ",") {
		xid, err := strconv.ParseUint(member, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid pg_snapshot xip: %w", err)
		}
		if xid < xmin || xid >= xmax || (index > 0 && xid <= previous) {
			return fmt.Errorf("pg_snapshot xip is not ordered, distinct and in bounds")
		}
		previous = xid
	}
	return nil
}

type ruleProjectSnapshotQueueIdentity struct {
	ID  int64  `json:"id"`
	XID string `json:"xid"`
}

func ruleProjectSnapshotQueueRows(rows []json.RawMessage) (map[int64]json.RawMessage, error) {
	byID := make(map[int64]json.RawMessage, len(rows))
	for _, raw := range rows {
		var row ruleProjectSnapshotQueueIdentity
		if err := json.Unmarshal(raw, &row); err != nil {
			return nil, err
		}
		if _, duplicate := byID[row.ID]; duplicate {
			return nil, fmt.Errorf("duplicate search-term queue id %d", row.ID)
		}
		if _, err := strconv.ParseUint(row.XID, 10, 64); err != nil {
			return nil, fmt.Errorf("invalid stored search-term queue xid8: %w", err)
		}
		byID[row.ID] = ruleProjectWriteJSON(ruleProjectFields(raw))
	}
	return byID, nil
}

func ruleProjectSnapshotVisibility(ctx context.Context, database *store.Store, snapshot string, queue []ruleProjectSnapshotQueue) (map[int64]bool, error) {
	if err := ruleProjectSnapshotBounds(snapshot); err != nil {
		return nil, err
	}
	values := make([]ruleProjectSnapshotQueueIdentity, 0, len(queue))
	for _, queued := range queue {
		var row ruleProjectSnapshotQueueIdentity
		if err := json.Unmarshal(queued.Row, &row); err != nil {
			return nil, err
		}
		values = append(values, row)
	}
	var checked struct {
		Snapshot string `json:"snapshot"`
		Visible  []struct {
			ID      int64 `json:"id"`
			Visible bool  `json:"visible"`
		} `json:"visible"`
	}
	// An empty queue must not bypass PostgreSQL's snapshot parser.
	if err := database.Pool.QueryRow(ctx, `select jsonb_build_object(
 'snapshot', ($1::pg_snapshot)::text,
 'visible', coalesce((select jsonb_agg(jsonb_build_object('id', q.id,
   'visible', pg_visible_in_snapshot(q.xid::xid8, $1::pg_snapshot)) order by q.id)
   from jsonb_to_recordset($2::jsonb) as q(id bigint, xid text)), '[]'::jsonb))`, snapshot, ruleProjectWriteJSON(values)).Scan(&checked); err != nil {
		return nil, fmt.Errorf("PostgreSQL snapshot validation/visibility: %w", err)
	}
	if checked.Snapshot != snapshot {
		return nil, fmt.Errorf("PostgreSQL did not preserve the validated snapshot bounds and members")
	}
	visible := make(map[int64]bool, len(checked.Visible))
	for _, row := range checked.Visible {
		if _, duplicate := visible[row.ID]; duplicate {
			return nil, fmt.Errorf("duplicate queue identity in PostgreSQL visibility result")
		}
		visible[row.ID] = row.Visible
	}
	if len(visible) != len(queue) {
		return nil, fmt.Errorf("PostgreSQL visibility result did not cover every captured queue row")
	}
	return visible, nil
}

func (g *ruleProjectGenerated) snapshotWrites(ctx context.Context, database *store.Store, seed, after map[string][]json.RawMessage, before *ruleProjectSnapshotCapture, sequence ruleProjectSnapshotSequence) error {
	if before == nil {
		return nil
	}
	prior, err := ruleProjectSnapshotTotals(before.Totals)
	if err != nil {
		return err
	}
	next, err := ruleProjectSnapshotTotals(after["search_term_totals"])
	if err != nil {
		return err
	}
	kept := ruleProjectSeedRows(seed["search_term_totals"])
	var projects []string
	for project, total := range next {
		if kept[string(total.stored)] || bytes.Equal(prior[project].raw, total.raw) || total.Snapshot == nil {
			continue
		}
		projects = append(projects, project)
	}
	if len(projects) == 0 {
		return nil
	}
	if before.route != ruleProjectSnapshotRoute || before.project == "" {
		return fmt.Errorf("search-term snapshot substitution is outside the closed related-search fixture lifecycle")
	}
	if before.Metadata != (ruleProjectSnapshotSequenceMetadata{CacheSize: 1, Increment: 1}) {
		return fmt.Errorf("search-term queue sequence requires cache 1, increment 1 and no cycle")
	}
	// The fixture has no post-restore counter reset or explicit-ID producer. The restored
	// counter also detects an insertion whose row is absent from both captures.
	if before.RestoredSequence.LastValue == "" || before.RestoredSequence != sequence {
		return fmt.Errorf("search-term queue sequence changed since restore; inserted-and-drained writers are unobserved")
	}
	for project, total := range next {
		if project != before.project && !bytes.Equal(prior[project].raw, total.raw) {
			return fmt.Errorf("another project's search-term totals changed outside the related-search refresh")
		}
	}
	for project, total := range prior {
		if project != before.project && !bytes.Equal(next[project].raw, total.raw) {
			return fmt.Errorf("another project's search-term totals were removed outside the related-search refresh")
		}
	}
	queued, err := ruleProjectSnapshotQueueRows(before.rows()["search_term_queue"])
	if err != nil {
		return err
	}
	retained, err := ruleProjectSnapshotQueueRows(after["search_term_queue"])
	if err != nil {
		return err
	}
	for id, raw := range retained {
		if !bytes.Equal(queued[id], raw) {
			return fmt.Errorf("search-term queue row %d was inserted or changed during the request", id)
		}
	}
	slices.Sort(projects)
	proofs := make(map[string]ruleProjectSnapshotProof, len(projects))
	for _, project := range projects {
		if project != before.project {
			return fmt.Errorf("search-term snapshot project differs from the related-search request")
		}
		total := next[project]
		mode, err := ruleProjectSnapshotMode(total)
		if err != nil {
			return fmt.Errorf("search-term totals %s: %w", project, err)
		}
		if !mode {
			return fmt.Errorf("search-term totals %s did not preserve the refresh timestamp/mode predicate", project)
		}
		step, err := ruleProjectSnapshotMode(prior[project])
		if err != nil {
			return fmt.Errorf("pre-request search-term totals %s: %w", project, err)
		}
		visible, err := ruleProjectSnapshotVisibility(ctx, database, *total.Snapshot, before.Queue)
		if err != nil {
			return fmt.Errorf("search-term totals %s: %w", project, err)
		}
		proof := ruleProjectSnapshotProof{
			Valid: true, NonNull: true, ModePredicate: step, SequenceUnchanged: true,
			DrainedQueueIDs: []int64{}, RetainedProjectQueueIDs: []int64{},
		}
		for _, row := range before.Queue {
			var identity ruleProjectSnapshotQueueIdentity
			if err := json.Unmarshal(row.Row, &identity); err != nil {
				return err
			}
			belongs := row.Project != nil && *row.Project == project
			drain := belongs && visible[identity.ID]
			_, remains := retained[identity.ID]
			if drain == remains {
				return fmt.Errorf("search-term totals %s snapshot disagrees with drain/retention of queue row %d", project, identity.ID)
			}
			if drain {
				proof.DrainedQueueIDs = append(proof.DrainedQueueIDs, identity.ID)
			} else if belongs {
				proof.RetainedProjectQueueIDs = append(proof.RetainedProjectQueueIDs, identity.ID)
			}
		}
		if step && len(proof.DrainedQueueIDs) == 0 {
			return fmt.Errorf("search-term totals %s changed despite a no-op step", project)
		}
		if old, exists := prior[project]; exists && old.Snapshot != nil &&
			reflect.DeepEqual(old.SnapshotAt, total.SnapshotAt) && old.RefreshedAt == total.RefreshedAt {
			return fmt.Errorf("search-term totals %s changed its snapshot without a refreshed timestamp", project)
		}
		slices.Sort(proof.DrainedQueueIDs)
		slices.Sort(proof.RetainedProjectQueueIDs)
		proofs[project] = proof
	}
	for _, project := range projects {
		g.writeField("search_term_totals", next[project].stored, "snapshot", ruleProjectWriteJSON(proofs[project]))
	}
	return nil
}
