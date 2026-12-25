package topology_test

import (
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"slices"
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

const (
	fanoutBounds = "INFRA-8633's architect, Envoy 2026-12-24: 513d39db; fan-out's code at 1c65ef18, internal/fanout/"
	pastDay      = "dispatch://INFRA-8633/artifact/pastday-results-2026-12-23-md@v1"
)

// The count of the mailbox markers carries its sourced bounds beside the counts still owed, and
// stays owed through those: R_ctx, R_rebuild and R_gap's restore part under at most 3 restores in
// 72 hours, R_term under T ≤ 2 × 2 × n + 1, and mailboxes with A = 7,939, with c, the live
// sessions, R_reg, R_gap's other parts and n owed. The breaks it catches are a bound left out or
// unsourced, and a count read as resolved while a part is owed.
func TestTheMailboxMarkerCountStatesItsSourcedBoundsAndStaysOwed(t *testing.T) {
	t.Parallel()
	const restores = "dispatch://INFRA-7052/comment/2dfd7dc7-4b7b-4b35-9375-488b98cf7ec9"
	const markers = "mailbox markers `notifications.envoy.mailbox.session.<sid>.<ctx>`"
	var count *topology.Number
	for _, term := range rowNamed(t, topology.MailboxStream).Sizing.Terms {
		if term.What == markers {
			count = term.Count
		}
	}
	if count == nil || count.Value != "" {
		t.Fatalf("the %s count is %+v, want it owed", markers, count)
	}
	for _, part := range []string{
		"at most 3 recovery events in 72 hours across ENVOY_NOTIFICATIONS and the context-record bucket together, storage's assumption (" + restores + ")",
		"R_ctx ≤ 3 × 8 × mailboxes, R_rebuild ≤ 3 × mailboxes and R_gap's restore part ≤ 3 × mailboxes",
		"R_term ≤ (T + 3) × mailboxes, with T ≤ 2 × 2 × n + 1 (" + fanoutBounds + ")",
		"mailboxes, c × (the live sessions + A), with A = 7,939",
		"waiting for c and the live sessions: INFRA-7049: c, the contexts of each session",
		"R_reg, and R_gap's retention and repository_withheld parts",
		"n, the envoy-listener Deployment's pod starts",
	} {
		if !strings.Contains(count.Owed, part) {
			t.Errorf("the %s count owes %q, which lacks %q", markers, count.Owed, part)
		}
	}
}

func fanoutTermOf(stores []topology.Store, stream, what string) *topology.Term {
	for _, store := range stores {
		if store.Name() != stream || store.Sizing == nil {
			continue
		}
		for i := range store.Sizing.Terms {
			if store.Sizing.Terms[i].What == what {
				return &store.Sizing.Terms[i]
			}
		}
	}
	return nil
}

const (
	fanoutStateRow = "KV_" + topology.FanoutStateBucket
	nonceKeys      = "nonce keys `nonce.<partition>.<copy id>`"
	retirements    = "owners' retirement requests `notifications.envoy.retire.<partition>`"
	sessionCopies  = "session copies `notifications.envoy.mailbox.session.<sid>.<ctx>`"
	copyFences     = "copy-fence versions `notifications.envoy.fanout.owner.<partition>`"
)

func landedInputFaults(stores []topology.Store) []string {
	copies := int64(142_682 + 574_786 + 650_662 + 16_236)
	bodies := int64(270_349_463 + 1_252_156_273 + 2_548_095_734 + 17_184_700)
	copySize := big.NewRat(bodies+copies*(6_843+65*8), copies).RatString()
	count := func(term *topology.Term) *topology.Number { return term.Count }
	size := func(term *topology.Term) *topology.Number { return &term.Size }
	const absent = "A = 7,939"
	const c = "C = 36 × 8 = 288"
	fenceStores := []string{
		"F = 41 copy-fence versions a partition-hour",
		"INFRA-8633's code at 77ea9a2164 on legion/INFRA-8633.stage-b",
		"TestAFailingAcquisitionStoresCopyFenceVersionsOnlyAsItsBackoffAllows measures 23 versions by two hours",
	}
	var found []string
	for _, row := range []struct {
		stream, term string
		number       func(*topology.Term) *topology.Number
		value, lead  string
		want         []string
	}{
		{fanoutStateRow, nonceKeys, count, strconv.Itoa(256 * 256 * 36 * 8), "", []string{"Batch = 256", c, pastDay}},
		{fanoutStateRow, "purge markers of settled nonce keys", count, strconv.Itoa(256 * 7 * 256 * 36 * 8), "", []string{
			"M ≤ 7 checkpoint commits a partition makes in one second, while S ≤ 1,024 a second with no batch split (" + fanoutBounds + ")", c, pastDay,
		}},
		{topology.MailboxStream, sessionCopies, size, copySize, "", []string{"sender_notice, taken out", pastDay}},
		{topology.MailboxStream, sessionCopies, count, "", "INFRA-7049", []string{fmt.Sprintf("Σ_f κ_f = %d ÷ 86400", copies), pastDay}},
		{fanoutStateRow, "context states `context.<partition>.<sid>.<ctx>`", count, "", "INFRA-7049", []string{absent, pastDay}},
		{fanoutStateRow, "the router's context views `routing.router.<sid>.<ctx>`", count, "", "INFRA-8633", []string{absent, pastDay}},
		{topology.Stream, retirements, count, "", "INFRA-7049", []string{absent, pastDay}},
		{topology.MailboxStream, "mailbox markers `notifications.envoy.mailbox.session.<sid>.<ctx>`", count, "", "INFRA-8633", []string{absent, pastDay}},
		{topology.ControlStream, "partition 0's control-fence versions", count, "", "INFRA-8633", append([]string{"F × 48 h = 1968"}, fenceStores...)},
		{topology.Stream, copyFences, count, "", "INFRA-8633", append([]string{"F × 72 h = 2952"}, fenceStores...)},
		{topology.Stream, "the router's copy-fence versions notifications.envoy.fanout.owner.router", count, "", "INFRA-8633", append([]string{"F × 72 h = 2952"}, fenceStores...)},
	} {
		term := fanoutTermOf(stores, row.stream, row.term)
		if term == nil || row.number(term) == nil {
			found = append(found, fmt.Sprintf("%s states no %s", row.stream, row.term))
			continue
		}
		n := row.number(term)
		text := n.Source
		switch {
		case row.value != "" && n.Value != row.value:
			found = append(found, fmt.Sprintf("%s's %s states %q owed %q, want %s", row.stream, row.term, n.Value, n.Owed, row.value))
			continue
		case row.value == "" && (n.Value != "" || !strings.HasPrefix(n.Owed, row.lead+": ")):
			found = append(found, fmt.Sprintf("%s's %s states %q owed %q, want it owed to %s", row.stream, row.term, n.Value, n.Owed, row.lead))
			continue
		case row.value == "":
			text = n.Owed
		}
		for _, part := range row.want {
			if !strings.Contains(text, part) {
				found = append(found, fmt.Sprintf("%s's %s states %q, which lacks %q", row.stream, row.term, text, part))
			}
		}
	}
	for _, store := range stores {
		if slices.Contains(store.OwedBy(), "INFRA-8286") {
			found = append(found, store.Name()+" still owes an input to INFRA-8286")
		}
	}
	return found
}

// The fan-out counts whose inputs have landed state them with their sources. The measured day's
// results resolve a partition's nonce keys, Batch × C = 256 × 36 × 8, and its purge markers, M ×
// Batch × C with M ≤ 7, at P = 256, and a session copy's stored size, the mean (Σ_f β_f + Σ_f κ_f
// × (6,843 + 65 × 8)) ÷ Σ_f κ_f over the day's agent, dispatch, github and slack copies; the counts
// that still wait for c or the layout state A = 7,939 or Σ_f κ_f, and no row owes INFRA-8286 an
// input. The fence counts, still owed through n, state F = 41 copy-fence versions a partition-hour,
// INFRA-8633's cap at 77ea9a2164, and F × 48 h and F × 72 h. The breaks it catches are a landed
// input left owed or unsourced, and a count still owed to INFRA-8286.
func TestTheFanoutCountsStateTheirLandedInputs(t *testing.T) {
	t.Parallel()
	if found := landedInputFaults(topology.Declared()); len(found) > 0 {
		t.Errorf("the fan-out counts state their landed inputs otherwise:\n%s", strings.Join(found, "\n"))
	}
	for _, control := range []struct {
		name, stream, term string
		owed               topology.Number
	}{
		{"the nonce keys' count owed again", fanoutStateRow, nonceKeys, topology.Number{Owed: "INFRA-8286: the largest session-recipient count of a source"}},
		{"the retirement requests' count owed to INFRA-8286 again", topology.Stream, retirements, topology.Number{Owed: "INFRA-8286: A, the absent population"}},
		{"a session copy's size owed again", topology.MailboxStream, sessionCopies, topology.Number{Owed: "INFRA-8286: β_f, each subject family's body bytes copied to session recipients a second"}},
		{"F owed again in the copy-fence versions", topology.Stream, copyFences, topology.Number{Owed: "INFRA-8633: n, the envoy-listener Deployment's pod starts in its busiest 72 hours of the last 30 days, and F, the largest count of a partition's copy-fence stores other than refreshes and takeovers in one run, divided by that run's length in hours, which the deciding run's report measures at each tested count"}},
	} {
		stores := topology.Declared()
		term := fanoutTermOf(stores, control.stream, control.term)
		if control.term == sessionCopies {
			term.Size = control.owed
		} else {
			term.Count = &control.owed
		}
		if found := landedInputFaults(stores); !slices.ContainsFunc(found, func(fault string) bool { return strings.Contains(fault, control.term) }) {
			t.Errorf("control: with %s the check finds %q, nothing of the %s", control.name, found, control.term)
		}
	}
}

// Fan-out writes its buckets through its account's service import, which adds a Nats-Request-Info
// header, and a three-copy stream counts that header against max_msg_size before it removes it. So
// each bucket takes its largest value across the import, with the header block of the write that
// carries it: the authority state, 1,047,552 B, with the 284-byte state-batch header, and the
// liveness value, 290 B, with kv Update's 71-byte expected-sequence header. It refuses a value
// longer by the import's whole header, and the same bucket with no room for that header refuses the
// largest value itself.
func TestEachFanoutBucketTakesItsLargestValueAcrossItsImport(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartClusterConfig(t, 3, `
accounts {
	STORE { jetstream: enabled, users: [{ user: store, password: store }], exports: [{ service: "$KV.>" }] }
	FANOUT { users: [{ user: fanout, password: fanout }], imports: [{ service: { account: STORE, subject: "$KV.>" } }] }
}
no_auth_user: store
`)
	conn, err := nats.Connect(cluster.URL(), nats.UserInfo("fanout", "fanout"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	const tooLong = nats.ErrorCode(10054)
	for _, row := range []struct {
		bucket        string
		value, header int
	}{
		{topology.FanoutStateBucket, 1_047_552, 284},
		{topology.FanoutLivenessBucket, 290, 71},
	} {
		config := rowNamed(t, "KV_"+row.bucket).Config()
		cluster.CreateStream(t, config)
		noRoom := config
		noRoom.Name, noRoom.Subjects = "KV_no_room_"+row.bucket, []string{"$KV.no_room_" + row.bucket + ".>"}
		noRoom.MaxMsgSize -= int32(topology.RequestInfoHeaderMaxBytes)
		cluster.CreateStream(t, noRoom)
		put := func(bucket string, value int) error {
			msg := nats.NewMsg("$KV." + bucket + ".key")
			msg.Header.Set("Pad", strings.Repeat("p", row.header-len("NATS/1.0\r\nPad: \r\n\r\n")))
			msg.Data = make([]byte, value)
			_, err := js.PublishMsg(msg)
			return err
		}
		refusedAsTooLong := func(err error) bool {
			var refused *nats.APIError
			return errors.As(err, &refused) && refused.ErrorCode == tooLong
		}
		if err := put(row.bucket, row.value); err != nil {
			t.Errorf("%s refuses its largest value, %d B, with a %d-byte header block, across the import: %v", config.Name, row.value, row.header, err)
		}
		if err := put(row.bucket, row.value+topology.RequestInfoHeaderMaxBytes); !refusedAsTooLong(err) {
			t.Errorf("%s answers a value longer by the import's whole header %v, want the refusal %d", config.Name, err, tooLong)
		}
		if err := put("no_room_"+row.bucket, row.value); !refusedAsTooLong(err) {
			t.Errorf("control: %s, with no room for the import's header, answers the largest value %v, want the refusal %d", noRoom.Name, err, tooLong)
		}
	}
}
