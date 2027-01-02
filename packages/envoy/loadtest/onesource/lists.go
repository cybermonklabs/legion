package onesource

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	readLimits  = Limits{P95: 300, P99: 1000}
	writeLimits = Limits{P95: 500, P99: 2000}
)

// Limits are the p95 and the p99 that a kind of request keeps.
type Limits struct{ P95, P99 float64 }

// Target is one item that a list is asked for. Who can be a login, so a Target is never printed whole.
type Target struct {
	Place    string
	ID       string
	Who      string
	Largest  bool
	run      string
	word     string
	sessions []string
}

func (t Target) name() string {
	if t.ID == "" {
		return t.Place
	}
	return t.Place + " " + t.ID
}

// List is one list of the check.
type List struct {
	Name      Word
	Ranked    string
	At        func(Times) time.Time
	Counted   bool
	Statement string
	Request   func(Target, Times) Call
	Kept      string
	Rows      string
	Word      string
	Tell      func(body []byte, item *Item) error
}

// Times are the moments that the lists of the past take. They are fixed once for a clone, so that
// each build is asked for the same rows.
type Times struct {
	Newest time.Time
	Since  time.Time
}

// AnswersStay is how long the server takes the start of an agent's answers at least, from the choice of it on.
const AnswersStay = 29 * time.Hour

const (
	answersBack   = 72 * time.Hour
	answersLeast  = 12 * time.Hour
	answersKept   = 7 * 24 * time.Hour
	answersOldest = answersKept - time.Hour
	shares        = "0,0.01,0.1,0.5"
)

// ReadTimes counts back from the newest answer: made-up rows end on a fixed day, and a copy of
// production ends at its own hour, a day or more before that copy was ready. The second half takes the
// times that the first half stored, so the start of the answers leaves it hours until the server
// refuses an older one.
func ReadTimes(ctx context.Context, db *pgx.Conn, now time.Time, stay time.Duration) (Times, error) {
	var newest time.Time
	if err := db.QueryRow(ctx, `select coalesce(max((answer->>'at')::timestamptz), max(created_at), now()) from asks`).Scan(&newest); err != nil {
		return Times{}, Fail("the newest answer", err)
	}
	if newest.After(now) {
		newest = now
	}
	since := newest.Add(-answersBack)
	if earliest := now.Add(stay - answersOldest); since.Before(earliest) {
		since = earliest
	}
	return Times{Newest: newest, Since: since}, nil
}

const (
	fewAnswers Word = "fewer than 12 hours of the copy's answers lie after its start"
	oldAnswers Word = "its start is so long ago that the server refuses it"
)

// Without says why nobody can compare the list at this moment. The server gives an agent's answers of
// the last seven days alone.
func (l List) Without(times Times, now time.Time) Word {
	switch {
	case l.Ranked != delivered:
	case times.Newest.Sub(times.Since) < answersLeast:
		return fewAnswers
	case now.Sub(times.Since) > answersOldest:
		return oldAnswers
	}
	return ""
}

const inFrames = "frames"

const (
	agentsAnswers Word = "an agent's answers"
	knownSessions Word = "the known sessions"
	ofUnseen           = `select distinct f.session_id from ask_followers f where f.session_id !~ '[[:space:]]' and f.session_id not like '` + ownSession + `%'
		and not exists (select 1 from route_roster r, jsonb_array_elements(r.sessions) entry where entry->>'session_id' = f.session_id)
		and not exists (select 1 from events e where e.actor->>'kind' = 'session' and e.actor->>'id' = f.session_id)
		and not exists (select 1 from messages m where m.in_reply_to is null and m.target = 'session:' || f.session_id)
		and not exists (select 1 from message_deliveries d where d.session_id = f.session_id)
		and not exists (select 1 from comment_deliveries c where c.session_id = f.session_id)
		and not exists (select 1 from artifacts a where a.session_id = f.session_id) limit 100`
	knownAtOnce = 100
)

const ofRuns = "runs"

