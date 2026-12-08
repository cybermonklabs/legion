package mergebotstore_test

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestQueueEntryStartTracksTheCurrentContinuousEntry(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	type read struct {
		at   time.Time
		head string
	}
	for i, row := range []struct {
		name  string
		reads []read
		at    time.Time
		want  time.Time
		after *time.Time
		found bool
	}{
		{name: "continuous since yesterday", reads: []read{{day.Add(-time.Hour), "h1"}, {day, "h1"}}, at: day.Add(time.Hour), want: day.Add(-time.Hour), found: true},
		{name: "same head removed and reentered", reads: []read{{day.Add(-time.Hour), "h1"}, {day, ""}, {day.Add(time.Hour), "h1"}}, at: day.Add(2 * time.Hour), want: day.Add(time.Hour), after: new(day), found: true},
		{name: "head never read", reads: []read{{day, "h2"}}, at: day.Add(time.Hour)},
		{name: "missing read between holding reads", reads: []read{{day, "h1"}, {day.Add(time.Hour), ""}, {day.Add(2 * time.Hour), "h1"}}, at: day.Add(3 * time.Hour), want: day.Add(2 * time.Hour), after: new(day.Add(time.Hour)), found: true},
		{name: "held then absent through cutoff", reads: []read{{day, "h1"}, {day.Add(time.Hour), ""}}, at: day.Add(2 * time.Hour)},
		{name: "future absence does not break entry", reads: []read{{day, "h1"}, {day.Add(time.Hour), ""}}, at: day.Add(30 * time.Minute), want: day, found: true},
		{name: "holding read at cutoff counts", reads: []read{{day, ""}, {day.Add(time.Hour), "h1"}}, at: day.Add(time.Hour), want: day.Add(time.Hour), found: true},
		{name: "future holding read does not count", reads: []read{{day, ""}, {day.Add(time.Hour), "h1"}}, at: day.Add(30 * time.Minute)},
		{name: "absent reads before the first entry are not removals", reads: []read{{day.Add(-3 * time.Hour), ""}, {day, ""}, {day.Add(time.Hour), "h1"}}, at: day.Add(2 * time.Hour), want: day.Add(time.Hour), found: true},
		{name: "previous entry ends at its first absent read", reads: []read{{day, "h1"}, {day.Add(time.Hour), ""}, {day.Add(2 * time.Hour), ""}, {day.Add(3 * time.Hour), "h1"}}, at: day.Add(4 * time.Hour), want: day.Add(3 * time.Hour), after: new(day.Add(time.Hour)), found: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			repo := fmt.Sprintf("acme/episode-%d", i)
			for _, read := range row.reads {
				groups := `[]`
				if read.head != "" {
					groups = fmt.Sprintf(`[{"entries":[{"number":7,"head":%q,"position":1}]}]`, read.head)
				}
				if _, err := pool.Exec(t.Context(), `insert into merge_bot_queue_reads (repo, read_at, groups) values ($1, $2, $3::jsonb)`, repo, read.at, groups); err != nil {
					t.Fatal(err)
				}
			}
			got, after, found, ambiguous, err := s.QueueEntryStart(t.Context(), repo, 7, "h1", row.at)
			if err != nil || found != row.found || !got.Equal(row.want) || ambiguous {
				t.Fatalf("QueueEntryStart = %v, %t, ambiguous=%t, %v; want %v, %t without ambiguity", got, found, ambiguous, err, row.want, row.found)
			}
			if (after == nil) != (row.after == nil) || (after != nil && !after.Equal(*row.after)) {
				t.Errorf("previous entry ended at %v, want %v", after, row.after)
			}
		})
	}
}

func TestQueueEntryStartDoesNotTreatUnnamedEntriesAsAbsence(t *testing.T) {
	t.Parallel()
	holding := `[{"entries":[{"number":7,"head":"h1","position":1}]}]`
	unnamed := `[{"entries":[{"position":1}]}]`
	for _, removal := range []bool{false, true} {
		name := "unnamed read keeps one continuous entry"
		if removal {
			name = "unnamed read is not the previous entry's removal"
		}
		t.Run(name, func(t *testing.T) {
			s, pool := openStore(t)
			groups := []string{holding, unnamed, holding}
			want, wantAfter := day, (*time.Time)(nil)
			if removal {
				groups = []string{holding, unnamed, `[]`, `[]`, holding}
				want, wantAfter = day.Add(4*time.Hour), new(day.Add(2*time.Hour))
			}
			for i, body := range groups {
				if _, err := pool.Exec(t.Context(), `insert into merge_bot_queue_reads (repo, read_at, groups) values ('acme/widgets', $1, $2::jsonb)`,
					day.Add(time.Duration(i)*time.Hour), body); err != nil {
					t.Fatal(err)
				}
			}
			got, after, found, ambiguous, err := s.QueueEntryStart(t.Context(), "acme/widgets", 7, "h1", day.Add(5*time.Hour))
			if err != nil || !found || !got.Equal(want) {
				t.Fatalf("unnamed read broke the entry: start=%v found=%t error=%v, want %v", got, found, err, want)
			}
			if (after == nil) != (wantAfter == nil) || (after != nil && !after.Equal(*wantAfter)) {
				t.Fatalf("unnamed read became a removal: got %v, want %v", after, wantAfter)
			}
			if ambiguous == removal {
				t.Errorf("ambiguity=%t, want %t for unnamed evidence after the previous removal", ambiguous, !removal)
			}
		})
	}
}

func TestQueueReadGroupsContainmentIndexSupportsEntryHistory(t *testing.T) {
	t.Parallel()
	_, pool := openStore(t)
	var definition string
	err := pool.QueryRow(t.Context(), `select indexdef from pg_indexes
		where schemaname = 'public' and tablename = 'merge_bot_queue_reads'
			and indexname = 'merge_bot_queue_reads_groups'`).Scan(&definition)
	if err != nil || !strings.Contains(definition, "USING gin (groups jsonb_path_ops)") {
		t.Fatalf("entry-history containment index = %q, %v; want gin(groups jsonb_path_ops)", definition, err)
	}
}

func TestQueueReadUnnamedIndexBoundsAmbiguityLookup(t *testing.T) {
	t.Parallel()
	_, pool := openStore(t)
	var definition string
	err := pool.QueryRow(t.Context(), `select indexdef from pg_indexes
		where schemaname = 'public' and tablename = 'merge_bot_queue_reads'
			and indexname = 'merge_bot_queue_reads_unnamed'`).Scan(&definition)
	if err != nil || !strings.Contains(definition, "USING btree (repo, read_at)") || !strings.Contains(definition, "WHERE jsonb_path_exists") {
		t.Fatalf("entry ambiguity index = %q, %v; want a bounded partial unnamed-read index", definition, err)
	}
}
