package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

const roomConnectionsQuery = `
with held as (
  select l.pid from pg_locks l
  where l.locktype = 'advisory' and l.objsubid = 1
    and l.database = (select oid from pg_database where datname = current_database())
    and not (l.classid = $1 and l.objid = $2)
  union
  select a.pid from pg_stat_activity a
  where a.datname = current_database() and a.state is distinct from 'idle' and a.query ilike '%doc\_updates%')
select count(*)::int,
       (count(*) filter (where regexp_replace(coalesce(a.application_name, ''), '^.*/| [0-9a-f-]{36}$', '', 'g') not in ('dispatch-room-appends', 'dispatch-rooms', 'dispatch-document-checks', 'dispatch-compaction')))::int
from held h left join pg_stat_activity a on a.pid = h.pid
where coalesce(a.application_name, '') not like 'loadgen-%'`

type roomSample struct {
	held, shared int
}

type roomSampler struct {
	samples []roomSample
	errors  int
}

const roomSamplerInterval = 100 * time.Millisecond

func (s *roomSampler) loop(ctx context.Context, url string, from, to time.Time, lg *log.Logger) {
	conn, err := connectAs(ctx, url, "loadgen-room-sampler")
	if err != nil {
		lg.Printf("room sampler: %v", err)
		s.errors = 1
		return
	}
	defer conn.Close(context.Background())
	s.errors = poll(ctx, from, to, roomSamplerInterval, "room sampler", lg, func(ctx context.Context) error {
		var r roomSample
		if err := conn.QueryRow(ctx, roomConnectionsQuery, commitOrderLockClassID, commitOrderLockObjID).Scan(&r.held, &r.shared); err != nil {
			return err
		}
		s.samples = append(s.samples, r)
		return nil
	})
}

func connectAs(ctx context.Context, url, name string) (*pgx.Conn, error) {
	config, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	config.RuntimeParams["application_name"] = name
	return pgx.ConnectConfig(ctx, config)
}

type dispatchRooms struct {
	AppendBatches    uint64                       `json:"append_batches"`
	AppendedUpdates  uint64                       `json:"appended_updates"`
	AppendRoundTrips uint64                       `json:"append_round_trips"`
	BatchSizes       map[string]uint64            `json:"batch_sizes"`
	HoldMs           map[string]map[string]uint64 `json:"hold_ms,omitempty"`
}

type windowReading struct {
	proxy                     *proxyStats
	proxyErr                  string
	rooms                     *docs.RoomFigures
	roomPods                  []string
	roomsErr                  string
	versionBytes, versionRows int64
	versionsAt                time.Time
	versionsErr               string
}

const notServed = "not served by this build"

func readRooms(pprof string) (*docs.RoomFigures, string) {
	var vars map[string]json.RawMessage
	if err := getJSON(pprof+"/debug/vars", &vars); err != nil {
		return nil, notServed + " (" + err.Error() + ")"
	}
	raw, ok := vars["dispatch_rooms"]
	if !ok {
		return nil, notServed
	}
	var rooms docs.RoomFigures
	if err := json.Unmarshal(raw, &rooms); err != nil {
		return nil, "dispatch_rooms: " + err.Error()
	}
	return &rooms, ""
}

func readPodRooms(pods []dispatchPod) (total *docs.RoomFigures, names []string, why string) {
	total = &docs.RoomFigures{BatchSizes: map[string]uint64{}, HoldMs: map[string]map[string]uint64{}}
	for _, p := range pods {
		rooms, why := readRooms(p.pprof)
		if rooms == nil {
			return nil, nil, p.name + ": " + why
		}
		names = append(names, p.name)
		total.AppendBatches += rooms.AppendBatches
		total.AppendedUpdates += rooms.AppendedUpdates
		total.AppendRoundTrips += rooms.AppendRoundTrips
		for size, n := range rooms.BatchSizes {
			total.BatchSizes[size] += n
		}
		for part, buckets := range rooms.HoldMs {
			if total.HoldMs[part] == nil {
				total.HoldMs[part] = map[string]uint64{}
			}
			for le, n := range buckets {
				total.HoldMs[part][le] += n
			}
		}
	}
	slices.Sort(names)
	return total, names, ""
}

func readWindow(ctx context.Context, ep endpoints, pods []dispatchPod) windowReading {
	var r windowReading
	switch {
	case ep.pgDirect:
		r.proxyErr = "Dispatch reaches Postgres directly (pg_direct), not through the proxy"
	case ep.proxyStats == "":
		r.proxyErr = "no proxy wire counts to read: -allow-foreign, or a stack.json from before proxy_stats"
	default:
		var s proxyStats
		if err := getJSON(ep.proxyStats+"/stats", &s); err != nil {
			r.proxyErr = "the proxy serves no wire counts: " + err.Error()
		} else {
			r.proxy = &s
		}
	}
	if len(pods) < 2 {
		r.rooms, r.roomsErr = readRooms(ep.pprof)
	} else {
		r.rooms, r.roomPods, r.roomsErr = readPodRooms(pods)
	}
	pgCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(pgCtx, ep.pg)
	if err != nil {
		r.versionsErr = err.Error()
		return r
	}
	defer conn.Close(context.Background())
	if err := conn.QueryRow(pgCtx, `select pg_total_relation_size('artifact_versions'), (select count(*) from artifact_versions)`).Scan(&r.versionBytes, &r.versionRows); err != nil {
		r.versionsErr = err.Error()
	}
	r.versionsAt = time.Now()
	return r
}

