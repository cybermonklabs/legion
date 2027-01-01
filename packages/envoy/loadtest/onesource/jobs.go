package onesource

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type job struct {
	name      Word
	from, due string
	fed       bool
}

// The servers start each of these jobs because a row is old enough, and the requests of the load feed
// some of them. $1 is the transaction before our first server: where a job soon finds rows that our own
// load wrote, only those from before it count. A compaction writes the oldest update of a document
// again and leaves the document on the list where newer ones follow.
var jobs = []job{
	{"request_keys", `request_keys k`, `k.created_at < now() - interval '24 hours' and not exists (select from issues i where i.key = k.recovery ->> 'admission_issue' and i.status = 'in_progress' and i.closed_at is null)`, false},
	{"request_invocations", `request_invocations`, `created_at < now() - interval '24 hours'`, false},
	{"dpop_proofs", `dpop_proofs`, `expires_at <= now()`, true},
	{"event_recipients", `event_recipients r join events e on e.id = r.event_id`, `(r.addressee_kind = 'role' or not r.person_words) and e.published_at is not null and e.created_at < now() - interval '25 hours'`, false},
	{"event_recipients_written", `event_recipients_written r join events e on e.id = r.event_id`, `e.published_at is not null and e.created_at < now() - interval '25 hours'`, false},
	{"conversations of the command bar", `(select max(created_at) as newest from going_runs group by coalesce(conversation_id, id)) c`, `newest < now() - interval '7 days'`, false},
	{"short answers", `going_requests r join graph_nodes n on n.kind = 'interaction' and n.id = r.id::text`, `n.made_at < now() - interval '1 hour' and age(r.xmin) >= age($1::text::xid)`, false},
	{"search_records", `search_records`, `searched_at < now() - interval '90 days'`, false},
	{"search_upkeep_enqueues", `search_upkeep_enqueues`, `written_at < now() - interval '7 days'`, false},
	{"embeddings_write_counts, delete", `embeddings_write_counts`, `at < date_trunc('hour', now() - interval '35 days', 'UTC')`, false},
	{"embeddings_write_counts, fold", `(select date_trunc('hour', at, 'UTC') as hour, count(*) over (partition by date_trunc('hour', at, 'UTC'), class) as n, age(xmin) as old from embeddings_write_counts) h`, `hour < now() - interval '3 hours' and n > 1 and old >= age($1::text::xid)`, false},
	{"check_states_owed", `check_states_owed`, `due_at <= now()`, true},
	{"document_edit_notices", `document_edit_notices`, `due_at <= now()`, true},
	{"doc_settlements_pending", `doc_settlements_pending p`, `p.marked_at <= now() - interval '1 minute' and (p.tried_at is null or p.tried_at <= now()) and not exists (select from artifact_deletions d where d.artifact_id = p.artifact_id and d.deleted_at is not null)`, true},
	{"issue_continuations", `issue_continuations`, `expires_at <= now()`, true},
	{"merge_window_events", `merge_window_events`, `event_at < now() - interval '30 days'`, false},
	{"merge_window_dispatch_changes", `merge_window_dispatch_changes`, `changed_at < now() - interval '24 hours'`, false},
	{"merge_window_label_writes", `merge_window_label_writes`, `written_at < now() - interval '30 days'`, false},
	{"doc_compaction_owed", `doc_compaction_owed o`, `age(o.xmin) >= age($1::text::xid) and (select age(u.xmin) from doc_updates u where u.artifact_id = o.artifact_id order by u.version limit 1) >= age($1::text::xid)`, false},
	{"delivery_intents", `delivery_intents`, `state = 'pending' and created_at <= now() - interval '24 hours'`, false},
	{"delivery_changes", `delivery_changes`, `at < now() - interval '24 hours'`, false},
	{"applied_deliveries", `applied_deliveries a`, `a.applied_at < now() - interval '7 days' and not exists (select from delivery_owed_envelopes o where o.delivery_guid = a.delivery_id)`, false},
	{"ci_receipt_debts", `ci_receipt_debts d`, `d.received_at < now() - interval '72 hours' and not exists (select from ci_receipt_uncovered u where (u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid) = (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid))`, false},
	{"kept_delivery_expiries", `kept_delivery_expiries`, `recorded_at < now() - interval '73 hours'`, false},
}

// Due are the rows that are old enough for one job of the servers, and all rows of its table. Fed says
// that the requests of the load bring such rows too.
type Due struct {
	Job  string `json:"job"`
	Due  int64  `json:"due"`
	Rows int64  `json:"rows"`
	Fed  bool   `json:"fed,omitempty"`
}