const (
	ofIssues   = `select issue_key as id, '' as who, count(*) as rows from %s where issue_key is not null group by 1`
	ofProjects = `select a.id::text as id, '' as who, count(*) as rows from %s x join artifacts a on a.id = x.artifact_id where a.issue_key is null and x.artifact_id is not null and a.name <> '` + markedName + `' group by 1`
	ofPeople   = `select '' as id, author->>'id' as who, count(*) as rows from comments where author->>'kind' = 'user' and author->>'id' in (select email from people) and author->>'id' not like '` + ownSession + `%' group by 2`
	ofAgents   = `select author->>'id' as id, '' as who, count(*) as rows from asks where author->>'kind' = 'session' and author->>'id' not like '` + ownSession + `%' group by 1`
	follows    = `select session_id as id, '' as who, count(*) as rows from ask_followers where session_id not like '` + ownSession + `%' group by 1`
	delivered  = `select id, '' as who, count(distinct item) as rows from (select substr(topic, length('notifications.agent.') + 1) as id, e.payload->>'id' as item
		from {events} e, unnest(e.published_destinations) topic where e.actor->>'kind' = 'user' and e.type in ('ask.answered', 'ask.resolved', 'comment.created') and e.created_at >= $1 and starts_with(topic, 'notifications.agent.')) x
		where strpos(id, '.') = 0 and id not like '` + ownSession + `%' group by 1`
	ofProject = `project_key`
	ofAsker   = `case when author->>'kind' = 'session' and author->>'id' not like '` + ownSession + `%' then author->>'id' end`
	openNow   = `select %[1]s as id, '' as who, count(*) as rows from asks where state = 'open' and %[1]s is not null group by 1`
	openThen  = `select %[1]s as id, '' as who, count(*) as rows from asks where created_at <= $1 and coalesce((answer->>'at')::timestamptz, (resolution->>'at')::timestamptz, 'infinity') > $1 and %[1]s is not null group by 1`
	waiting   = `select '' as id, email as who, 0 as rows from people where email not like '` + ownSession + `%'`
)

func get(person, path string, query ...string) Call {
	values := url.Values{}
	for i := 0; i+1 < len(query); i += 2 {
		values.Set(query[i], query[i+1])
	}
	if len(values) > 0 {
		path += "?" + values.Encode()
	}
	return Call{Method: http.MethodGet, Path: path, Person: person}
}

func daysAgo(times Times, days int) time.Time {
	return times.Newest.AddDate(0, 0, -days).UTC().Truncate(time.Second)
}

