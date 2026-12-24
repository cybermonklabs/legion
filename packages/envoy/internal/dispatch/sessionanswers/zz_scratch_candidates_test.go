package sessionanswers

import (
	"context"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
)

var mainCurrentQuery = `
	with reached_by_destination as (
		` + destinationColumns + `
		from events e
		where ` + personWords + `
		  and e.created_at >= $2
		  and e.published_destinations @> array[$3::text]
	), ` + itemSources(presentAnswerEvents, false, sourceFilter{}) + itemRows("$4", false) + itemOrder

var scratchOneArray = `
	with reached_by_destination as (
		` + destinationColumns + `
		from events e
		where ` + personWords + `
		  and e.created_at >= $2
		  and e.published_destinations && ($5::text[] || $3::text)
	), ` + itemSources(presentAnswerEvents, false, sourceFilter{}) + itemRows("$4", false) + itemOrder

var scratchNoDeliveries = sourceFilter{mentions: ` and false`, deliveries: ` and false`}

var scratchFormsWindowed = `
	with reached_by_destination as (
		` + destinationColumns + `
		from events e
		where ` + personWords + `
		  and e.created_at >= $2
		  and e.published_destinations && $3::text[]
	), ` + itemSources(presentAnswerEvents, false, scratchNoDeliveries) + itemRows("$4", false) + itemOrder

var scratchFormsFenced = `
	with reached_by_destination as (
		select type, id, resolution from (
			` + destinationColumns + `, e.created_at
			from events e
			where ` + personWords + `
			  and e.published_destinations && $3::text[]
			offset 0
		) f
		where f.created_at >= $2
	), ` + itemSources(presentAnswerEvents, false, scratchNoDeliveries) + itemRows("$4", false) + itemOrder

var scratchProbeWindowed = `
	select e.type, e.payload->>'id' as id
	from events e
	where ` + personWords + `
	  and e.created_at >= $2
	  and e.published_destinations && $1::text[]`

var scratchProbeFenced = `
	select type, id from (
		select e.type, e.payload->>'id' as id, e.created_at
		from events e
		where ` + personWords + `
		  and e.published_destinations && $1::text[]
		offset 0
	) f
	where f.created_at >= $2`

func TestScratchRenderMainCurrentQuery(t *testing.T) {
	if path := os.Getenv("SCRATCH_RENDER"); path != "" {
		if err := os.WriteFile(path, []byte(mainCurrentQuery), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScratchCandidates(t *testing.T) {
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	subjects := runner.Subjects()
	database := benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv))
	ctx := context.Background()
	for _, session := range subjects.AnswerSessions {
		forms, err := readDispatchForms(ctx, database.Pool, session.Session)
		if err != nil {
			t.Fatal(err)
		}
		topic := agentTopic(session.Session)
		mains := benchtime.Statement{SQL: mainQuery, Args: []any{session.Session, subjects.AnswersSince, topic}}
		current := benchtime.Statement{SQL: mainCurrentQuery, Args: []any{session.Session, subjects.AnswersSince, topic, serverVisibility}}
		union := benchtime.Statement{SQL: query, Args: []any{session.Session, subjects.AnswersSince, topic, serverVisibility, forms}}
		oneArray := benchtime.Statement{SQL: scratchOneArray, Args: []any{session.Session, subjects.AnswersSince, topic, serverVisibility, forms}}
		windowed := benchtime.Statement{SQL: scratchFormsWindowed, Args: []any{session.Session, subjects.AnswersSince, forms, serverVisibility}}
		fenced := benchtime.Statement{SQL: scratchFormsFenced, Args: []any{session.Session, subjects.AnswersSince, forms, serverVisibility}}
		probeWindowed := benchtime.Statement{SQL: scratchProbeWindowed, Args: []any{forms, subjects.AnswersSince}}
		probeFenced := benchtime.Statement{SQL: scratchProbeFenced, Args: []any{forms, subjects.AnswersSince}}
		for _, candidate := range []struct {
			name      string
			statement benchtime.Statement
		}{
			{"main's text", mains}, {"main's current read", current}, {"the union", union}, {"one array", oneArray},
			{"forms windowed", windowed}, {"forms fenced", fenced}, {"probe windowed", probeWindowed}, {"probe fenced", probeFenced},
		} {
			rows, err := database.Pool.Query(ctx, candidate.statement.SQL, candidate.statement.Args...)
			if err != nil {
				t.Fatalf("%s for %s: %v", candidate.name, session.Name, err)
			}
			count := 0
			for rows.Next() {
				count++
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatalf("%s for %s: %v", candidate.name, session.Name, err)
			}
			t.Logf("scratch rows: %s for %s answers %d rows", candidate.name, session.Name, count)
		}
		base := "scratch " + session.Name
		runner.Pair(t, base+": main's text before main's current read", mains, current)
		var currentBuffers benchtime.Buffers
		t.Run(base+": main's text before main's current read, buffers", func(t *testing.T) {
			_, currentBuffers = runner.PairBuffers(t, base+": main's text before main's current read", mains, current)
		})
		for _, candidate := range []struct {
			name      string
			statement benchtime.Statement
		}{{"the union", union}, {"one array", oneArray}} {
			name := base + ": main's current read before " + candidate.name
			runner.PairWithin(t, name, []benchtime.Statement{current}, []benchtime.Statement{candidate.statement})
			t.Run(name+", buffers", func(t *testing.T) { runner.ReportBuffers(t, name, currentBuffers, candidate.statement) })
		}
		for _, candidate := range []struct {
			name      string
			statement benchtime.Statement
		}{{"forms windowed", windowed}, {"forms fenced", fenced}, {"probe windowed", probeWindowed}, {"probe fenced", probeFenced}} {
			name := base + ": main's current read before main's current read then " + candidate.name
			runner.PairWithin(t, name, []benchtime.Statement{current}, []benchtime.Statement{current, candidate.statement})
			t.Run(base+": "+candidate.name+", buffers", func(t *testing.T) {
				runner.AfterBuffers(t, base+": "+candidate.name, candidate.statement)
			})
		}
	}
}
