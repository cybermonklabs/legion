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

var catchupStores = []string{"ENVOY_CATCHUP_REQUESTS", "KV_envoy_sender_budget", "KV_envoy_session_positions"}

var owedBy = regexp.MustCompile(`INFRA-[0-9]+`)

type labelled struct {
	label  string
	number *topology.Number
}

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

// DeclaredFor does not reject owed inputs, so these rows must not provision unlimited stores.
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

// Run storage's own source and fit checks on the rows outside the provisioned table. Their only
// faults should be the explicitly owed inputs, not guessed limits or missing provenance.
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
		{"a stated count of predecessor progress keys beside its owed one", "KV_envoy_session_positions",
			func(row *topology.Store) {
				row.Sizing.Terms[2].Count.Value = "2758"
				row.Sizing.Terms[2].Count.Source = "a count of retained predecessor keys"
			},
			"states 2758 and names an issue that owes it"},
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

type catchupRecord struct {
	subject, header string
	value           int
}

func catchupRecordFaults(rows []topology.Store, records map[string]*catchupRecord) []string {
	var faults []string
	seen := make(map[string]bool, len(records))
	for _, row := range rows {
		subjects := row.Config().Subjects
		for _, term := range row.Sizing.Terms {
			key := row.Name() + ": " + term.What
			seen[key] = true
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
	for _, key := range slices.Sorted(maps.Keys(records)) {
		if !seen[key] {
			faults = append(faults, key+": the row omits this record family")
		}
	}
	return faults
}

// The byte oracle constructs wire records independently: body, headers and subject all contribute
// to the capacity needed even when the bucket keeps only the newest revision of each key.
func TestTheCatchupRowsSizeEachRecordAsTheFileStoreKeepsIt(t *testing.T) {
	t.Parallel()
	sid := strings.Repeat("s", 1905)
	legacySID := strings.Repeat("s", 253)
	ctx := strings.Repeat("c", 64)
	request := strings.Repeat("f", 32)
	expected := "Nats-Expected-Last-Subject-Sequence: " + strconv.FormatUint(math.MaxUint64, 10) + "\r\n"
	var longest string
	// Every legal refill time is a whole second no greater than 60 × burst 2,000, at the least
	// positive rate of one a minute. Checking the whole interval also covers every deployed rate.
	for refill := time.Second; refill <= 60*2000*time.Second; refill += time.Second {
		if text := (2 * refill).String(); len(text) > len(longest) {
			longest = text
		}
	}
	ttl := "Nats-TTL: " + longest + "\r\n"
	legacy := `{"protocol":1,"source_stream_id":"` + strings.Repeat("s", 64) + `","source_seq":9007199254740991}`
	progress := `{"protocol":1,"mailbox_stream_id":"` + strings.Repeat("s", 64) + `","progress":9007199254740991,"sent_through":9007199254740991}`
	budget := &catchupRecord{
		"$KV.envoy_sender_budget." + sid,
		"NATS/1.0\r\n" + ttl + "Nats-Expected-Stream: KV_envoy_sender_budget\r\n" + expected + "\r\n",
		966_050,
	}
	barrier := func(bucket string) *catchupRecord {
		return &catchupRecord{"$KV." + bucket + ".hold.barrier", "", 22}
	}
	records := map[string]*catchupRecord{
		"ENVOY_CATCHUP_REQUESTS: queued requests": {
			"envoy.catchup-queue.v1.session." + sid + "." + ctx,
			"NATS/1.0\r\nNats-Msg-Id: " + sid + "." + ctx + "." + request + "\r\nNats-Expected-Stream: ENVOY_CATCHUP_REQUESTS\r\n\r\n",
			10_320,
		},
		"KV_envoy_sender_budget: sender budget records": budget,
		"KV_envoy_sender_budget: budget writes":         budget,
		"KV_envoy_sender_budget: the hold barrier":      barrier("envoy_sender_budget"),
		"KV_envoy_session_positions: native context positions": {
			"$KV.envoy_session_positions.n." + strings.Repeat("f", 64), "NATS/1.0\r\n" + expected + "\r\n", 2_559,
		},
		"KV_envoy_session_positions: legacy positions of moved sessions": {
			"$KV.envoy_session_positions." + legacySID + ".legacy", "NATS/1.0\r\n" + expected + "\r\n", len(legacy),
		},
		"KV_envoy_session_positions: predecessor progress keys": {
			"$KV.envoy_session_positions.p." + strings.Repeat("f", 64),
			"NATS/1.0\r\nNats-Expected-Stream: KV_envoy_session_positions\r\n" + expected + "\r\n",
			len(progress),
		},
		"KV_envoy_session_positions: the hold barrier": barrier("envoy_session_positions"),
	}
	if found := catchupRecordFaults(topology.RowsINFRA8632(), records); len(found) > 0 {
		t.Errorf("the catch-up rows' sizes are not their longest records:\n%s", strings.Join(found, "\n"))
	}

	changed := topology.RowsINFRA8632()
	changed[0].Sizing.Terms[0].Size.Value = "10320"
	if got := catchupRecordFaults(changed, records); len(got) != 1 || !strings.HasPrefix(got[0], "ENVOY_CATCHUP_REQUESTS: queued requests: ") {
		t.Errorf("control: with the queued request's size its value alone the check names %q, want the queued requests alone", got)
	}

	untimed := *budget
	untimed.header = strings.Replace(budget.header, ttl, "", 1)
	withoutTTL := maps.Clone(records)
	withoutTTL["KV_envoy_sender_budget: sender budget records"] = &untimed
	withoutTTL["KV_envoy_sender_budget: budget writes"] = &untimed
	got := catchupRecordFaults(topology.RowsINFRA8632(), withoutTTL)
	if len(got) != 2 || !strings.HasPrefix(got[0], "KV_envoy_sender_budget: sender budget records: ") || !strings.HasPrefix(got[1], "KV_envoy_sender_budget: budget writes: ") {
		t.Errorf("control: with the budget record's headers without its Nats-TTL the check names %q, want the two budget terms", got)
	}

	sized := topology.RowsINFRA8632()
	sized[2].Sizing.Terms[2].Size = topology.Number{Value: "2758", Source: "the native position's size"}
	if got := catchupRecordFaults(sized, records); len(got) != 1 || !strings.HasPrefix(got[0], "KV_envoy_session_positions: predecessor progress keys: ") {
		t.Errorf("control: with a size of the predecessor progress keys the check names %q, want those keys alone", got)
	}

	omittedStream := maps.Clone(records)
	withoutStream := *records["KV_envoy_session_positions: predecessor progress keys"]
	withoutStream.header = strings.Replace(withoutStream.header, "Nats-Expected-Stream: KV_envoy_session_positions\r\n", "", 1)
	omittedStream["KV_envoy_session_positions: predecessor progress keys"] = &withoutStream
	if got := catchupRecordFaults(topology.RowsINFRA8632(), omittedStream); len(got) != 1 || !strings.HasPrefix(got[0], "KV_envoy_session_positions: predecessor progress keys: ") {
		t.Errorf("control: omitting the predecessor writer's stream header names %q, want that family alone", got)
	}

	short := maps.Clone(records)
	for _, key := range []string{"ENVOY_CATCHUP_REQUESTS: queued requests", "KV_envoy_sender_budget: sender budget records", "KV_envoy_sender_budget: budget writes"} {
		record := *records[key]
		record.subject = strings.ReplaceAll(record.subject, sid, legacySID)
		record.header = strings.ReplaceAll(record.header, sid, legacySID)
		short[key] = &record
	}
	got = catchupRecordFaults(topology.RowsINFRA8632(), short)
	if len(got) != 3 || !strings.HasPrefix(got[0], "ENVOY_CATCHUP_REQUESTS: queued requests: ") || !strings.HasPrefix(got[1], "KV_envoy_sender_budget: sender budget records: ") || !strings.HasPrefix(got[2], "KV_envoy_sender_budget: budget writes: ") {
		t.Errorf("control: with native session ids at the legacy path's bound the check names %q, want the queued requests and the two budget terms", got)
	}

	missing := topology.RowsINFRA8632()
	missing[2].Sizing.Terms = slices.Delete(missing[2].Sizing.Terms, 2, 3)
	if got := catchupRecordFaults(missing, records); len(got) != 1 || !strings.HasPrefix(got[0], "KV_envoy_session_positions: predecessor progress keys: ") {
		t.Errorf("control: with the predecessor progress family omitted the check names %q, want that family alone", got)
	}
}
