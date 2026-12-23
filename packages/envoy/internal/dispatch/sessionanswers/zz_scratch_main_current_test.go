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

func TestScratchRenderMainCurrentQuery(t *testing.T) {
	if path := os.Getenv("SCRATCH_RENDER"); path != "" {
		if err := os.WriteFile(path, []byte(mainCurrentQuery), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScratchMainCurrentTimings(t *testing.T) {
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	subjects := runner.Subjects()
	database := benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv))
	for _, session := range subjects.AnswerSessions {
		forms, err := readDispatchForms(context.Background(), database.Pool, session.Session)
		if err != nil {
			t.Fatal(err)
		}
		topic := agentTopic(session.Session)
		mains := benchtime.Statement{SQL: mainQuery, Args: []any{session.Session, subjects.AnswersSince, topic}}
		current := benchtime.Statement{SQL: mainCurrentQuery, Args: []any{session.Session, subjects.AnswersSince, topic, serverVisibility}}
		reads := benchtime.Statement{SQL: query, Args: []any{session.Session, subjects.AnswersSince, topic, serverVisibility, forms}}
		first := "scratch " + session.Name + ": main's text before main's current read"
		runner.Pair(t, first, mains, current)
		t.Run(first+", buffers", func(t *testing.T) { runner.PairBuffers(t, first, mains, current) })
		second := "scratch " + session.Name + ": main's current read before the branch's read"
		runner.Pair(t, second, current, reads)
		t.Run(second+", buffers", func(t *testing.T) { runner.PairBuffers(t, second, current, reads) })
	}
}
