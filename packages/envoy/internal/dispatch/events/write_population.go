package events

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WritePopulationVerified is an observation of one project's owned events in one closed UTC day.
const WritePopulationVerified = "project.dispatch_write_population_verified"

const (
	WritePopulationSchemaVersion = 2
	writePopulationDayLimit      = 400_000
)

var (
	// ErrWritePopulationScope means the project or the scope of an owned event was not proved.
	ErrWritePopulationScope = errors.New("write population scope is missing, private or unresolved")
	// ErrWritePopulationPending means the day or its event log is not yet closed.
	ErrWritePopulationPending = errors.New("write population day has not been proved closed")
	// ErrWritePopulationOversize means the day's bounded read could not enumerate every event.
	ErrWritePopulationOversize = errors.New("write population day exceeds the event limit")
	// ErrWritePopulationHistory means the surviving log cannot prove the start of the day.
	ErrWritePopulationHistory = errors.New("write population history starts after the requested day")
)

// DispatchWritePopulation is the body of a coverage receipt.
type DispatchWritePopulation struct {
	SchemaVersion    int                           `json:"schema_version"`
	CoveredFrom      time.Time                     `json:"covered_from"`
	CoveredTo        time.Time                     `json:"covered_to"`
	EventCount       int                           `json:"event_count"`
	PopulationSHA256 string                        `json:"population_sha256"`
	ActorSHA256      string                        `json:"actor_sha256"`
	ExpiresAt        time.Time                     `json:"expires_at"`
	Anchor           DispatchWritePopulationAnchor `json:"-"`
}

// DispatchWritePopulationAnchor is private to the outbox, not part of a receipt.
type DispatchWritePopulationAnchor struct {
	OldestID int64     `json:"oldest_id"`
	OldestAt time.Time `json:"oldest_at"`
	NewestID int64     `json:"newest_id"`
	NewestAt time.Time `json:"newest_at"`
}

// VerifyDispatchWritePopulationAnchor rejects a missing or moved native log boundary.
func VerifyDispatchWritePopulationAnchor(ctx context.Context, tx pgx.Tx, anchor DispatchWritePopulationAnchor) (bool, error) {
	if anchor.OldestID == 0 || anchor.NewestID == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `lock table events in access share mode`); err != nil {
		return false, err
	}
	var same bool
	err := tx.QueryRow(ctx, `select (select id = $1 and created_at = $2 from events order by created_at, id limit 1) is true
		and exists (select from events where id = $3 and created_at = $4)`,
		anchor.OldestID, anchor.OldestAt, anchor.NewestID, anchor.NewestAt).Scan(&same)
	return same, err
}

// DispatchWritePopulationRecord keeps an ownerless receipt out of earlier builds' outboxes.
type DispatchWritePopulationRecord struct {
	Pending bool `json:"pending"`
}