func getJSON(url string, v any) error {
	body, err := getOK(context.Background(), shortClient, url)
	if err != nil {
		return err
	}
	defer body.Close()
	return json.NewDecoder(body).Decode(v)
}

type roomsSummary struct {
	RoundTrips      *roundTripsSummary `json:"round_trips"`
	RoundTripsNote  string             `json:"round_trips_note,omitempty"`
	Connections     *roomConnections   `json:"connections"`
	ConnectionsNote string             `json:"connections_note,omitempty"`
	Batches         *dispatchRooms     `json:"batches"`
	BatchesNote     string             `json:"batches_note,omitempty"`
	Versions        versionsSummary    `json:"versions"`
}

type roundTripsSummary struct {
	IntervalS           float64  `json:"interval_s"`
	All                 int64    `json:"all"`
	Room                int64    `json:"room"`
	Flush               int64    `json:"flush"`
	UnparsedConnections int64    `json:"unparsed_connections"`
	RoomPerUpdate       *float64 `json:"room_per_update"`
}

type roomConnections struct {
	Samples         int      `json:"samples"`
	Errors          int      `json:"errors"`
	Held            stat     `json:"held"`
	SharedPoolShare *float64 `json:"shared_pool_share"`
}

type versionsSummary struct {
	Bytes                *int64   `json:"bytes"`
	BytesPerS            *float64 `json:"bytes_per_s"`
	Written              *int64   `json:"written"`
	Note                 string   `json:"note,omitempty"`
	InsertCount          *int64   `json:"insert_count"`
	InsertTotalMs        *float64 `json:"insert_total_ms"`
	InsertMs             stat     `json:"insert_ms"`
	InsertSamplesMissing int64    `json:"insert_samples_missing"`
}

func summarizeRooms(start, end windowReading, sampler *roomSampler, sent int) *roomsSummary {
	out := &roomsSummary{}
	switch {
	case start.proxy == nil:
		out.RoundTripsNote = start.proxyErr
	case end.proxy == nil:
		out.RoundTripsNote = end.proxyErr
	default:
		a, b := start.proxy, end.proxy
		rt := &roundTripsSummary{
			IntervalS: b.At.Sub(a.At).Seconds(), All: b.RoundTrips - a.RoundTrips, Room: b.RoomRoundTrips - a.RoomRoundTrips,
			Flush: b.FlushRoundTrips - a.FlushRoundTrips, UnparsedConnections: b.UnparsedConnections - a.UnparsedConnections,
		}
		if sent > 0 {
			rt.RoomPerUpdate = new(float64(rt.Room) / float64(sent))
		}
		out.RoundTrips = rt
		count := b.VersionInserts - a.VersionInserts
		out.Versions.InsertCount = &count
		out.Versions.InsertTotalMs = new(float64(b.VersionInsertNs-a.VersionInsertNs) / 1e6)
		var ms []float64
		for _, v := range b.RecentVersionInserts {
			if v.At.After(a.At) {
				ms = append(ms, float64(v.Ns)/1e6)
			}
		}
		out.Versions.InsertMs = mkStat(ms)
		out.Versions.InsertSamplesMissing = count - int64(len(ms))
	}
	if sampler == nil {
		out.ConnectionsNote = "the room sampler runs only in a step with editors"
	} else {
		rc := &roomConnections{Samples: len(sampler.samples), Errors: sampler.errors}
		var held []float64
		var all, shared int
		for _, s := range sampler.samples {
			held = append(held, float64(s.held))
			all += s.held
			shared += s.shared
		}
		rc.Held = mkStat(held)
		if all > 0 {
			rc.SharedPoolShare = new(float64(shared) / float64(all))
		}
		out.Connections = rc
	}
	switch {
	case start.rooms == nil:
		out.BatchesNote = start.roomsErr
	case end.rooms == nil:
		out.BatchesNote = end.roomsErr
	case !slices.Equal(start.roomPods, end.roomPods):
		out.BatchesNote = fmt.Sprintf("the Dispatch pods changed in the window, from %s to %s, so their counters have no one start", strings.Join(start.roomPods, ", "), strings.Join(end.roomPods, ", "))
	default:
		a, b := start.rooms, end.rooms
		rb := &dispatchRooms{AppendBatches: b.AppendBatches - a.AppendBatches, AppendedUpdates: b.AppendedUpdates - a.AppendedUpdates,
			AppendRoundTrips: b.AppendRoundTrips - a.AppendRoundTrips, BatchSizes: map[string]uint64{}}
		for k, v := range b.BatchSizes {
			rb.BatchSizes[k] = v - a.BatchSizes[k]
		}
		if b.HoldMs != nil {
			rb.HoldMs = map[string]map[string]uint64{}
			for part, buckets := range b.HoldMs {
				rb.HoldMs[part] = map[string]uint64{}
				for k, v := range buckets {
					rb.HoldMs[part][k] = v - a.HoldMs[part][k]
				}
			}
		}
		out.Batches = rb
	}
	switch {
	case start.versionsErr != "":
		out.Versions.Note = start.versionsErr
	case end.versionsErr != "":
		out.Versions.Note = end.versionsErr
	default:
		bytes, rows := end.versionBytes-start.versionBytes, end.versionRows-start.versionRows
		out.Versions.Bytes, out.Versions.Written = &bytes, &rows
		if s := end.versionsAt.Sub(start.versionsAt).Seconds(); s > 0 {
			out.Versions.BytesPerS = new(float64(bytes) / s)
		}
	}
	return out
}