// Lists are the lists of the check. reader is the person who asks where the item is no person.
func Lists(reader string) []List {
	lists := []List{
		{Name: "the Inbox", Ranked: waiting, Counted: true,
			Request: func(t Target, _ Times) Call { return get(t.Who, "/api/v1/inbox", "assignee", "me") }},
		{Name: "the Inbox with its threads", Ranked: waiting, Counted: true, Rows: "items",
			Request: func(t Target, _ Times) Call { return get(t.Who, "/api/v2/me/inbox") }},
		{Name: "the questions of an issue", Ranked: fmt.Sprintf(ofIssues, "asks"),
			Request: func(t Target, _ Times) Call {
				return get(reader, "/api/v1/issues/"+t.ID+"/asks", "state", "all", "thread", "1")
			}},
		{Name: "the comments of an issue", Kept: "comments", Ranked: fmt.Sprintf(ofIssues, "comments"),
			Request: func(t Target, _ Times) Call { return get(reader, "/api/v1/issues/"+t.ID+"/comments") }},
		{Name: "the comments of an issue, by page", Kept: "comments", Ranked: fmt.Sprintf(ofIssues, "comments"), Rows: "items",
			Request: func(t Target, _ Times) Call {
				return get(reader, "/api/v2/issues/"+t.ID+"/comments", "limit", "200")
			}},
		{Name: "the questions of a document", Ranked: fmt.Sprintf(ofProjects, "asks"),
			Request: func(t Target, _ Times) Call { return get(reader, "/api/v1/artifacts/"+t.ID+"/asks") }},
		{Name: "the comments of a document", Kept: "comments", Ranked: fmt.Sprintf(ofProjects, "comments"),
			Request: func(t Target, _ Times) Call { return get(reader, "/api/v1/artifacts/"+t.ID+"/comments") }},
		{Name: "a person's own answers", Ranked: ofPeople, Rows: "rows",
			Request: func(t Target, _ Times) Call { return get(t.Who, "/api/v1/me/answers", "limit", "200") }},
		{Name: "a person's own comments", Ranked: ofPeople, Rows: "rows",
			Request: func(t Target, _ Times) Call {
				return get(t.Who, "/api/v1/people/"+url.PathEscape(t.Who)+"/nodes", "limit", "200")
			}},
		{Name: "an agent's own questions", Ranked: ofAgents, Rows: "items",
			Request: func(t Target, _ Times) Call {
				call := get(reader, "/api/v2/asks", "author_session", t.ID, "state", "all", "limit", "200")
				call.Renamed = get(reader, "/api/v2/asks", "agent", t.ID, "state", "all", "limit", "200").Path
				return call
			}},
		{Name: ControlSubject, Ranked: follows, Statement: `select ask_id::text from %s where session_id = $1`},
		{Name: knownSessions, Ranked: ofUnseen, Rows: "sessions", Request: func(t Target, _ Times) Call {
			return Call{Method: http.MethodGet, Person: reader, Path: "/api/v1/agents/known?" + url.Values{"id": t.sessions}.Encode()}
		}},
		{Name: agentsAnswers, Tell: tellAnswers, Ranked: delivered, At: func(times Times) time.Time { return times.Since }, Rows: "items",
			Request: func(t Target, times Times) Call {
				return get("", "/api/v1/agents/"+url.PathEscape(t.ID)+"/answers", "since", times.Since.UTC().Format(time.RFC3339))
			}},
	}
	lists = append(lists, List{Name: "the stream of a short answer", Ranked: ofRuns, Rows: inFrames, Request: func(t Target, _ Times) Call {
		return get(t.Who, "/api/v2/going-requests/"+t.run+"/stream")
	}})
	for _, scope := range []struct{ of, ranked, key, later string }{{"a project", ofProject, "project", "project"}, {"an agent", ofAsker, "author_session", "agent"}} {
		for _, days := range []int{0, 1, 14, 45} {
			name, ranked := Word("the open questions of "+scope.of), openNow
			var at func(Times) time.Time
			if days > 0 {
				name += Word(fmt.Sprintf(", %d days ago", days))
				ranked, at = openThen, func(times Times) time.Time { return daysAgo(times, days) }
			}
			lists = append(lists, List{Name: name, Ranked: fmt.Sprintf(ranked, scope.ranked), At: at, Rows: "asks items", Request: func(t Target, times Times) Call {
				query, later := []string{scope.key, t.ID}, []string{scope.later, t.ID, "state", "open", "limit", "200"}
				if days > 0 {
					past := []string{"as_of", daysAgo(times, days).Format(time.RFC3339)}
					query, later = append(query, past...), append(later, past...)
				}
				call := get(reader, "/api/v1/asks/open", query...)
				call.Renamed = get(reader, "/api/v2/asks", later...).Path
				return call
			}})
		}
	}
	return lists
}

// Pick gives the largest item of a list and those at 1%, 10% and 50% of the ranking by rows.
func (l List) Pick(ctx context.Context, db *pgx.Conn, client *Client, times Times) ([]Target, error) {
	if l.Ranked == ofUnseen {
		unseen, err := column(ctx, db, l.Ranked)
		if err != nil {
			return nil, Fail("the items of "+l.Name, err)
		}
		found := len(unseen)
		for i := found; i < knownAtOnce; i++ {
			unseen = append(unseen, fmt.Sprintf("measures-10253-unknown-%d", i))
		}
		return []Target{{Place: fmt.Sprintf("%d of %d seen nowhere else", found, knownAtOnce), Largest: true, sessions: unseen}}, nil
	}
	args := []any{}
	if l.At != nil {
		args = append(args, l.At(times))
	}
	delivering, err := withDelivery(ctx, db)
	if err != nil {
		return nil, Fail("the items of "+l.Name, err)
	}
	ranked := delivering(l.Ranked)
	if l.Counted {
		counted, err := l.count(ctx, db, client, times)
		if err != nil {
			return nil, err
		}
		ranked, args = `select id, who, rows from unnest($1::text[], $2::text[], $3::bigint[]) x(id, who, rows)`, counted
	}
	rows, err := db.Query(ctx, `with ranked as materialized (select id, who, rows, row_number() over (order by rows desc, md5(id || who)) as place, count(*) over () as of from (`+ranked+`) x where rows > 0)
		select place, id, who from ranked where place in (select greatest(1, ceil(of * share))::bigint from unnest(array[`+shares+`]::float8[]) share, (select max(of) as of from ranked) n) order by place`, args...)
	if err != nil {
		return nil, Fail("the items of "+l.Name, err)
	}
	targets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (t Target, err error) {
		var place int64
		err = row.Scan(&place, &t.ID, &t.Who)
		t.Place, t.Largest = fmt.Sprintf("#%d", place), place == 1
		return t, err
	})
	if err != nil {
		return nil, Fail("the items of "+l.Name, err)
	}
	if len(targets) == 0 {
		return nil, noRow{Refuse("no row for " + l.Name)}
	}
	return targets, nil
}

