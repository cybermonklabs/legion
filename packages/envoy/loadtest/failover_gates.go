package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const gateStatesMost = 200_000

type gateVerdict string

const (
	gatesWhole   gateVerdict = "the issue's gate changes are those of its writes"
	gatesLost    gateVerdict = "the issue lost at least one of its gate writes, and its rows do not tell which"
	gatesUnclear gateVerdict = "the issue's gate changes are the same with a write lost and with none lost"
	gatesExtra   gateVerdict = "the issue has more gate changes than its writes can make"
)

type gateValue struct{ gates, open string }

const (
	gateNoOpen   = "none"
	gateOpenLeft = gateNoOpen + " false"
)

type gateWrite struct {
	sent, answered time.Time
	gates, open    string
	maybe, durable bool
	fresh          bool
}

type gateState struct {
	done    string
	value   gateValue
	kept    gateValue
	changes int
	cut     bool
	lost    bool
	fresh   bool
}

func (s gateState) with(write int) gateState {
	done := []byte(s.done)
	done[write/8] |= 1 << (write % 8)
	s.done = string(done)
	return s
}

func (s gateState) has(write int) bool { return s.done[write/8]&(1<<(write%8)) != 0 }

func (s gateState) after(index int, w gateWrite) []gateState {
	old := w.durable && !w.fresh && !w.maybe
	switch {
	case s.fresh && old:
		return nil
	case s.fresh || old:
		return s.on(index, w)
	}
	restarted := s
	restarted.value, restarted.cut, restarted.fresh = s.kept, false, true
	states := restarted.on(index, w)
	if !w.fresh {
		states = append(states, s.on(index, w)...)
	}
	return states
}

func (s gateState) on(index int, w gateWrite) []gateState {
	var states []gateState
	for _, open := range slices.Compact([]string{s.value.open, gateOpenLeft}) {
		if answered, _, _ := strings.Cut(open, " "); !w.maybe && answered != w.open {
			continue
		}
		next := s.with(index)
		next.value = gateValue{gates: w.gates, open: open}
		if next.value == s.value {
			next.lost = s.lost || (!w.maybe && next.value != next.kept)
			states = append(states, next)
			continue
		}
		if !s.cut {
			stored := next
			stored.kept, stored.changes = next.value, s.changes+1
			states = append(states, stored)
		}
		if !s.fresh && (w.maybe || !w.durable) {
			next.cut, next.lost = true, s.lost || !w.maybe
			states = append(states, next)
		}
	}
	return states
}

func judgeGates(start gateValue, writes []gateWrite, changes int, final gateValue) gateVerdict {
	first := gateState{done: string(make([]byte, len(writes)/8+1)), value: start, kept: start}
	seen, waiting := map[gateState]bool{first: true}, []gateState{first}
	whole, lost, reached := false, false, false
	for len(waiting) > 0 {
		state := waiting[len(waiting)-1]
		waiting = waiting[:len(waiting)-1]
		var due *time.Time
		for i, w := range writes {
			if !w.maybe && !state.has(i) && (due == nil || w.answered.Before(*due)) {
				due = &writes[i].answered
			}
		}
		reached = reached || state.changes >= changes
		if due == nil && state.changes == changes && state.kept == final {
			whole, lost = whole || !state.lost, lost || state.lost
		}
		if state.changes > changes || (whole && lost) {
			continue
		}
		for i, w := range writes {
			if state.has(i) || (due != nil && !due.After(w.sent)) {
				continue
			}
			for _, next := range state.after(i, w) {
				if !seen[next] {
					seen[next] = true
					waiting = append(waiting, next)
				}
			}
		}
		if len(seen) > gateStatesMost {
			return gatesUnclear
		}
	}
	switch {
	case whole && lost:
		return gatesUnclear
	case whole:
		return gatesWhole
	case reached:
		return gatesLost
	}
	return gatesExtra
}

