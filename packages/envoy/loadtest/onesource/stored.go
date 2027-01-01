package onesource

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

type copied struct {
	kind          Word
	table, column string
	statement     string
	values        func(text string) []value
	columns       []string
}

func (c copied) covers(table, column string) bool {
	return c.table == table && (c.column == column || slices.Contains(c.columns, column))
}

type value struct{ fact, text string }

const (
	factFollower, factWords, factEnds, factCard, factPart = "follower", "words", "ends_at", "card_person", "part"
	factPartMade                                          = "part_created_at"
)

func copies() []copied {
	plain := func(fact string) func(string) []value {
		return func(text string) []value { return []value{{fact, text}} }
	}
	moment := func(fact string) func(string) []value {
		return func(text string) []value { return []value{{fact, timeText(text)}} }
	}
	return []copied{
		{aQuestion, "asks", "answer", `select id::text, answer::text from public.asks where answer is not null and answer <> 'null'`, answerValues, nil},
		{aQuestion, "asks", "resolution", `select id::text, resolution::text from public.asks where resolution is not null and resolution <> 'null'`, func(text string) []value {
			resolution := object([]byte(text))
			if resolution == nil {
				return []value{{factResolution + "." + unknownKey, canonicalJSON([]byte(text))}}
			}
			return []value{{factResolution, resolutionText(resolution)}}
		}, nil},
		{aQuestion, "ask_followers", "", `select ask_id::text, ` + utc("since") + ` || ' ' || session_id from public.ask_followers`, func(text string) []value {
			since, session, _ := strings.Cut(text, " ")
			return []value{{factFollower, timeText(since) + " " + session}}
		}, []string{"ask_id", "session_id", "since"}},
		{aShortAnswer, "going_requests", "words", `select id::text, words from public.going_requests where words is not null`, plain(factWords), nil},
		{aShortAnswer, "going_requests", "created_at", `select id::text, ` + utc("created_at") + ` from public.going_requests where created_at is not null`, moment(factMade), nil},
		{aShortAnswer, "going_requests", "ends_at", `select id::text, ` + utc("ends_at") + ` from public.going_requests where ends_at is not null`, moment(factEnds), nil},
		{aShortAnswer, "going_requests", "card_person", `select id::text, card_person from public.going_requests where card_person is not null`, plain(factCard), nil},
		{aShortAnswer, "going_events", "", `select request_id::text, sequence || ' ' || ` + utc("created_at") + ` || ' ' || name || ' ' || data from public.going_events`, func(text string) []value {
			parts := strings.SplitN(text, " ", 4)
			return []value{{factPart, parts[0] + " " + parts[2] + " " + canonicalJSON([]byte(parts[3]))}, {factPartMade, parts[0] + " " + timeText(parts[1])}}
		}, []string{"request_id", "sequence", "name", "data", "created_at"}},
	}
}

func answerValues(text string) (out []value) {
	answer := object([]byte(text))
	if answer == nil {
		return []value{{"answer." + unknownKey, canonicalJSON([]byte(text))}}
	}
	for key, held := range answer {
		said, is := held.(string)
		all, several := held.([]any)
		switch {
		case held == nil || several && len(all) == 0:
		case key == "user" && is:
			out = append(out, value{factAnswerer, lowered(said)})
		case key == "at" && is:
			out = append(out, value{factAnswered, timeText(said)})
		case key == "text" && is:
			out = append(out, value{factText, said})
		case key == "selected" && several:
			out = append(out, value{factSelected, canonical(held)})
		case key == "act":
			out = append(out, value{factAct, canonical(held)})
		default:
			out = append(out, value{"answer." + unknownKey, canonical(held)})
		}
	}
	return out
}

func (g *graphItem) ever(kind Word) (out []value) {
	if kind == aShortAnswer {
		words, _ := g.attributes["words"].(string)
		ends, _ := g.attributes["ends_at"].(string)
		out = append(out, value{factWords, words}, value{factMade, timeText(g.made)}, value{factEnds, timeText(ends)}, value{factCard, g.card()})
		for _, part := range g.parts() {
			number := strconv.FormatInt(part.Sequence, 10)
			out = append(out, value{factPart, number + " " + part.Name + " " + part.Data}, value{factPartMade, number + " " + part.made})
		}
		return out
	}
	for fact, all := range g.facts {
		for _, one := range all {
			if !one.holds || one.toKind != cmp.Or(map[string]string{"answered_by": "person", "followed_by": "session"}[fact], "value") {
				continue
			}
			switch fact {
			case "answered_by":
				out = append(out, value{factAnswerer, one.to})
			case "answered_at":
				out = append(out, value{factAnswered, timeText(one.to)})
			case "answer":
				out = append(out, value{factText, one.to})
			case "selected":
				out = append(out, value{factSelected, selectedText(one.to)})
			case "answer_act":
				out = append(out, value{factAct, canonical(object([]byte(one.to)))})
			case "resolution":
				out = append(out, value{factResolution, resolutionText(object([]byte(one.to)))})
			case "followed_by":
				out = append(out, value{factFollower, timeText(one.at) + " " + one.to})
			}
		}
	}
	return out
}