// ObserveDispatchWritePopulation reads a closed day, without consulting publication state. On
// refusal it returns no observation, not an empty population. A caller that records or sends the
// result must separately check current project visibility under the project row lock.
func ObserveDispatchWritePopulation(ctx context.Context, pool *store.Pool, horizon *Horizon, project string, end time.Time) (DispatchWritePopulation, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	end = end.UTC()
	if end.IsZero() || !end.Equal(end.Truncate(24*time.Hour)) {
		return DispatchWritePopulation{}, fmt.Errorf("coverage end is not UTC midnight")
	}
	mark, err := horizon.Mark(ctx)
	if err != nil {
		return DispatchWritePopulation{}, err
	}
	floor, proved, err := horizon.WriterFloor(ctx, mark)
	if err != nil {
		return DispatchWritePopulation{}, err
	}
	if !proved {
		return DispatchWritePopulation{}, ErrWritePopulationPending
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return DispatchWritePopulation{}, err
	}
	defer tx.Rollback(ctx)
	from := end.AddDate(0, 0, -1)
	anchor := DispatchWritePopulationAnchor{NewestID: mark.Newest, NewestAt: mark.NewestAt}
	err = tx.QueryRow(ctx, `select id, created_at from events order by created_at,id limit 1`).Scan(&anchor.OldestID, &anchor.OldestAt)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && anchor.OldestAt.After(from) {
		return DispatchWritePopulation{}, ErrWritePopulationHistory
	}
	if err != nil {
		return DispatchWritePopulation{}, err
	}
	stable, err := VerifyDispatchWritePopulationAnchor(ctx, tx, anchor)
	if err != nil {
		return DispatchWritePopulation{}, err
	}
	if !stable {
		return DispatchWritePopulation{}, ErrWritePopulationPending
	}
	var public, active, tracked bool
	expires := end.AddDate(0, 0, 35)
	if err := tx.QueryRow(ctx, `select exists (select from projects where key = $1 and visibility = 'public'),
		clock_timestamp() < $2, current_setting('track_activities') = 'on'`, project, expires).Scan(&public, &active, &tracked); err != nil {
		return DispatchWritePopulation{}, err
	}
	if !public {
		return DispatchWritePopulation{}, ErrWritePopulationScope
	}
	if !active || !tracked {
		return DispatchWritePopulation{}, fmt.Errorf("coverage window expired or PostgreSQL activity tracking is unavailable")
	}
	through, ok, err := store.ComputeTextVersionsReach(ctx, tx, floor, 0)
	if err != nil {
		return DispatchWritePopulation{}, err
	}
	if !ok || through.Before(end.Add(-time.Microsecond)) {
		return DispatchWritePopulation{}, ErrWritePopulationPending
	}
	if err := tx.QueryRow(ctx, `select not exists (select from pg_prepared_xacts where database = current_database())`).Scan(&stable); err != nil {
		return DispatchWritePopulation{}, err
	}
	if !stable {
		return DispatchWritePopulation{}, ErrWritePopulationPending
	}
	// The rows and the stable log anchors are checked in the same transaction.
	out, err := readWritePopulation(ctx, tx, project, from, end, floor)
	if err != nil {
		return DispatchWritePopulation{}, err
	}
	stable, err = VerifyDispatchWritePopulationAnchor(ctx, tx, anchor)
	if err != nil {
		return DispatchWritePopulation{}, err
	}
	if !stable {
		return DispatchWritePopulation{}, ErrWritePopulationPending
	}
	out.SchemaVersion, out.CoveredFrom, out.CoveredTo, out.ExpiresAt = WritePopulationSchemaVersion, from, end, expires
	out.Anchor = anchor
	return out, nil
}

const writePopulationDate = `e.created_at >= $1 and e.created_at < $2 and e.type not in ('message.withdrawn', '` + WritePopulationVerified + `')`

const readWritePopulationSQL = `
with owned as materialized (
	(select e.id, e.created_at, false as no_slug from events e
	 where e.project_key = $3 and ` + writePopulationDate + `
	 order by e.created_at, e.id limit $4)
	union all
	(select e.id, e.created_at, false from issues i join events e on e.issue_key = i.key
	 where i.project_key = $3 and ` + writePopulationDate + `
	 order by e.created_at, e.id limit $4)
	union all
	(select e.id, e.created_at, coalesce(a.slug, '') = ''
	 from artifacts a join events e on e.artifact_id = a.id
	 where a.project_key = $3 and ` + writePopulationDate + `
	 order by e.created_at, e.id limit $4)
), bounded as materialized (
	select id, no_slug from owned order by created_at, id limit $4
)
select e.id, e.created_at, e.type, e.actor, case when e.actor ->> 'kind' = 'user' then e.payload end,
       coalesce(e.payload ->> 'pending' = 'true', false), b.no_slug
from bounded b join events e on e.id = b.id order by e.id`

func readWritePopulation(ctx context.Context, tx pgx.Tx, project string, from, to time.Time, floor int64) (DispatchWritePopulation, error) {
	rows, err := tx.Query(ctx, readWritePopulationSQL, from, to, project, writePopulationDayLimit+1)
	if err != nil {
		return DispatchWritePopulation{}, fmt.Errorf("enumerate the Dispatch write population: %w", err)
	}
	defer rows.Close()
	population, actors := sha256.New(), sha256.New()
	var populationCount, actorCount int
	line := make([]byte, 0, 256)
	for rows.Next() {
		var id int64
		var at time.Time
		var typ string
		var raw, payload []byte
		var pending, noSlug bool
		if err := rows.Scan(&id, &at, &typ, &raw, &payload, &pending, &noSlug); err != nil {
			return DispatchWritePopulation{}, fmt.Errorf("read a Dispatch write population row: %w", err)
		}
		if populationCount == writePopulationDayLimit {
			return DispatchWritePopulation{}, ErrWritePopulationOversize
		}
		if id > floor {
			return DispatchWritePopulation{}, ErrWritePopulationPending
		}
		if noSlug {
			return DispatchWritePopulation{}, ErrWritePopulationScope
		}
		if pending {
			return DispatchWritePopulation{}, ErrWritePopulationPending
		}
		var actor populationObject
		if err := json.Unmarshal(raw, &actor); err != nil {
			return DispatchWritePopulation{}, fmt.Errorf("decode actor evidence for event %d: %w", id, err)
		}
		kind, owner := actor.text("kind"), actor.text("id")
		if populationCount != 0 {
			population.Write([]byte{'\n'})
		}
		line = strconv.AppendInt(line[:0], id, 10)
		line = strconv.AppendInt(append(line, '\t'), at.UnixMilli(), 10)
		line = hex.AppendEncode(append(line, '\t'), []byte(typ))
		line = hex.AppendEncode(append(line, '\t'), []byte(kind))
		line = hex.AppendEncode(append(line, '\t'), []byte(owner))
		population.Write(line)
		populationCount++
		if kind == "user" {
			var body populationObject
			if err := json.Unmarshal(payload, &body); err != nil {
				return DispatchWritePopulation{}, fmt.Errorf("decode classification evidence for event %d: %w", id, err)
			}
			line = populationEvidence(line[:0], id, typ, actor, body)
			if actorCount != 0 {
				actors.Write([]byte{'\n'})
			}
			actors.Write(line)
			actorCount++
		}
	}
	if err := rows.Err(); err != nil {
		return DispatchWritePopulation{}, fmt.Errorf("enumerate the Dispatch write population: %w", err)
	}
	return DispatchWritePopulation{EventCount: populationCount, PopulationSHA256: hex.EncodeToString(population.Sum(nil)), ActorSHA256: hex.EncodeToString(actors.Sum(nil))}, nil
}

