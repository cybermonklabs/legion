package asof_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestOpenAskCandidatesAreThoseTheFactsOfTheirStateGive(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const cutAt, day = "2026-11-20T12:00:00Z", 24 * time.Hour
	cut, opened := when(t, cutAt), when(t, "2026-10-01T09:00:00Z")
	for _, project := range []string{"ASOF", "ELSE"} {
		w.project(project, "carol", opened)
		w.insertIssue(newIssue(project+"-1", project, 1, "Questions", opened))
	}
	type change struct {
		state string
		after time.Duration
	}
	const open, answered, resolved = "open", "answered", "resolved"
	want := []string{}
	for index, question := range []struct {
		name      string
		project   string
		opened    time.Time
		changes   []change
		candidate bool
	}{
		{name: "answered long before the cut", changes: []change{{answered, -10 * day}}},
		{name: "declined long before the cut", changes: []change{{resolved, -10 * day}}},
		{name: "answered just over an hour before the cut", changes: []change{{answered, -time.Hour - time.Microsecond}}},
		{name: "answered an hour before the cut", changes: []change{{answered, -time.Hour}}, candidate: true},
		{name: "answered just before the cut", changes: []change{{answered, -time.Microsecond}}, candidate: true},
		{name: "answered at the cut", changes: []change{{answered, 0}}, candidate: true},
		{name: "declined at the cut", changes: []change{{resolved, 0}}, candidate: true},
		{name: "answered within the hour after the cut", changes: []change{{answered, 59 * time.Minute}}, candidate: true},
		{name: "answered later", changes: []change{{answered, 10 * day}}, candidate: true},
		{name: "declined later", changes: []change{{resolved, 10 * day}}, candidate: true},
		{name: "never closed", candidate: true},
		{name: "closed, opened again and closed before the cut", changes: []change{{resolved, -10 * day}, {open, -9 * day}, {answered, -8 * day}}},
		{name: "closed, opened again and closed after the cut", changes: []change{{resolved, -10 * day}, {open, -9 * day}, {answered, 2 * day}}, candidate: true},
		{name: "closed and opened again before the cut", changes: []change{{resolved, -10 * day}, {open, -9 * day}}, candidate: true},
		{name: "answered before the cut and otherwise after it", changes: []change{{answered, -10 * day}, {answered, 2 * day}}, candidate: true},
		{name: "opened within the hour after the cut", opened: cut.Add(time.Hour), candidate: true},
		{name: "opened later", opened: cut.Add(time.Hour + time.Microsecond)},
		{name: "answered later, of another project", project: "ELSE", changes: []change{{answered, 10 * day}}},
		{name: "never closed, of another project", project: "ELSE"},
	} {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", index)
		if question.project == "" {
			question.project = "ASOF"
		}
		if question.opened.IsZero() {
			question.opened = opened
		}
		w.exec(`insert into asks (id, issue_key, author, question, created_at) values ($1, $2, $3, $4, $5)`,
			id, question.project+"-1", w.encode(alice), question.name, question.opened)
		for _, change := range question.changes {
			at := cut.Add(change.after)
			switch change.state {
			case answered:
				facts.Settle(t, w.database.Pool, id, answered, map[string]any{"user": "alice", "selected": []string{}, "text": "Yes.", "at": at}, nil)
			case resolved:
				facts.Settle(t, w.database.Pool, id, resolved, nil, map[string]any{"kind": "declined", "reason": "No.", "actor": alice, "at": at})
			case open:
				facts.Settle(t, w.database.Pool, id, open, nil, nil)
				w.exec(`update graph_tuples set at = $2 where from_kind = 'ask' and from_id = $1 and kind = 'answer_state' and to_id = 'open'`, id, at)
			}
		}
		if question.candidate {
			want = append(want, question.name)
		}
	}
	slices.Sort(want)

	literal := mustCut(t, cutAt).Literal()
	const inProject = `coalesce(i.project_key, ar.project_key) = 'ASOF'`
	chosen := func(candidates string) []string {
		t.Helper()
		rows, err := w.database.Pool.Query(atCut(t, cutAt), `select a.question from (`+candidates+`) candidate join public.asks a on a.id = candidate.id order by a.question collate "C"`)
		if err != nil {
			t.Fatal(err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	require := func(filter, candidates string) {
		t.Helper()
		got := chosen(candidates)
		for _, name := range got {
			if !slices.Contains(want, name) {
				t.Errorf("%s chooses the question %q, which was closed or not yet there", filter, name)
			}
		}
		for _, name := range want {
			if !slices.Contains(got, name) {
				t.Errorf("%s leaves out the question %q, which may have been open", filter, name)
			}
		}
		if len(got) > len(want) && len(slices.Compact(got)) == len(want) {
			t.Errorf("%s chooses a question twice: %q", filter, got)
		}
	}
	require("the filter by the rows", `
		select a.id from public.asks a join public.issues i on i.key = a.issue_key
		where i.project_key = 'ASOF' and a.created_at <= `+literal+` + interval '1 hour' and (a.state = 'open'
			or greatest((a.answer->>'at')::timestamptz, (a.resolution->>'at')::timestamptz) >= `+literal+` - interval '1 hour')`)
	require("OpenAskCandidates", asof.OpenAskCandidates(literal, inProject))

	facts.LetRowsDiffer(t, w.database.Pool)
	w.exec(`alter table asks drop constraint asks_answer_state_check, drop constraint asks_resolution_state_check`)
	w.exec(`update asks set answer = null, resolution = null`)
	require("OpenAskCandidates, with no answer and no resolution in the rows,", asof.OpenAskCandidates(literal, inProject))
}
