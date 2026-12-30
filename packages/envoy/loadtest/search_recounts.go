package main

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// upkeepRecountMessage begins each line the server logs of the search upkeep's daily recount.
const upkeepRecountMessage = "dispatch embedqueue: upkeep recount"

const (
	upkeepRecountStarted = upkeepRecountMessage + " started"
	upkeepRecountEnded   = upkeepRecountMessage + "ed"
	upkeepRecountFailed  = upkeepRecountMessage + " failed; it runs again later"
)

// upkeepRecountPass is one daily recount as one Dispatch pod's log gives it. A recount that the server
// gives up when its activation changed logs no end, and one that fails before it holds its locks no start.
type upkeepRecountPass struct {
	Pod   string     `json:"pod"`
	Start *time.Time `json:"start,omitempty"`
	End   *time.Time `json:"end,omitempty"`
	Error string     `json:"error,omitempty"`
}

func (p upkeepRecountPass) overlaps(window reportWindow) bool {
	return (p.Start == nil || !p.Start.After(window.To)) && (p.End == nil || !p.End.Before(window.From))
}

func (p upkeepRecountPass) first() time.Time {
	if p.Start != nil {
		return *p.Start
	}
	return *p.End
}

type upkeepRecountReading struct {
	Passes     []upkeepRecountPass `json:"passes"`
	Unmeasured string              `json:"unmeasured,omitempty"`
}

// readUpkeepRecountLine adds a line of the recount to the passes of its pod's log, whose lines come in time order.
func (rl *requestLines) readUpkeepRecountLine(fields []lineField) (is bool, at time.Time, err error) {
	if unbuilt {
		return false, at, nil
	}
	values := make(map[string]string, len(fields))
	for _, f := range fields {
		values[f.Key] = f.Value
	}
	message := values["msg"]
	if !strings.HasPrefix(message, upkeepRecountMessage) {
		return false, at, nil
	}
	if at, err = time.Parse(time.RFC3339Nano, values["time"]); err != nil {
		return true, at, fmt.Errorf("it has no time: %w", err)
	}
	pass := upkeepRecountPass{Pod: rl.pod}
	last := len(rl.recounts) - 1
	open := last >= 0 && rl.recounts[last].Pod == rl.pod && rl.recounts[last].End == nil
	if open && message != upkeepRecountStarted {
		pass = rl.recounts[last]
	}
	switch message {
	case upkeepRecountStarted:
		pass.Start = &at
	case upkeepRecountEnded:
		pass.End = &at
		if pass.Start == nil {
			elapsed, err := strconv.ParseInt(values["elapsed_ms"], 10, 64)
			if err != nil {
				return true, at, fmt.Errorf("it has no whole elapsed_ms: %w", err)
			}
			pass.Start = new(at.Add(-time.Duration(elapsed) * time.Millisecond))
		}
	case upkeepRecountFailed:
		pass.End, pass.Error = &at, values["error"]
	default:
		return true, at, fmt.Errorf("its message %q is none of the recount's known ones", message)
	}
	if open && message != upkeepRecountStarted {
		rl.recounts[last] = pass
	} else {
		rl.recounts = append(rl.recounts, pass)
	}
	return true, at, nil
}

// upkeepRecountsIn gives the passes that ran in part of the window or in all of it.
func (rl *requestLines) upkeepRecountsIn(window reportWindow) *upkeepRecountReading {
	reading := &upkeepRecountReading{Passes: []upkeepRecountPass{}}
	for _, p := range rl.recounts {
		if p.overlaps(window) {
			reading.Passes = append(reading.Passes, p)
		}
	}
	slices.SortStableFunc(reading.Passes, func(a, b upkeepRecountPass) int { return a.first().Compare(b.first()) })
	return reading
}

func upkeepRecountSentence(r *upkeepRecountReading) string {
	if unbuilt {
		return ""
	}
	const subject = "The search upkeep's daily recount"
	switch {
	case r == nil:
		return subject + " in the window: unmeasured, since the judge's input holds no reading of the Dispatch pods' logs for it."
	case r.Unmeasured != "":
		return subject + " in the window: unmeasured, since " + r.Unmeasured + "."
	case len(r.Passes) == 0:
		return subject + " did not run in the window."
	}
	passes := make([]string, len(r.Passes))
	for i, p := range r.Passes {
		switch {
		case p.End == nil:
			passes[i] = fmt.Sprintf("%s from %s, with no end in its log", p.Pod, clockTime(*p.Start))
		case p.Start == nil:
			passes[i] = fmt.Sprintf("%s failed at %s before its start: %s", p.Pod, clockTime(*p.End), p.Error)
		case p.Error != "":
			passes[i] = fmt.Sprintf("%s from %s, failed at %s: %s", p.Pod, clockTime(*p.Start), clockTime(*p.End), p.Error)
		default:
			passes[i] = fmt.Sprintf("%s from %s to %s", p.Pod, clockTime(*p.Start), clockTime(*p.End))
		}
	}
	return fmt.Sprintf("%s ran in the window %s: %s.", subject, plural(len(passes), "time"), strings.Join(passes, "; "))
}

func clockTime(at time.Time) string { return at.UTC().Format(time.RFC3339) }

// backgroundUpkeep is the search upkeep's state at a count, and every row of its two queues.
type backgroundUpkeep struct {
	Marking        bool       `json:"marking"`
	ActivatedAt    *time.Time `json:"activated_at"`
	Marks          int64      `json:"search_upkeep_marks"`
	EmbeddingQueue int64      `json:"embedding_queue"`
}