func (g *graphItem) card() string {
	id, _ := g.by["id"].(string)
	kind, _ := g.by["kind"].(string)
	if kind == "user" {
		return lowered(id)
	}
	if owner, is := g.by["owner"].(string); is {
		return lowered(owner)
	}
	return kind + ":" + id
}

type kept struct {
	copied
	rows     Rows
	n, empty int
}

func (c copied) there(ctx context.Context, db *pgx.Conn) (bool, error) {
	found, err := column(ctx, db, `select attname::text from pg_attribute where attrelid = to_regclass('public.' || $1) and not attisdropped and attnum > 0 and ($2 = '' or attname = $2) limit 1`, c.table, c.column)
	return len(found) > 0, err
}

func (c copied) name() Word {
	if c.column == "" {
		return Word(c.table)
	}
	return Word(c.table + "." + c.column)
}

func (k *Keep) stored(ctx context.Context) (all []kept, err error) {
	err = onDatabase(ctx, k.Database, func(db *pgx.Conn) error {
		for _, one := range copies() {
			there, err := one.there(ctx, db)
			if err != nil {
				return Fail("the columns that repeat a fact", err)
			}
			if !there {
				continue
			}
			held := kept{copied: one, rows: Rows{}}
			rows, err := db.Query(ctx, one.statement)
			if err != nil {
				return Fail("the values of "+one.name(), err)
			}
			var id, text string
			if _, err := pgx.ForEachRow(rows, []any{&id, &text}, func() error {
				for _, value := range one.values(text) {
					mark, err := k.Saver.Marks.of(value.fact, value.text)
					if err != nil {
						return err
					}
					held.rows[id] = append(held.rows[id], mark)
					held.n++
				}
				return nil
			}); err != nil {
				return Fail("the values of "+one.name(), err)
			}
			if one.column != "" {
				if err := db.QueryRow(ctx, `select count(*) from public.`+one.table+` where `+one.column+` is null`).Scan(&held.empty); err != nil {
					return Fail("the values of "+one.name(), err)
				}
			}
			all = append(all, held)
		}
		return nil
	})
	return all, err
}

func (k *Keep) deleted(ctx context.Context, stored []kept) (all []Difference, err error) {
	err = onDatabase(ctx, k.Database, func(db *pgx.Conn) error {
		for _, one := range stored {
			there, err := one.there(ctx, db)
			if err != nil {
				return Fail("the columns that repeat a fact", err)
			}
			var later []string
			if there {
				later = k.Saver.Later
			}
			lost, err := k.lost(ctx, db, one, later)
			if err != nil {
				return err
			}
			k.Log.Say("the values of a column from before the migration", Name("column", one.name()), Yes("deleted", !there), Count("rows", len(one.rows)), Count("values", one.n), Count("rows_without_a_value", one.empty))
			k.differences("values from before the migration against the graph", one.kind, k.Builds[len(k.Builds)-1], len(one.rows), lost)
			all = append(all, lost...)
		}
		return nil
	})
	return all, err
}

func (k *Keep) lost(ctx context.Context, db *pgx.Conn, one kept, later []string) (lost []Difference, err error) {
	for ids := range slices.Chunk(slices.Sorted(maps.Keys(one.rows)), k.Saver.Batch) {
		items, err := fromGraph(ctx, db, nodeOf[one.kind], ids)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			var has []mark
			if item := items[id]; item.stands(one.kind) {
				for _, value := range item.ever(one.kind) {
					mark, err := k.Saver.Marks.of(value.fact, value.text)
					if err != nil {
						return nil, err
					}
					has = append(has, mark)
				}
			}
			var fields []string
			for _, want := range one.rows[id] {
				if name := k.Saver.Marks.nameOf(want); !slices.Contains(has, want) && !slices.Contains(slices.Concat(fields, later), name) {
					fields = append(fields, name)
				}
			}
			if len(fields) > 0 {
				lost = append(lost, Difference{one.kind, id, fields})
			}
		}
	}
	return lost, nil
}
