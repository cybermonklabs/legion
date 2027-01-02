// Package threadpage pages the threads of an issue by their newest activity: what a request asks
// for, the select of one page and what it answers with. A thread is a comment or an ask with its
// replies, and the caller names the threads.
package threadpage

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ActivityTime is the form of a time in a page's position, to the microsecond that Postgres keeps.
const ActivityTime = "2006-01-02T15:04:05.000000Z"

type Page struct {
	Limit, Offset int
	Before, After *Position
	Author        string
	Person        string
}

type Position struct {
	at time.Time
	ID string
}

func (p Position) Activity() string { return p.at.UTC().Format(ActivityTime) }

func (p Position) Cursor() string { return p.Activity() + "," + p.ID }

func (p Position) newerThan(other Position) bool {
	return p.at.After(other.at) || (p.at.Equal(other.at) && p.ID > other.ID)
}

func parsePosition(raw string) (*Position, bool) {
	at, id, _ := strings.Cut(raw, ",")
	stamp, timeErr := time.Parse(ActivityTime, at)
	parsed, idErr := uuid.Parse(id)
	pos := Position{at: stamp, ID: parsed.String()}
	return &pos, timeErr == nil && idErr == nil && pos.Cursor() == raw
}

func Parse(query url.Values, people ...string) (*Page, error) {
	invalid := func(key string) error {
		return apicode.Refuse(apicode.InvalidQuery, "%s must be %s", key, valuesOf(key, people))
	}
	for _, key := range []string{"order", "limit", "before", "author", "person"} {
		if len(query[key]) > 1 {
			return nil, invalid(key)
		}
	}
	if !query.Has("order") {
		for _, key := range []string{"limit", "before", "author", "person"} {
			if !query.Has(key) {
				continue
			}
			if key == "person" && len(people) == 0 {
				return nil, invalid(key)
			}
			return nil, apicode.Refuse(apicode.InvalidQuery, "%s must be absent without order=activity; with it, %s", key, valuesOf(key, people))
		}
		return nil, nil
	}
	if query.Get("order") != "activity" {
		return nil, invalid("order")
	}
	p := &Page{Limit: contracts.DefaultThreadPageLimit, Author: query.Get("author"), Person: query.Get("person")}
	if limit, present, valid := apiform.QueryInt(query, "limit", 1, contracts.MaxThreadPageLimit); present {
		if !valid {
			return nil, invalid("limit")
		}
		p.Limit = limit
	}
	if query.Has("before") {
		before, ok := parsePosition(query.Get("before"))
		if !ok {
			return nil, invalid("before")
		}
		p.Before = before
	}
	if query.Has("author") && p.Author == "" {
		return nil, invalid("author")
	}
	if query.Has("person") && !slices.Contains(people, p.Person) {
		return nil, invalid("person")
	}
	return p, nil
}

var fixedValues = map[string]string{
	"order":  "activity",
	"limit":  fmt.Sprintf("one integer from 1 to %d", contracts.MaxThreadPageLimit),
	"before": "one position: a UTC timestamp with six fractional digits and Z, a comma, and a lower-case UUID",
	"author": "one non-empty login or session ID",
}

func valuesOf(key string, people []string) string {
	if key != "person" {
		return fixedValues[key]
	}
	if len(people) == 0 {
		return "absent (this route does not take a person filter)"
	}
	return "one value: " + strings.Join(people, " or ")
}

// Select is the end of a statement whose CTE threads holds the id and last_activity_at of each
// thread. Args are its first eight parameters, of which the CTE reads the key at $1 and the author at
// $2, and the parameters of the CTE's own filters follow them. A page with no thread is one row of
// nulls, which still holds the total.
const Select = `
 , bounded as (
  select id, last_activity_at from threads
  where ($3::timestamptz is null or (last_activity_at, id) < ($3, $4::uuid))
   and ($6::timestamptz is null or (last_activity_at, id) > ($6, $7::uuid))
 )
 select page.id::text, page.last_activity_at, kept.total
 from (select count(*) as total from bounded) kept
 left join lateral (
  select id, last_activity_at from bounded
  order by last_activity_at desc, id desc
  limit $5 offset $8
 ) page on true
 order by page.last_activity_at desc, page.id desc`

func (p Page) Args(key string) []any {
	before, beforeID := p.Before.args()
	after, afterID := p.After.args()
	return []any{key, p.Author, before, beforeID, p.Limit, after, afterID, p.Offset}
}

func (p *Position) args() (at, id any) {
	if p == nil {
		return nil, nil
	}
	return p.at, p.ID
}

func (p Page) CommentArgs(key, artifact string) []any {
	return append(p.Args(key), artifact, p.Person)
}

type Selected struct {
	Positions []Position
	Total     int
}

// Older is what an /api/v1 page, which has no offset, says of the threads below it: the position to
// read them from, nil where there is none, and their count.
func (s Selected) Older() (before *string, remaining int) {
	remaining = s.Total - len(s.Positions)
	if remaining > 0 && len(s.Positions) > 0 {
		before = new(s.Positions[len(s.Positions)-1].Cursor())
	}
	return before, remaining
}

func (s Selected) IDs() []string {
	ids := make([]string, len(s.Positions))
	for i, pos := range s.Positions {
		ids[i] = pos.ID
	}
	return ids
}

func Read(ctx context.Context, q store.Queryer, statement string, args ...any) (Selected, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return Selected{}, err
	}
	defer rows.Close()
	var result Selected
	for rows.Next() {
		var id *string
		var at *time.Time
		if err := rows.Scan(&id, &at, &result.Total); err != nil {
			return Selected{}, err
		}
		if id != nil {
			result.Positions = append(result.Positions, Position{at: *at, ID: *id})
		}
	}
	if err := rows.Err(); err != nil {
		return Selected{}, err
	}
	return result, nil
}

// AuthorMatches is the condition that the jsonb actor is the login or session bound at $2.
func AuthorMatches(actor string) string { return ActorIs(actor, `$2`) }

// ActorIs is the condition that the jsonb actor is the login or session bound at the parameter.
func ActorIs(actor, parameter string) string {
	return fmt.Sprintf(`(case %[1]s->>'kind'
  when 'user' then user_threads_login(%[1]s->>'id') = user_threads_login(%[2]s)
  when 'session' then %[1]s->>'id' = %[2]s
  else false end)`, actor, parameter)
}
