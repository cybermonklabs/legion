package topology_test

import (
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

var fanoutStreams = []string{"KV_envoy_fanout", "KV_envoy_fanout_liveness", "ENVOY_CONTROL", topology.Stream, "ENVOY_MAILBOXES"}

var fanoutRows = fanoutStreams[:2]

const searchedPartitions = 256

const partitionBound = "P = 256 (FANOUT_MAX_PARTITIONS"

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
			if term.Count != nil && strings.HasPrefix(term.Count.Source, partitionBound) {
				if terms[i].Count == nil || term.Count.Value != terms[i].Count.Value {
					t.Errorf("the row %s counts %s at the bound as %+v, FanoutTermsAt at %d partitions as %+v", name, term.What, term.Count, searchedPartitions, terms[i].Count)
				}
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

// The counts of fan-out's markers carry their sourced bounds beside the counts still owed, and stay
// owed through those: a partition's purge markers M ≤ 7 commits a second, and the mailbox markers
// R_ctx, R_rebuild and R_gap's restore part under at most 3 restores in 72 hours, and R_term
// under T ≤ 2 × 2 × n + 1, with mailboxes, R_reg, R_gap's other parts and n owed. The breaks it
// catches are a bound left out or unsourced, and a count read as resolved while a part is owed.
func TestTheFanoutMarkerCountsStateTheirSourcedBoundsAndStayOwed(t *testing.T) {
	t.Parallel()
	const bounds = "INFRA-8633's architect, Envoy 2026-12-24: 513d39db; fan-out's code at 1c65ef18, internal/fanout/"
	const restores = "dispatch://INFRA-7052/comment/2dfd7dc7-4b7b-4b35-9375-488b98cf7ec9"
	for _, row := range []struct {
		stream, term string
		want         []string
	}{
		{"KV_envoy_fanout", "purge markers of settled nonce keys", []string{
			"M ≤ 7 checkpoint commits a partition makes in one second, while S ≤ 1,024 a second with no batch split (" + bounds + ")",
			"INFRA-8286: the largest session-recipient count of a source",
		}},
		{"ENVOY_MAILBOXES", "mailbox markers `notifications.envoy.mailbox.session.<sid>.<ctx>`", []string{
			"at most 3 recovery events in 72 hours across ENVOY_NOTIFICATIONS and the context-record bucket together, storage's assumption (" + restores + ")",
			"R_ctx ≤ 3 × 8 × mailboxes, R_rebuild ≤ 3 × mailboxes and R_gap's restore part ≤ 3 × mailboxes",
			"R_term ≤ (T + 3) × mailboxes, with T ≤ 2 × 2 × n + 1 (" + bounds + ")",
			"mailboxes, c × (the live sessions + A), waiting for A: INFRA-8286: A, the absent population",
			"R_reg, and R_gap's retention and repository_withheld parts",
			"n, the envoy-listener Deployment's pod starts",
		}},
	} {
		var count *topology.Number
		for _, term := range rowNamed(t, row.stream).Sizing.Terms {
			if term.What == row.term {
				count = term.Count
			}
		}
		if count == nil || count.Value != "" {
			t.Errorf("%s's %s count is %+v, want it owed", row.stream, row.term, count)
			continue
		}
		for _, part := range row.want {
			if !strings.Contains(count.Owed, part) {
				t.Errorf("%s's %s count owes %q, which lacks %q", row.stream, row.term, count.Owed, part)
			}
		}
	}
}

// Each fan-out bucket takes its largest value with the header block of the write that carries it,
// since nats-server counts a message's header block against max_msg_size, and refuses a value one
// byte longer: the authority state, 1,047,552 B, with the 284-byte state-batch header, and the
// liveness value, 290 B, with kv Update's 71-byte expected-sequence header. The break it catches
// is a max_value_size of the value alone, which refuses the value's own write.
func TestEachFanoutBucketTakesItsLargestValueWithItsHeader(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		bucket        string
		value, header int
	}{
		{topology.FanoutStateBucket, 1_047_552, 284},
		{topology.FanoutLivenessBucket, 290, 71},
	} {
		config := rowNamed(t, "KV_"+row.bucket).Config()
		config.Replicas = 1
		if _, err := js.AddStream(&config); err != nil {
			t.Fatalf("create %s: %v", config.Name, err)
		}
		put := func(key string, value int) error {
			msg := nats.NewMsg("$KV." + row.bucket + "." + key)
			msg.Header.Set("Pad", strings.Repeat("p", row.header-len("NATS/1.0\r\nPad: \r\n\r\n")))
			msg.Data = make([]byte, value)
			_, err := js.PublishMsg(msg)
			return err
		}
		if err := put("largest", row.value); err != nil {
			t.Errorf("%s refuses its largest value, %d B, with a %d-byte header block: %v", config.Name, row.value, row.header, err)
		}
		if err := put("longer", row.value+1); err == nil {
			t.Errorf("%s takes a value of %d B with a %d-byte header block, one byte past its largest", config.Name, row.value+1, row.header)
		}
	}
}