func (l List) count(ctx context.Context, db *pgx.Conn, client *Client, times Times) ([]any, error) {
	rows, err := db.Query(ctx, l.Ranked)
	if err != nil {
		return nil, Fail("the items of "+l.Name, err)
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (t Target, err error) {
		var none int64
		return t, row.Scan(&t.ID, &t.Who, &none)
	})
	if err != nil {
		return nil, Fail("the items of "+l.Name, err)
	}
	ids, who, counts := make([]string, len(all)), make([]string, len(all)), make([]int64, len(all))
	for i, target := range all {
		answer, err := client.Do(ctx, l.Request(target, times))
		if err != nil {
			return nil, Fail("the number of rows of "+l.Name, err)
		}
		if counts[i], err = l.RowsIn(answer.Body); err != nil {
			return nil, err
		}
		ids[i], who[i] = target.ID, target.Who
	}
	return []any{ids, who, counts}, nil
}

const ofAnID = 8

func tellAnswers(body []byte, item *Item) error {
	var all struct {
		Items []struct {
			ID string    `json:"id"`
			At time.Time `json:"at"`
		} `json:"items"`
	}
	if json.Unmarshal(body, &all) != nil {
		return Refuse("the answers of a session have no ids and no times where they were expected")
	}
	item.IDs = []string{}
	for _, one := range all.Items {
		item.IDs = append(item.IDs, one.ID[max(0, len(one.ID)-ofAnID):]+"@"+strconv.FormatInt(one.At.Unix(), 36))
	}
	return nil
}

func tellPriorities(body []byte, item *Item) error {
	var all struct {
		Items []struct {
			Work struct {
				Closed *int64 `json:"closed_last_7_days"`
			} `json:"work"`
		} `json:"items"`
	}
	if json.Unmarshal(body, &all) != nil {
		return Refuse("the priorities have no work where it was expected")
	}
	closed := int64(0)
	for _, one := range all.Items {
		if one.Work.Closed == nil {
			return Refuse("a priority does not say how many of its issues closed in the last seven days")
		}
		closed += *one.Work.Closed
	}
	item.Aged = &closed
	return nil
}

func tooOld(before, after []string, now time.Time) (missing, old int64) {
	for _, one := range lacking(before, after) {
		missing++
		_, at, _ := strings.Cut(one, "@")
		if seconds, err := strconv.ParseInt(at, 36, 64); err == nil && now.Sub(time.Unix(seconds, 0)) >= answersKept-time.Minute {
			old++
		}
	}
	return missing, old
}

// RowsIn counts the rows of an answer.
func (l List) RowsIn(body []byte) (int64, error) {
	if l.Rows == inOne {
		return 1, nil
	}
	if l.Rows == inFrames {
		return int64(bytes.Count(append([]byte("\n"), body...), []byte("\nevent: "))), nil
	}
	raw := json.RawMessage(body)
	if l.Rows != "" {
		var all map[string]json.RawMessage
		if json.Unmarshal(body, &all) != nil {
			return 0, Refuse("the answer of " + l.Name + " is no object")
		}
		for _, name := range strings.Fields(l.Rows) {
			if rows, there := all[name]; there {
				raw = rows
				break
			}
		}
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return 0, Refuse("the answer of " + l.Name + " has no rows where they were expected")
	}
	return int64(len(rows)), nil
}