type populationObject map[string]json.RawMessage

func (o populationObject) text(key string) string {
	var value string
	_ = json.Unmarshal(o[key], &value)
	return value
}

func (o populationObject) object(key string) populationObject {
	var value populationObject
	_ = json.Unmarshal(o[key], &value)
	return value
}

func populationField(line []byte, value string) []byte {
	return hex.AppendEncode(append(line, '\t'), []byte(value))
}

func populationAct(line []byte, raw json.RawMessage) []byte {
	shape := byte('x')
	var act populationObject
	switch {
	case len(raw) == 0:
		shape = 'a'
	case string(raw) == "null":
		shape = 'n'
	case raw[0] == '{' && json.Unmarshal(raw, &act) == nil:
		shape = 'o'
	}
	proved := act.text("session") != "" && string(act["session_proven"]) == "true"
	line = append(line, '\t', shape, '\t', populationBit(proved), '\t')
	if proved {
		line = hex.AppendEncode(line, []byte(act.text("session")))
	}
	return append(line, '\t', populationBit(act.text("token_id") != ""),
		'\t', populationBit(act.text("agent") == "command-bar" && act.text("run") != ""))
}

func populationActor(line []byte, actor populationObject) []byte {
	line = populationField(line, actor.text("kind"))
	line = populationField(line, actor.text("id"))
	line = append(line, '\t', populationBit(string(actor["proven"]) == "true"))
	return populationAct(line, actor["act"])
}

func populationEvidence(line []byte, eventID int64, typ string, actor, payload populationObject) []byte {
	line = strconv.AppendInt(line, eventID, 10)
	line = populationActor(line, actor)
	line = populationField(line, payload.text("kind"))
	line = append(line, '\t', populationBit(string(payload["restored"]) == "true"))
	carry := byte('x')
	switch raw := payload["carries_version"]; {
	case string(raw) == "null":
		carry = 'n'
	case len(raw) > 0 && raw[0] >= '1' && raw[0] <= '9':
		carry = 'p'
		for _, c := range raw[1:] {
			if c < '0' || c > '9' {
				carry = 'x'
				break
			}
		}
	}
	line = append(line, '\t', carry)
	answer := payload.object("answer")
	line = populationField(line, answer.text("user"))
	line = populationAct(line, answer["act"])
	var nested populationObject
	switch typ {
	case "artifact.approved", "artifact.changes_requested":
		nested = payload.object("actor")
	case "comment.created", "comment.answered", "message.created", "message.answered":
		nested = payload.object("author")
	}
	line = populationActor(line, nested)
	closed := typ == "issue.released" && payload.text("reason") == "closed"
	var changed []string
	err := json.Unmarshal(payload["changed"], &changed)
	inherited := err == nil && len(changed) != 0
	for _, field := range changed {
		inherited = inherited && (field == "resolved_priority" || field == "priority_from")
	}
	rank := payload.object("cause").text("kind") == "rank"
	namedVersion := string(payload.object("version")["named"]) == "true"
	return append(line, '\t', populationBit(closed), '\t', populationBit(inherited), '\t', populationBit(rank), '\t', populationBit(namedVersion))
}

func populationBit(value bool) byte {
	if value {
		return '1'
	}
	return '0'
}
