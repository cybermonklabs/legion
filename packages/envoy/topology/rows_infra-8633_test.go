package topology_test

import (
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/topology"
)

var fanoutStreams = []string{"KV_envoy_fanout", "KV_envoy_fanout_liveness", "ENVOY_CONTROL", topology.Stream, "ENVOY_MAILBOXES"}

var fanoutRows = fanoutStreams[:2]

const searchedPartitions = 32

const partitionOwed = "INFRA-8633: the partition count its review selects"

func fanoutTermBytes(term topology.Term) (*big.Rat, []string) {
	return sizingBytes(&topology.Sizing{Terms: []topology.Term{term}})
}

func fanoutGrows(one, two map[string][]topology.Term, stream string, i int) bool {
	return !reflect.DeepEqual(one[stream][i].Count, two[stream][i].Count)
}

func fanoutCountCell(term topology.Term, perPartition bool) string {
	var n *topology.Number
	switch {
	case term.Count != nil:
		n = term.Count
	case term.Rate != nil && term.Hold != nil:
		return term.Rate.Value + " a second × " + term.Hold.Value + " s (" + term.Rate.Source + "; " + term.Hold.Source + ")"
	default:
		return "none stated"
	}
	if n.Value == "" {
		return "owed: " + n.Owed
	}
	if perPartition {
		return n.Value + " on each partition, × P (" + n.Source + ")"
	}
	return n.Value + " (" + n.Source + ")"
}

func fanoutNumberCell(n topology.Number) string {
	if n.Value == "" {
		return "owed: " + n.Owed
	}
	if n.Query == "" {
		return n.Value
	}
	return n.Value + " (`" + n.Query + "` at " + n.EvaluatedAt.Format(time.RFC3339) + ")"
}

