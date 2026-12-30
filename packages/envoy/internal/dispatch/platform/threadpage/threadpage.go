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
	Limit  int
	Before *Position
	Author string
	Person string
}

type Position struct {
	at time.Time
	ID string
}

func (p Position) Activity() string { return p.at.UTC().Format(ActivityTime) }

func (p Position) Cursor() string { return p.Activity() + "," + p.ID }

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
		before := query.Get("before")
		at, id, _ := strings.Cut(before, ",")
		stamp, timeErr := time.Parse(ActivityTime, at)
		parsed, idErr := uuid.Parse(id)
		pos := Position{at: stamp, ID: parsed.String()}
		if timeErr != nil || idErr != nil || pos.Cursor() != before {
			return nil, invalid("before")
		}
		p.Before = &pos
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
// thread. Args are its parameters, the first of which the CTE reads.
const Select = `
 select id::text, last_activity_at, count(*) over ()
 from threads
 where $3::timestamptz is null or (last_activity_at, id) < ($3, $4::uuid)
 order by last_activity_at desc, id desc
 limit $5`

func (p Page) Args(key string) []any {
	var at, id any
	if p.Before != nil {
		at, id = p.Before.at, p.Before.ID
	}
	return []any{key, p.Author, at, id, p.Limit}
}

func (p Page) CommentArgs(key, artifact string) []any {
	return append(p.Args(key), artifact, p.Person)
}

type Selected struct {
	Positions []Position
	Before    *string
	Remaining int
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
	var total int
	for rows.Next() {
		var pos Position
		if err := rows.Scan(&pos.ID, &pos.at, &total); err != nil {
			return Selected{}, err
		}
		result.Positions = append(result.Positions, pos)
	}
	if err := rows.Err(); err != nil {
		return Selected{}, err
	}
	result.Remaining = total - len(result.Positions)
	if result.Remaining > 0 {
		result.Before = new(result.Positions[len(result.Positions)-1].Cursor())
	}
	return result, nil
}

// AuthorMatches is the condition that the jsonb actor is the login or session bound at $2.
func AuthorMatches(actor string) string {
	return fmt.Sprintf(`(case %[1]s->>'kind'
  when 'user' then user_threads_login(%[1]s->>'id') = user_threads_login($2)
  when 'session' then %[1]s->>'id' = $2 and %[2]s
  else false end)`, actor, store.NamesAgentSQL(actor, "$2::text"))
}
