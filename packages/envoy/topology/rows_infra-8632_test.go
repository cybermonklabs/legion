package topology_test

import (
	"fmt"
	"maps"
	"math"
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

// catchupStores are the streams of the catch-up service's three capacity rows, in their order.
var catchupStores = []string{"ENVOY_CATCHUP_REQUESTS", "KV_envoy_sender_budget", "KV_envoy_session_positions"}

// owedBy matches an Owed that names the issue owing the number.
var owedBy = regexp.MustCompile(`INFRA-[0-9]+`)

// labelled is one number of a row's stated input, with what it is.
type labelled struct {
	label  string
	number *topology.Number
}

// catchupNumbers are the numbers of row's stated terms, each a pointer into row, so that a control
// can change one.
func catchupNumbers(row *topology.Store) []labelled {
	var numbers []labelled
	if row.Sizing.MaxMsgs != nil {
		numbers = append(numbers, labelled{"the count limit", row.Sizing.MaxMsgs})
	}
	for i := range row.Sizing.Terms {
		term := &row.Sizing.Terms[i]
		numbers = append(numbers, labelled{"the size of " + term.What, &term.Size})
		if term.Rate != nil {
			numbers = append(numbers, labelled{"the rate of " + term.What, &term.Rate.Number})
		}
		for _, part := range []struct {
			label  string
			number *topology.Number
		}{{"the hold time of ", term.Hold}, {"the count of ", term.Count}, {"the history depth of ", term.History}} {
			if part.number != nil {
				numbers = append(numbers, labelled{part.label + term.What, part.number})
			}
		}
	}
	return numbers
}

// catchupNumberFaults names each way rows break the rule of an unresolved row: a row with no
// stated input, or one stated as a population rather than terms; a number with a value and no
// source, or with both a value and an issue that owes it; a number with no value that names no
// issue owing it; and a byte limit on a row a number of whose input is owed, which could only be a
// placeholder.
func catchupNumberFaults(rows []topology.Store) []string {
	var faults []string
	for i := range rows {
		row := &rows[i]
		name := row.Name()
		if row.Sizing == nil || row.Sizing.Population != nil || len(row.Sizing.Terms) == 0 {
			faults = append(faults, name+": states no terms of an input")
			continue
		}
		owed := false
		for _, n := range catchupNumbers(row) {
			switch {
			case n.number.Value != "" && n.number.Source == "":
				faults = append(faults, fmt.Sprintf("%s: %s states %s and names no source", name, n.label, n.number.Value))
			case n.number.Value != "" && n.number.Owed != "":
				faults = append(faults, fmt.Sprintf("%s: %s states %s and names an issue that owes it", name, n.label, n.number.Value))
			case n.number.Value == "" && !owedBy.MatchString(n.number.Owed):
				faults = append(faults, fmt.Sprintf("%s: %s states no value and names no issue that owes it", name, n.label))
			case n.number.Value == "":
				owed = true
			}
		}
		if limit := row.Config().MaxBytes; owed && limit > 0 {
			faults = append(faults, fmt.Sprintf("%s: declares a byte limit of %d while a number of its input is owed", name, limit))
		}
	}
	return faults
}

// owedNumbers are the labels of rows' numbers that state no value, each as "<stream>: <label>".
func owedNumbers(rows []topology.Store) []string {
	var owed []string
	for i := range rows {
		for _, n := range catchupNumbers(&rows[i]) {
			if n.number.Value == "" {
				owed = append(owed, rows[i].Name()+": "+n.label)
			}
		}
	}
	return owed
}

// The catch-up service's three capacity rows stay outside the table, so no apply makes their
// stores, until the table refuses a row a number of whose input is owed: every such row has no
// byte limit, and nothing on this table refuses one. Each is a row of INFRA-8632 with a stated
// input and no measured size, and the queue's row declares no consumer, since the service's fixed
// settings declare its durable.
func TestTheCatchupRowsStayOutsideTheTable(t *testing.T) {
	t.Parallel()
	rows := topology.RowsINFRA8632()
	var names []string
	for _, row := range rows {
		names = append(names, row.Name())
		if row.Owner != "INFRA-8632" || row.Sizing == nil || row.Measured != nil || row.Source == "" || row.Writer == "" || row.WriteRule == "" {
			t.Errorf("the row %s states owner %q, input %v, measured %v, source %q, writer %q, write rule %q; want INFRA-8632's, a stated input, no measurement and each text",
				row.Name(), row.Owner, row.Sizing, row.Measured, row.Source, row.Writer, row.WriteRule)
		}
		if len(row.Consumers) != 0 {
			t.Errorf("the row %s declares the consumers %+v, want none: the service's fixed settings declare its durable", row.Name(), row.Consumers)
		}
	}
	if !slices.Equal(names, catchupStores) {
		t.Fatalf("the catch-up rows are %v, want %v", names, catchupStores)
	}
	for _, table := range []struct {
		name   string
		stores []topology.Store
	}{
		{"default", topology.Declared()},
		{"unset inputs", topology.DeclaredFor(topology.Inputs{})},
		{"single server", topology.DeclaredFor(topology.Inputs{Replicas: 1, SessionMaxAge: time.Hour})},
	} {
		if len(table.stores) == 0 {
			t.Fatalf("the %s table is empty", table.name)
		}
		for _, store := range table.stores {
			if slices.Contains(catchupStores, store.Name()) {
				t.Errorf("the %s table holds %s, whose input is owed", table.name, store.Name())
			}
		}
	}
}

// The rows carry the catch-up service's fixed settings as the service declares them: the queue, a
// work-queue stream on each context's one subject that refuses a second request there, with a
// 25-minute duplicate window; the budget, a bucket of one record per key and no age that takes a
// per-message TTL on each record and places no delete marker when one runs out; and the positions,
// a bucket of one record per key kept 72 hours after its last write that refuses rollup headers
// and places no delete marker. Each renders no byte limit, and none takes atomic batches.
func TestTheCatchupRowsCarryTheServicesFixedSettings(t *testing.T) {
	t.Parallel()
	bucket := func(name string, age time.Duration, rollup bool) nats.StreamConfig {
		return nats.StreamConfig{
			Name:              "KV_" + name,
			Subjects:          []string{"$KV." + name + ".>"},
			MaxMsgsPerSubject: 1,
			MaxAge:            age,
			MaxBytes:          -1,
			MaxMsgSize:        -1,
			Storage:           nats.FileStorage,
			Replicas:          3,
			AllowRollup:       rollup,
			DenyDelete:        true,
			Duplicates:        2 * time.Minute,
			MaxMsgs:           -1,
			MaxConsumers:      -1,
			AllowDirect:       true,
			Discard:           nats.DiscardNew,
		}
	}
	budget := bucket("envoy_sender_budget", 0, true)
	budget.AllowMsgTTL = true
	want := []nats.StreamConfig{
		{
			Name:                 "ENVOY_CATCHUP_REQUESTS",
			Subjects:             []string{"envoy.catchup-queue.v1.session.*.*"},
			Retention:            nats.WorkQueuePolicy,
			Storage:              nats.FileStorage,
			Replicas:             3,
			Discard:              nats.DiscardNew,
			MaxMsgsPerSubject:    1,
			DiscardNewPerSubject: true,
			Duplicates:           25 * time.Minute,
		},
		budget,
		bucket("envoy_session_positions", 72*time.Hour, false),
	}
	rows := topology.RowsINFRA8632()
	if len(rows) != len(want) {
		t.Fatalf("the catch-up rows are %d, want %d", len(rows), len(want))
	}
	for i, row := range rows {
		if got := row.Config(); !reflect.DeepEqual(got, want[i]) {
			t.Errorf("the row %s renders %+v, want %+v", row.Name(), got, want[i])
		}
		if row.AllowAtomic {
			t.Errorf("the row %s takes atomic batches, want none", row.Name())
		}
		if row.AllowMsgTTL != want[i].AllowMsgTTL {
			t.Errorf("the row %s states a per-message TTL %t, want %t", row.Name(), row.AllowMsgTTL, want[i].AllowMsgTTL)
		}
	}
}

// Each number of the catch-up rows' inputs names its source, or, with no value, the issue that
// owes it, and a row with an owed number declares no byte limit (catchupNumberFaults). The table's
// own fit checks, run on these rows outside it, name nothing but those owed numbers: the source
// check of each new row's input (newStoreFaults, which TestEveryNewStoreRowNamesTheSourceOfEachNumber
// runs on the table) and the byte-limit check (limitFaults, which
// TestEachLimitHoldsTenTimesItsMeasuredBytesWithThirtyPercentFree runs on it). The controls drop the
// source of the queued request's size, give the context positions' owed count a value with no
// source, as a placeholder would, blank the issue owing the budget's write rate, and give the queue
// a byte limit, and the check names each.
func TestEachCatchupNumberNamesItsSourceOrTheIssueThatOwesIt(t *testing.T) {
	t.Parallel()
	rows := topology.RowsINFRA8632()
	if found := catchupNumberFaults(rows); len(found) > 0 {
		t.Errorf("the catch-up rows break the rule of an unresolved row:\n%s", strings.Join(found, "\n"))
	}
	owed := owedNumbers(rows)
	if len(owed) == 0 {
		t.Fatal("the catch-up rows owe no number, so they are resolved and belong in the table")
	}
	version, _ := intakeSpecs(t)
	for _, check := range []struct {
		name   string
		faults []string
	}{
		{"newStoreFaults", newStoreFaults(rows, map[string]bool{}, version)},
		{"limitFaults", limitFaults(rows, map[string]*big.Rat{}, map[string]bool{})},
	} {
		var named []string
		for _, fault := range check.faults {
			row, rest, _ := strings.Cut(fault, ": ")
			label, owner, found := strings.Cut(rest, " states no value: owed by ")
			if !found || !owedBy.MatchString(owner) {
				t.Errorf("%s names %q, which is no owed number", check.name, fault)
				continue
			}
			named = append(named, row+": "+label)
		}
		if !slices.Equal(named, owed) {
			t.Errorf("%s names the owed numbers %q, want %q", check.name, named, owed)
		}
	}

	for _, control := range []struct {
		name, row string
		change    func(row *topology.Store)
		want      string
	}{
		{"the queued request's size without its source", "ENVOY_CATCHUP_REQUESTS",
			func(row *topology.Store) { row.Sizing.Terms[0].Size.Source = "" },
			"names no source"},
		{"a placeholder count of context positions", "KV_envoy_session_positions",
			func(row *topology.Store) { row.Sizing.Terms[0].Count.Value = "1000" },
			"states 1000 and names no source"},
		{"the budget's write rate owed by no one", "KV_envoy_sender_budget",
			func(row *topology.Store) { row.Sizing.Terms[1].Rate.Owed = "" },
			"names no issue that owes it"},
		{"a byte limit on the queue", "ENVOY_CATCHUP_REQUESTS",
			func(row *topology.Store) { setMaxBytes(row, 64*mib) },
			"declares a byte limit of"},
	} {
		changed := topology.RowsINFRA8632()
		control.change(&changed[rowIndex(t, changed, control.row)])
		if got := catchupNumberFaults(changed); len(got) != 1 || !strings.HasPrefix(got[0], control.row+": ") || !strings.Contains(got[0], control.want) {
			t.Errorf("control: with %s the check names %q, want one fault of %s that %s", control.name, got, control.row, control.want)
		}
	}
}

// catchupRecord is the longest message a term of a catch-up row counts: its subject, the headers
// its writer sends, which nats-server stores beside the value, and its value's encoded maximum.
type catchupRecord struct {
	subject, header string
	value           int
}

// catchupRecordFaults names each term of rows whose size is not its longest record as nats-server
// 2.15.3's file store keeps it (topology.RecordBytes over records'), each subject records gives
// that the row's stream does not take, and each term records holds no longest record of.
func catchupRecordFaults(rows []topology.Store, records map[string]catchupRecord) []string {
	var faults []string
	for _, row := range rows {
		subjects := row.Config().Subjects
		for _, term := range row.Sizing.Terms {
			key := row.Name() + ": " + term.What
			record, ok := records[key]
			if !ok {
				faults = append(faults, key+": the test knows no longest record of it")
				continue
			}
			if !slices.ContainsFunc(subjects, func(s string) bool { return topology.SubjectsOverlap(record.subject, s) }) {
				faults = append(faults, fmt.Sprintf("%s: the longest record's subject %s is none of the stream's %v", key, record.subject, subjects))
			}
			if want := strconv.Itoa(topology.RecordBytes(len(record.subject), len(record.header), record.value)); term.Size.Value != want {
				faults = append(faults, fmt.Sprintf("%s: states a size of %q, want %s, its longest record as the file store keeps it", key, term.Size.Value, want))
			}
		}
	}
	return faults
}

// Each size of the catch-up rows is its term's longest record as the file store keeps it
// (topology.RecordBytes), built here from its longest parts: a session id of 253 bytes, the most a
// KV key token of the native path holds; a context id of 64 and a request id of 32 hexadecimal
// characters; a sequence of 20 digits, 2^64 - 1, as a conditional write's expected last sequence;
// the longest TTL text a budget record's write carries, Go's text of a whole number of seconds up
// to 100 years, the longest refill time senderbudget takes; and the encoded maxima the wire
// contracts state: 8,668 B for a queued request (listenerwire.CatchupQueuedRequestMaxBytes),
// 1,047,552 B for a budget record (listenerwire.CatchupBudgetRecordMaxBytes) and 818 B for a
// position (native.PositionMaxBytes). A queued request is stored under its message id and the
// expected stream; a budget record by a write conditional on its key's last sequence that names
// the expected stream and carries its Nats-TTL; a position by a write conditional on its key's last
// revision. The controls state the queued request's size as its value alone, and the budget
// record's headers without its Nats-TTL, and the check names the terms each changes.
func TestTheCatchupRowsSizeEachRecordAsTheFileStoreKeepsIt(t *testing.T) {
	t.Parallel()
	sid := strings.Repeat("s", 253)
	ctx := strings.Repeat("c", 64)
	request := strings.Repeat("f", 32)
	expected := "Nats-Expected-Last-Subject-Sequence: " + strconv.FormatUint(math.MaxUint64, 10) + "\r\n"
	// One second short of 100 years, 875999h59m59s: the most digits of hours that 876,000 hours
	// allow, and two each of minutes and seconds, so no whole number of seconds up to 100 years
	// has a longer text.
	ttl := "Nats-TTL: " + (100*365*24*time.Hour - time.Second).String() + "\r\n"
	budget := catchupRecord{
		"$KV.envoy_sender_budget." + sid,
		"NATS/1.0\r\n" + ttl + "Nats-Expected-Stream: KV_envoy_sender_budget\r\n" + expected + "\r\n",
		1_047_552,
	}
	barrier := func(bucket string) catchupRecord {
		return catchupRecord{"$KV." + bucket + ".hold.barrier", "", 22}
	}
	records := map[string]catchupRecord{
		"ENVOY_CATCHUP_REQUESTS: queued requests": {
			"envoy.catchup-queue.v1.session." + sid + "." + ctx,
			"NATS/1.0\r\nNats-Msg-Id: " + sid + "." + ctx + "." + request + "\r\nNats-Expected-Stream: ENVOY_CATCHUP_REQUESTS\r\n\r\n",
			8_668,
		},
		"KV_envoy_sender_budget: sender budget records": budget,
		"KV_envoy_sender_budget: budget writes":         budget,
		"KV_envoy_sender_budget: the hold barrier":      barrier("envoy_sender_budget"),
		"KV_envoy_session_positions: native context positions": {
			"$KV.envoy_session_positions." + sid + "." + ctx, "NATS/1.0\r\n" + expected + "\r\n", 818,
		},
		"KV_envoy_session_positions: legacy positions of moved sessions": {
			"$KV.envoy_session_positions." + sid + ".legacy", "NATS/1.0\r\n" + expected + "\r\n", 818,
		},
		"KV_envoy_session_positions: the hold barrier": barrier("envoy_session_positions"),
	}
	if found := catchupRecordFaults(topology.RowsINFRA8632(), records); len(found) > 0 {
		t.Errorf("the catch-up rows' sizes are not their longest records:\n%s", strings.Join(found, "\n"))
	}

	changed := topology.RowsINFRA8632()
	changed[0].Sizing.Terms[0].Size.Value = "8668"
	if got := catchupRecordFaults(changed, records); len(got) != 1 || !strings.HasPrefix(got[0], "ENVOY_CATCHUP_REQUESTS: queued requests: ") {
		t.Errorf("control: with the queued request's size its value alone the check names %q, want the queued requests alone", got)
	}

	untimed := budget
	untimed.header = strings.Replace(budget.header, ttl, "", 1)
	withoutTTL := maps.Clone(records)
	withoutTTL["KV_envoy_sender_budget: sender budget records"] = untimed
	withoutTTL["KV_envoy_sender_budget: budget writes"] = untimed
	got := catchupRecordFaults(topology.RowsINFRA8632(), withoutTTL)
	if len(got) != 2 || !strings.HasPrefix(got[0], "KV_envoy_sender_budget: sender budget records: ") || !strings.HasPrefix(got[1], "KV_envoy_sender_budget: budget writes: ") {
		t.Errorf("control: with the budget record's headers without its Nats-TTL the check names %q, want the two budget terms", got)
	}
}