func TestTheFanoutTermsAtEachSearchedPartitionCountAreTheRowsOwn(t *testing.T) {
	t.Parallel()
	at := topology.FanoutTermsAt(searchedPartitions)
	totals := map[string]*big.Rat{}
	for _, name := range fanoutRows {
		row := rowNamed(t, name)
		if row.Owner != "INFRA-8633" || row.Sizing == nil {
			t.Fatalf("the row %s is %s's with input %v, want INFRA-8633's with an input", name, row.Owner, row.Sizing)
		}
		terms := at[name]
		if len(terms) != len(row.Sizing.Terms) {
			t.Fatalf("FanoutTermsAt holds %d terms of %s, its row %d", len(terms), name, len(row.Sizing.Terms))
		}
		resolved := *row.Sizing
		resolved.Terms = make([]topology.Term, len(terms))
		for i, term := range row.Sizing.Terms {
			resolved.Terms[i] = term
			if term.Count != nil && strings.HasPrefix(term.Count.Owed, partitionOwed) {
				resolved.Terms[i].Count = terms[i].Count
			}
			if !reflect.DeepEqual(resolved.Terms[i], terms[i]) {
				t.Errorf("FanoutTermsAt's %s of %s is %+v, the row's %+v at %d partitions", terms[i].What, name, terms[i], resolved.Terms[i], searchedPartitions)
			}
		}
		bytes, missing := sizingBytes(&resolved)
		sum := new(big.Rat)
		for _, term := range terms {
			if b, owed := fanoutTermBytes(term); len(owed) == 0 {
				sum.Add(sum, b)
			}
		}
		switch {
		case len(missing) == 0 && bytes.Cmp(sum) != 0:
			t.Errorf("%s's input holds %s B at %d partitions, its terms %s B", name, bytes.FloatString(0), searchedPartitions, sum.FloatString(0))
		case name == "KV_envoy_fanout_liveness" && len(missing) > 0:
			t.Errorf("%s's input does not resolve at %d partitions: %v", name, searchedPartitions, missing)
		case len(missing) == 0:
			totals[name] = bytes
		}
	}
	liveness := totals["KV_envoy_fanout_liveness"]
	if liveness == nil {
		t.Fatal("the liveness bucket resolves at no partition count, so the table has no total to check")
	}
	more, _ := sizingBytes(&topology.Sizing{Terms: topology.FanoutTermsAt(searchedPartitions + 1)["KV_envoy_fanout_liveness"]})
	if more == nil || more.Cmp(liveness) == 0 {
		t.Errorf("control: the liveness bucket holds %v B at %d partitions, as at %d", more, searchedPartitions+1, searchedPartitions)
	}
	livenessRow := rowNamed(t, "KV_envoy_fanout_liveness")
	atCount := func(p int) topology.Store {
		row := livenessRow
		sizing := *row.Sizing
		sizing.Terms = topology.FanoutTermsAt(p)["KV_envoy_fanout_liveness"]
		row.Sizing = &sizing
		return row
	}
	for p := 1; p <= searchedPartitions; p++ {
		if faults := limitFaults([]topology.Store{atCount(p)}, nil, map[string]bool{}); len(faults) > 0 {
			t.Errorf("the liveness bucket at %d partitions breaks INFRA-7052's rule: %v", p, faults)
		}
	}
	tight := atCount(searchedPartitions)
	setMaxBytes(&tight, limitOver(liveness)-1)
	if faults := limitFaults([]topology.Store{tight}, nil, map[string]bool{}); len(faults) != 1 {
		t.Errorf("control: the liveness bucket with a limit a byte below its input ÷ 0.7 is named %v, want one fault", faults)
	}

	one, two := topology.FanoutTermsAt(1), topology.FanoutTermsAt(2)
	for _, stream := range fanoutStreams {
		t.Log("**" + stream + "**")
		t.Log("| term | record bytes, and the size test that read its value | count | bytes at ten times | how the record bytes are derived |")
		t.Log("| --- | --- | --- | --- | --- |")
		for i, term := range one[stream] {
			perPartition := fanoutGrows(one, two, stream, i)
			bytes := "owed"
			if b, owed := fanoutTermBytes(term); len(owed) == 0 {
				bytes = b.FloatString(0)
				if perPartition {
					bytes += " × P"
				}
			}
			t.Logf("| %s | %s | %s | %s | %s |", term.What, fanoutNumberCell(term.Size), fanoutCountCell(term, perPartition), bytes, term.Size.Source)
		}
	}

	type column struct {
		stream string
		term   int
	}
	var columns []column
	header := []string{"P"}
	for _, stream := range fanoutStreams {
		for i, term := range one[stream] {
			if _, owed := fanoutTermBytes(term); fanoutGrows(one, two, stream, i) && len(owed) == 0 {
				columns = append(columns, column{stream, i})
				header = append(header, stream+": "+term.What)
			}
		}
	}
	var whole []string
	for _, stream := range fanoutStreams {
		if _, owed := sizingBytes(&topology.Sizing{Terms: one[stream]}); len(owed) == 0 {
			whole = append(whole, stream)
			header = append(header, stream+", every term")
		}
	}
	t.Log("| " + strings.Join(header, " | ") + " |")
	t.Log(strings.Repeat("| --- ", len(header)) + "|")
	for p := 1; p <= searchedPartitions; p++ {
		terms := topology.FanoutTermsAt(p)
		cells := []string{strconv.Itoa(p)}
		for _, c := range columns {
			b, _ := fanoutTermBytes(terms[c.stream][c.term])
			cells = append(cells, b.FloatString(0))
		}
		for _, stream := range whole {
			b, _ := sizingBytes(&topology.Sizing{Terms: terms[stream]})
			cells = append(cells, b.FloatString(0))
			if stream == "KV_envoy_fanout_liveness" && p == searchedPartitions && b.Cmp(liveness) != 0 {
				t.Errorf("the table prints %s B for the liveness bucket at %d partitions, its row's input %s B", b.FloatString(0), p, liveness.FloatString(0))
			}
		}
		t.Log("| " + strings.Join(cells, " | ") + " |")
	}
}