// DueWork counts the rows of each job whose table and columns this database has. since is the
// transaction before our first server, as Now gives it.
func DueWork(ctx context.Context, log *Log, db *pgx.Conn, since string) (all []Due, err error) {
	for _, one := range jobs {
		due := Due{Job: string(one.name), Fed: one.fed}
		var with []any
		if strings.Contains(one.due, "$1") {
			with = append(with, since)
		}
		err := db.QueryRow(ctx, `select count(*) filter (where `+one.due+`), count(*) from `+one.from, with...).Scan(&due.Due, &due.Rows)
		var refused *pgconn.PgError
		switch {
		case errors.As(err, &refused) && (refused.Code == pgerrcode.UndefinedTable || refused.Code == pgerrcode.UndefinedColumn):
			log.Say("this build does not have one of the jobs that start because time has passed", Name("job", one.name))
		case err != nil:
			return nil, Fail("the work that is due because time has passed", err)
		default:
			all = append(all, due)
		}
	}
	return all, nil
}

// Now is the transaction that the database is at.
func Now(ctx context.Context, db *pgx.Conn) (at string, err error) {
	if err := db.QueryRow(ctx, `select pg_current_xact_id()::xid::text`).Scan(&at); err != nil {
		return "", Fail("the transaction that the database is at", err)
	}
	return at, nil
}

const (
	beforeServers = "before the servers"
	afterHours    = "after the hours of "
)

const searchRecount = "the count of the search upkeep"

// recounting is how the server begins to count the search upkeep again, which it does at a random time
// of its first day. Each batch of that upkeep locks the same tables, but waits for them.
const recounting = `lock table issues, artifacts, artifact_versions, embeddings,%in access share mode nowait`

// Recounts says how often a server began to count the search upkeep again in the hour of these
// statements.
func Recounts(ctx context.Context, db *pgx.Conn, every map[string]Statement) (times float64, err error) {
	ids, err := column(ctx, db, `select distinct queryid::text from pg_stat_statements where toplevel and queryid is not null and query like $1`, recounting)
	if err != nil {
		return 0, Fail("the counting of the search upkeep", err)
	}
	for _, id := range ids {
		times += every[id].Use.Calls
	}
	return times, nil
}

func (r *run) due(ctx context.Context, h *Half, when string) (err error) {
	if h.Since == "" {
		if h.Since, err = r.rig.Now(ctx); err != nil {
			return err
		}
	}
	if h.Jobs[when], err = r.rig.Due(ctx, h.Since); err != nil {
		return err
	}
	for _, one := range h.Jobs[when] {
		if one.Due > 0 {
			r.log.Say("rows are old enough for a job of the servers", Name("when", Word(when)), Name("job", Word(one.Job)), Count("due", one.Due), Count("rows", one.Rows), Yes("the_load_feeds_it", one.Fed))
		}
	}
	return nil
}

// old names the work of the servers in a counted hour that the load did not bring: each job that had
// less to do after the hour than before it, and the count of the search upkeep.
func (h *Half) old(build Build, place int) (jobs []string) {
	next := loadOf(build, place+1)
	if place == countedRuns {
		next = afterHours + string(build)
	}
	before := map[string]int64{}
	for _, one := range h.Jobs[loadOf(build, place)] {
		before[one.Job] = one.Due
	}
	for _, one := range h.Jobs[next] {
		if !one.Fed && one.Due < before[one.Job] {
			jobs = append(jobs, one.Job)
		}
	}
	if h.Loads[loadOf(build, place)].Recounts > 0 {
		jobs = append(jobs, searchRecount)
	}
	return jobs
}

func (r *Result) background(original, head *Half, ours Build) {
	r.Jobs, r.Old = map[Build]map[string][]Due{}, map[string][]string{}
	for build, h := range map[Build]*Half{Original: original, ours: head} {
		r.Jobs[build] = map[string][]Due{beforeServers: h.Jobs[beforeServers], afterHours: h.Jobs[afterHours+string(build)]}
		for place := 1; place <= countedRuns; place++ {
			name := loadOf(build, place)
			if r.Jobs[build][name] = h.Jobs[name]; len(h.old(build, place)) > 0 {
				r.Old[name] = h.old(build, place)
			}
		}
	}
}

func (r *run) sayBackground(result *Result) {
	for _, hour := range slices.Sorted(maps.Keys(result.Old)) {
		for _, job := range result.Old[hour] {
			r.log.Say("old work of the servers ran in a counted hour, so a person decides about its processors", Name("hour", Word(hour)), Name("job", Word(job)))
		}
	}
}