// countSearchUpkeep gives nil on a database whose build has no search upkeep.
func countSearchUpkeep(ctx context.Context, conn *pgx.Conn) (*backgroundUpkeep, error) {
	if unbuilt {
		return nil, nil
	}
	var found bool
	if err := conn.QueryRow(ctx, `select count(to_regclass('public.' || name)) = 3
		from unnest(array['search_upkeep_state', 'search_upkeep_marks', 'embedding_queue']) name`).Scan(&found); err != nil {
		return nil, fmt.Errorf("search upkeep: look for its tables: %w", err)
	}
	if !found {
		return nil, nil
	}
	var u backgroundUpkeep
	if err := conn.QueryRow(ctx, `select marking, activated_at, (select count(*) from search_upkeep_marks), (select count(*) from embedding_queue)
		from search_upkeep_state where id`).Scan(&u.Marking, &u.ActivatedAt, &u.Marks, &u.EmbeddingQueue); err != nil {
		return nil, fmt.Errorf("search upkeep: read its state: %w", err)
	}
	return &u, nil
}

func searchUpkeepSentence(start, end *backgroundFile) string {
	if unbuilt {
		return ""
	}
	at := func(f *backgroundFile) string {
		if f == nil || f.SearchUpkeep == nil {
			return "not recorded"
		}
		u := f.SearchUpkeep
		state := "it does not mark"
		if u.Marking {
			state = "it marks"
		}
		if u.ActivatedAt == nil {
			state += ", its first count has not ended"
		} else {
			state += ", its first count ended at " + clockTime(*u.ActivatedAt)
		}
		return fmt.Sprintf("%s, search_upkeep_marks holds %d rows and embedding_queue %d", state, u.Marks, u.EmbeddingQueue)
	}
	return "The search upkeep at the window's start: " + at(start) + ". At its end: " + at(end) + "."
}

// recountStatements is what the server's two recounts ran in the window: the coverage counts', about every
// ten minutes, and the search upkeep's, once a day. Traffic does not cause them, so a report shows them apart.
type recountStatements struct {
	Coverage []rankedStatement `json:"coverage"`
	Upkeep   []rankedStatement `json:"upkeep"`
}

// The server's texts are matched where they begin, since a reading keeps only their first characters.
var (
	coverageRecountTexts = []*regexp.Regexp{
		regexp.MustCompile(`^\s*with counted \(kind, model, matched, dead, items\) as \(`),
		regexp.MustCompile(`(?s)^\s*select i\.key\s+from .*\sleft join search_coverage_issues s on s\.key = i\.key and s\.key > `),
		regexp.MustCompile(`^\s*select s\.key from search_coverage_issues s\s+where s\.key > `),
		regexp.MustCompile(`^\s*select count\(\*\) from \(select search_coverage_issue_refresh\(k\) from unnest\(`),
	}
	upkeepRecountTexts = []*regexp.Regexp{
		regexp.MustCompile(`^\s*with marks as materialized \(\s*select source, kind, key, items from search_upkeep_marks where source = any\(`),
		regexp.MustCompile(`^\s*select coalesce\(c\.key, s\.key\) as key\s+from search_upkeep_issue_classes\(`),
		regexp.MustCompile(`(?s)^\s*with windows as materialized \(.*\sfrom embedding_queue where .*, expected_ages as \(`),
	}
)

func recountStatementsIn(start, end []pgStatementReading) *recountStatements {
	if unbuilt {
		return &recountStatements{}
	}
	return &recountStatements{
		Coverage: matchingStatements(start, end, coverageRecountTexts),
		Upkeep:   matchingStatements(start, end, upkeepRecountTexts),
	}
}

const (
	measureCoverageRecount = "db.search_coverage_recount"
	measureUpkeepRecount   = "db.search_upkeep_recount"
)

func recountStatementMeasures(statements *recountStatements, partial bool) []measure {
	if unbuilt {
		return nil
	}
	if statements == nil {
		statements = &recountStatements{}
	}
	var out []measure
	for _, recount := range []struct {
		id, name   string
		statements []rankedStatement
	}{
		{measureCoverageRecount, "the coverage counts' recount", statements.Coverage},
		{measureUpkeepRecount, "the search upkeep's daily recount", statements.Upkeep},
	} {
		units := []struct{ id, unit string }{{recount.id + ".calls", unitCount}, {recount.id + ".total_exec_time", unitMilliseconds}, {recount.id + ".shared_blks_read", unitCount}}
		reason := ""
		switch {
		case recount.statements == nil:
			reason = "the step's pg_stat_statements reading gives no recount_statements"
		case len(recount.statements) == 0:
			reason = "pg_stat_statements holds no statement of " + recount.name + " that ended in the window"
		}
		if reason != "" {
			for _, u := range units {
				out = append(out, unmeasuredDiagnostic(u.id, u.unit, reason))
			}
			continue
		}
		var calls, read int64
		var total float64
		for _, s := range recount.statements {
			calls, total, read = calls+s.CallsIncrease, total+s.TotalExecTimeIncrease, read+s.SharedBlksReadIncrease
		}
		reason = "pg_stat_statements' increase over the window of the statements of " + recount.name + " that ended in it, which the CPU lines include and no line subtracts"
		if partial {
			reason += "; " + statementsPartialNote
		}
		for i, value := range []float64{float64(calls), total, float64(read)} {
			m := diagnostic(units[i].id, value, units[i].unit)
			m.Reason = reason
			out = append(out, m)
		}
	}
	return out
}

var unbuilt = true
