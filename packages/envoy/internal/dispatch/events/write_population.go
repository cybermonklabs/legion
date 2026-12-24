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

const writePopulationDayLimit = 400_000

var (
	// ErrWritePopulationScope means the project or the scope of an owned event was not proved.
	ErrWritePopulationScope = errors.New("write population scope is missing, private or unresolved")
	// ErrWritePopulationPending means the day or its event log is not yet closed.
	ErrWritePopulationPending = errors.New("write population day has not been proved closed")
	// ErrWritePopulationOversize means the day's bounded read could not enumerate every event.
	ErrWritePopulationOversize = errors.New("write population day exceeds the event limit")
)

// DispatchWritePopulation is the body of a version 1 coverage receipt.
type DispatchWritePopulation struct {
	SchemaVersion    int       `json:"schema_version"`
	CoveredFrom      time.Time `json:"covered_from"`
	CoveredTo        time.Time `json:"covered_to"`
	EventCount       int       `json:"event_count"`
	PopulationSHA256 string    `json:"population_sha256"`
	ActorSHA256      string    `json:"actor_sha256"`
	ExpiresAt        time.Time `json:"expires_at"`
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
	var stable bool
	if err := tx.QueryRow(ctx, `select not exists (select from pg_prepared_xacts where database = current_database())
		and ($1::bigint = 0 or exists (select from events where id = $1 and created_at = $2))`, mark.Newest, mark.NewestAt).Scan(&stable); err != nil {
		return DispatchWritePopulation{}, err
	}
	if !stable {
		return DispatchWritePopulation{}, ErrWritePopulationPending
	}
	from := end.AddDate(0, 0, -1)
	out, err := readWritePopulation(ctx, tx, project, from, end, floor)
	if err != nil {
		return DispatchWritePopulation{}, err
	}
	out.SchemaVersion, out.CoveredFrom, out.CoveredTo, out.ExpiresAt = 1, from, end, expires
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
select e.id, e.created_at, e.type, e.actor, coalesce(e.payload ->> 'pending' = 'true', false), b.no_slug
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
		var raw []byte
		var pending, noSlug bool
		if err := rows.Scan(&id, &at, &typ, &raw, &pending, &noSlug); err != nil {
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
		var actor writePopulationActor
		if err := json.Unmarshal(raw, &actor); err != nil {
			return DispatchWritePopulation{}, fmt.Errorf("decode actor evidence for event %d: %w", id, err)
		}
		if populationCount != 0 {
			population.Write([]byte{'\n'})
		}
		line = strconv.AppendInt(line[:0], id, 10)
		line = strconv.AppendInt(append(line, '\t'), at.UnixMilli(), 10)
		line = hex.AppendEncode(append(line, '\t'), []byte(typ))
		line = hex.AppendEncode(append(line, '\t'), []byte(actor.Kind))
		line = hex.AppendEncode(append(line, '\t'), []byte(actor.ID))
		population.Write(line)
		populationCount++
		if actor.Kind == "user" {
			line, err = actor.evidence(line[:0], id)
			if err != nil {
				return DispatchWritePopulation{}, fmt.Errorf("decode act evidence for event %d: %w", id, err)
			}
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

type writePopulationActor struct {
	Kind   string          `json:"kind"`
	ID     string          `json:"id"`
	Proven bool            `json:"proven"`
	Act    json.RawMessage `json:"act"`
}

func (actor *writePopulationActor) evidence(line []byte, eventID int64) ([]byte, error) {
	var act struct {
		Session       string `json:"session"`
		SessionProven bool   `json:"session_proven"`
		TokenID       string `json:"token_id"`
		Agent         string `json:"agent"`
		Run           string `json:"run"`
	}
	if actor.Act != nil {
		if err := json.Unmarshal(actor.Act, &act); err != nil {
			return nil, err
		}
	}
	line = strconv.AppendInt(line, eventID, 10)
	line = append(line, '\t', populationBit(actor.Proven), '\t', populationBit(actor.Act != nil), '\t', populationBit(act.SessionProven), '\t')
	if act.SessionProven {
		line = hex.AppendEncode(line, []byte(act.Session))
	}
	return append(line, '\t', populationBit(act.TokenID != ""), '\t', populationBit(act.Agent == "command-bar" && act.Run != "")), nil
}

func populationBit(value bool) byte {
	if value {
		return '1'
	}
	return '0'
}