type gateRecord struct {
	changes     int
	gates       string
	open        *bool
	openPresent bool
}

func readGates(ctx context.Context, tx pgx.Tx) (map[string]gateRecord, error) {
	rows, err := tx.Query(ctx, `select i.issue, (select count(*) from public.design_gate_changes c where c.issue = i.issue),
			coalesce((select jsonb_agg(jsonb_build_object('step', g.step, 'artifact_id', g.artifact_id, 'holds', g.holds)) from public.design_gates g where g.issue = i.issue), '[]')::text,
			p.open, coalesce(p.open_present, false)
		from (select distinct v->>'path.key' as issue from pg_temp.failover_writes where name = $1) i
		left join public.design_gate_publications p on p.issue = i.issue`, failoverGatesRoute)
	if err != nil {
		return nil, err
	}
	found := map[string]gateRecord{}
	var issue, gates string
	var r gateRecord
	_, err = pgx.ForEachRow(rows, []any{&issue, &r.changes, &gates, &r.open, &r.openPresent}, func() error {
		var ok bool
		if r.gates, ok = sortedGates(gates); !ok {
			return fmt.Errorf("the gates of %s do not parse: %s", issue, gates)
		}
		found[issue] = r
		return nil
	})
	return found, err
}

type designGate struct {
	Step     string `json:"step"`
	Artifact string `json:"artifact_id"`
	Holds    *bool  `json:"holds"`
}

func sortedGates(text string) (string, bool) {
	var gates []designGate
	if json.Unmarshal([]byte(text), &gates) != nil {
		return "", false
	}
	slices.SortFunc(gates, func(a, b designGate) int { return cmp.Compare(a.Step, b.Step) })
	sorted, err := json.Marshal(gates)
	return string(sorted), err == nil
}

func (r gateRecord) value() gateValue {
	open := gateNoOpen
	if r.open != nil {
		open = fmt.Sprint(*r.open)
	}
	return gateValue{gates: r.gates, open: fmt.Sprintf("%s %t", open, r.openPresent)}
}

func (j *journalJudge) designGates() {
	byIssue := map[string][]journalWrite{}
	for _, w := range j.writes[failoverGatesRoute] {
		if w.maybe() || (w.acknowledged() && j.outcomes[w.Seq].kind == "") {
			byIssue[w.Named["path.key"]] = append(byIssue[w.Named["path.key"]], w)
		}
	}
	for issue, sent := range byIssue {
		base, now := j.base.gates[issue], j.gates[issue]
		var writes []gateWrite
		var acknowledged []int64
		for _, w := range sent {
			if w.acknowledged() {
				acknowledged = append(acknowledged, w.Seq)
			}
			gates, _ := sortedGates(w.Named["gates"])
			writes = append(writes, gateWrite{sent: w.Sent, answered: w.Answered, gates: gates, open: cmp.Or(w.Named["open"], gateNoOpen), maybe: w.maybe(), durable: j.log.settled(w), fresh: j.log.fresh(w)})
		}
		changes := now.changes - base.changes
		same := len(acknowledged) - changes
		if changes > 0 && len(acknowledged) < len(sent) {
			same = 0
		}
		verdict := judgeGates(base.value(), writes, changes, now.value())
		if len(acknowledged) == 0 && verdict != gatesWhole {
			j.extra[failoverGatesRoute]++
		}
		for i, seq := range acknowledged {
			switch {
			case verdict == gatesWhole && i < same:
				j.outcomes[seq] = writeOutcome{outcomeStoredNothing, whyGateSame}
			case verdict == gatesWhole:
				j.outcomes[seq] = writeOutcome{kind: outcomeMatched}
			case verdict == gatesLost && i == len(acknowledged)-1:
				j.outcomes[seq] = writeOutcome{outcomeMissing, string(verdict)}
			default:
				j.outcomes[seq] = writeOutcome{outcomeNotJudged, string(verdict)}
			}
		}
	}
}
