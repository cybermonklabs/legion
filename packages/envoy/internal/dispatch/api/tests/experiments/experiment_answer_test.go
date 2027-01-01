//go:build testhooks

package experiments_test

import (
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

func experimentPaths(t reflect.Type, prefix string, leaves map[string]bool) []string {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t == reflect.TypeFor[time.Time]() || leaves[prefix] {
		return []string{prefix}
	}
	var paths []string
	for index := range t.NumField() {
		field := t.Field(index)
		if field.Anonymous {
			paths = append(paths, experimentPaths(field.Type, prefix, leaves)...)
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		if prefix != "" {
			name = prefix + "." + name
		}
		paths = append(paths, experimentPaths(field.Type, name, leaves)...)
	}
	return paths
}

var experimentSessionRowPaths = []string{
	"host", "session_id", "role", "issue_key", "found_by", "started_at", "ended_at", "tie_version", "hours", "hours_unknown", "open_ms",
	"open_ms_unknown", "parts_unknown.part", "parts_unknown.reason", "parts_may_include.part", "parts_may_include.reason",
	"states", "tools.class", "tools.ms", "tools.work_ms", "tools.starts", "tools_unknown", "tools_work_unknown", "model_calls", "calls_unknown",
	"usd", "usd_unknown", "unpriced",
}

var experimentPartPaths = []string{
	"work", "model_work", "failed_request_in_model", "waiting", "stalled", "interrupted", "outside_classifier",
	"residual_gap", "unknown",
	"build_wait", "ci_wait", "merge_queue_wait", "person_wait", "refused_model_call", "failed_model_request",
	"agent_wait", "command_wait", "idle", "interrupted_other", "cause_unknown",
}

func experimentUnder(prefix string, paths []string) []string {
	under := make([]string, 0, len(paths))
	for _, path := range paths {
		under = append(under, prefix+"."+path)
	}
	return under
}

// TestTheExperimentAnswersHaveTheAgreedMembers holds both routes' answers to the members the
// agreed contract lists, each member path written as a literal: the item's experiment, label,
// window, delivered (with pulls and commits, each changed path as {path, reason}), grades (with
// each measure's coverage, before, runs and added), record (with its readings and the six metric
// keys), total (with tools of {class, ms, work_ms, starts}, the 20 parts, parts_may_include and a
// reason beside each count a refused read leaves null), roles (with top in the session row's
// shape), cost (with the one reason of its three counts), per_proof, others, sessions and the five
// sources, each {observed_at, version, published_at, reason}; and each collection item's
// experiment. The Dispatch-only members issues, pages and telemetry are checked by name alone. A
// member the contract does not list, or one it lists and the answer lacks, fails.
func TestTheExperimentAnswersHaveTheAgreedMembers(t *testing.T) {
	t.Parallel()
	leaves := map[string]bool{"issues": true, "pages": true, "telemetry": true}
	parts := experimentUnder("parts", experimentPartPaths)
	want := []string{
		"experiment", "label", "window.from", "window.to", "issues", "telemetry", "pages",
		"delivered.repositories", "delivered.merges", "delivered.proofs", "delivered.proof_changes", "delivered.unknown",
		"delivered.reason", "delivered.days.day", "delivered.days.merges", "delivered.days.proofs",
		"delivered.days.proof_changes", "delivered.pulls.repo", "delivered.pulls.number", "delivered.pulls.sha",
		"delivered.pulls.merged_at", "delivered.pulls.kind", "delivered.pulls.changed_paths.path",
		"delivered.pulls.changed_paths.reason", "delivered.commits.repo",
		"delivered.commits.sha", "delivered.commits.committed_at", "delivered.commits.kind",
		"delivered.commits.changed_paths.path", "delivered.commits.changed_paths.reason",
		"grades.measures.measure", "grades.measures.coverage.covered_from", "grades.measures.coverage.covered_until",
		"grades.measures.coverage.listed_at", "grades.measures.coverage.state", "grades.measures.coverage.reason",
		"grades.measures.added.build_functions", "grades.measures.added.points", "grades.measures.added.from",
		"grades.measures.added.through", "grades.measures.added.covers_window", "grades.measures.reason", "grades.reason",
		"record.metrics", "record.run_id", "record.run_name", "record.repository", "record.readings.at",
		"record.readings.step", "record.readings.values.checked.points", "record.readings.values.total.points",
		"record.readings.values.checked.built.functions", "record.readings.values.checked.built.proofs",
		"record.readings.values.checked.built.links", "record.readings.values.total.functions", "record.reason",
		"total.sessions", "total.sessions_unknown", "total.hours", "total.hours_unknown", "total.open_ms", "total.open_ms_unknown", "total.parts_unknown.part",
		"total.parts_unknown.reason", "total.unmeasured", "total.tools.class", "total.tools.ms", "total.tools.starts",
		"total.tools_unknown",
		"roles.role", "roles.sessions", "roles.sessions_unknown.detail", "roles.sessions_unknown.reason",
		"roles.hours", "roles.hours_unknown", "roles.parts_unknown.part", "roles.parts_unknown.reason", "roles.states",
		"roles.tools.class", "roles.tools.ms", "roles.tools.starts", "roles.tools_unknown", "roles.model_calls", "roles.calls_unknown",
		"roles.usd", "roles.usd_unknown", "roles.unpriced", "roles.unmeasured",
		"roles.top_unknown",
		"cost.usd", "cost.usd_unknown", "cost.model_calls", "cost.unpriced", "cost.uncosted", "cost.calls_unknown",
		"per_proof.work_ms", "per_proof.work_ms_reason", "per_proof.usd", "per_proof.usd_reason", "per_proof.proofs",
		"others.hosts", "others.sessions", "others.sessions_unknown", "others.usd", "others.usd_unknown", "others.tools.class", "others.tools.ms",
		"others.tools.starts", "others.tools_unknown", "notes",
	}
	for _, run := range []string{"before", "runs"} {
		want = append(want, experimentUnder("grades.measures."+run, []string{
			"repository_id", "repo", "branch", "commit", "release_slug", "release_commit", "run_id", "run_attempt", "pushed_at",
			"graded_at", "loaded_at", "state", "reason", "decision_url", "build_functions", "build_proofs", "build_links", "points",
			"totals.points", "totals.functions", "totals.proofs", "totals.links",
		})...)
	}
	for _, holder := range []string{"total", "roles"} {
		want = append(want, experimentUnder(holder, []string{
			"tools.work_ms", "tools_work_unknown", "parts_may_include.part", "parts_may_include.reason",
		})...)
	}
	want = append(want, "others.tools.work_ms", "others.tools_work_unknown")
	for _, source := range []string{"sessions", "calls", "merges", "grades", "record"} {
		want = append(want, experimentUnder("sources."+source, []string{"observed_at", "version", "published_at", "reason"})...)
	}
	want = append(want, experimentUnder("total", parts)...)
	want = append(want, experimentUnder("roles", parts)...)
	want = append(want, experimentUnder("roles.top", experimentSessionRowPaths)...)
	want = append(want, experimentUnder("roles.top", parts)...)
	want = append(want, experimentUnder("sessions", experimentSessionRowPaths)...)
	want = append(want, experimentUnder("sessions", parts)...)
	slices.Sort(want)
	got := experimentPaths(reflect.TypeFor[experimentAnswer](), "", leaves)
	slices.Sort(got)
	if len(got) == 0 {
		t.Fatal("UNKNOWN: the item answer's type gave no member path")
	}
	if missing, extra := experimentDifference(want, got), experimentDifference(got, want); len(missing)+len(extra) > 0 {
		t.Errorf("the item answer lacks %q and has members the contract does not list: %q", missing, extra)
	}
	list := experimentPaths(reflect.TypeFor[api.ExperimentLabelsReadForTest](), "",
		map[string]bool{"pages": true, "telemetry": true, "items.numbers": true, "items.sessions": true})
	slices.Sort(list)
	wantList := []string{
		"items.cache.cutoff", "items.cache.generation", "items.cache.state", "items.experiment", "items.issues", "items.label",
		"items.numbers", "items.session_count", "items.session_count_unknown", "items.sessions", "limit", "offset",
		"pages", "telemetry", "total", "total_unknown.detail", "total_unknown.reason", "window.from", "window.to",
	}
	if missing, extra := experimentDifference(wantList, list), experimentDifference(list, wantList); len(missing)+len(extra) > 0 {
		t.Errorf("the collection answer lacks %q and has members the contract does not list: %q", missing, extra)
	}
}

func experimentDifference(of, without []string) []string {
	var rest []string
	for _, path := range of {
		if !slices.Contains(without, path) {
			rest = append(rest, path)
		}
	}
	return rest
}

// TestPerProofDividesTheWorkAndTheCostByTheWindowsDeliveredProofs holds work_ms and usd per proof
// to one divisor, the window's delivered proofs, on every window: work 10,001 ms and 2 USD over 4
// proofs give 2,500 ms (rounded down) and 0.5 USD, and 1 USD over 3 proofs gives 0.333333, rounded
// to six places. The cost divides the sent cost's whole micro-dollars in integers, half away from
// zero: 249 micro-dollars over 2 proofs give 0.000125, where a float64 quotient, 124.49999999999999
// millionths, would round down. Each reason is null while its number is known. With no proof, both
// numbers are null and each reason says there is no delivered proof; with unknown proofs, each
// reason is the count's; with an unknown total, its number's reason is the total's and the other
// number stays known. The control is the same totals over 5 proofs, which moves both numbers.
func TestPerProofDividesTheWorkAndTheCostByTheWindowsDeliveredProofs(t *testing.T) {
	t.Parallel()
	const countWhy, workWhy, usdWhy = "the merges are unknown", "the split is unknown", "the cost is unknown"
	perProof := func(proofs *int, work *uint64, usdMicros *int64) string {
		var workUnknown, usdUnknown *string
		if work == nil {
			workUnknown = new(workWhy)
		}
		var usd *big.Int
		if usdMicros == nil {
			usdUnknown = new(usdWhy)
		} else {
			usd = big.NewInt(*usdMicros)
		}
		delivered := api.ExperimentDeliveredReadForTest{Proofs: proofs}
		if proofs == nil {
			delivered.Reason = new(countWhy)
		}
		text, err := json.Marshal(api.ExperimentPerProofOfForTest(delivered, work, workUnknown, usd, usdUnknown))
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	for _, check := range []struct {
		name   string
		proofs *int
		work   *uint64
		usd    *int64
		want   string
	}{
		{"four proofs", new(4), new(uint64(10_001)), new(int64(2_000_000)),
			`{"work_ms":2500,"work_ms_reason":null,"usd":0.5,"usd_reason":null,"proofs":4}`},
		{"control: five proofs", new(5), new(uint64(10_001)), new(int64(2_000_000)),
			`{"work_ms":2000,"work_ms_reason":null,"usd":0.4,"usd_reason":null,"proofs":5}`},
		{"three proofs of one dollar", new(3), new(uint64(9)), new(int64(1_000_000)),
			`{"work_ms":3,"work_ms_reason":null,"usd":0.333333,"usd_reason":null,"proofs":3}`},
		{"a half micro-dollar per proof rounds away from zero", new(2), new(uint64(9)), new(int64(249)),
			`{"work_ms":4,"work_ms_reason":null,"usd":0.000125,"usd_reason":null,"proofs":2}`},
		{"five micro-dollars over two proofs", new(2), new(uint64(9)), new(int64(5)),
			`{"work_ms":4,"work_ms_reason":null,"usd":0.000003,"usd_reason":null,"proofs":2}`},
		{"no proof", new(0), new(uint64(10_001)), new(int64(2_000_000)),
			`{"work_ms":null,"work_ms_reason":"no delivered proof in the window","usd":null,` +
				`"usd_reason":"no delivered proof in the window","proofs":0}`},
		{"unknown proofs", nil, new(uint64(10_001)), new(int64(2_000_000)),
			`{"work_ms":null,"work_ms_reason":"the merges are unknown","usd":null,"usd_reason":"the merges are unknown","proofs":null}`},
		{"unknown work", new(4), nil, new(int64(2_000_000)),
			`{"work_ms":null,"work_ms_reason":"the split is unknown","usd":0.5,"usd_reason":null,"proofs":4}`},
		{"unknown cost", new(4), new(uint64(10_001)), nil,
			`{"work_ms":2500,"work_ms_reason":null,"usd":null,"usd_reason":"the cost is unknown","proofs":4}`},
	} {
		if got := perProof(check.proofs, check.work, check.usd); got != check.want {
			t.Errorf("%s: per_proof = %s, want %s", check.name, got, check.want)
		}
	}
	t.Run("exact duration wire", func(t *testing.T) {
		row := api.ExperimentSessionReadForTest{
			OpenMS: new(api.ExperimentMillisecondsForTest(0, 1)),
			Parts:  api.ExperimentPartsReadForTest{Work: new(api.ExperimentMillisecondsForTest(2, 0))},
			Tools:  []api.ExperimentToolReadForTest{{Class: "shell", MS: api.ExperimentMillisecondsForTest(0, 2), Starts: 1}},
			States: map[string]api.ExperimentDurationForTest{"tool_work": api.ExperimentMillisecondsForTest(0, 1)},
		}
		wire := experimentWireAs[experimentWire](t, []byte(experimentJSON(t, row)))
		requireExperimentFields(t, "duration", wire, map[string]string{
			"open_ms": "0.000001",
			"tools":   `[{"class":"shell","ms":0.000002,"work_ms":null,"starts":1}]`,
			"states":  `{"tool_work":0.000001}`,
		})
		requireExperimentFields(t, "work", experimentWireAs[experimentWire](t, wire["parts"]), map[string]string{"work": "2"})
	})
}

// TestEveryExperimentDollarAmountIsRoundedToSixPlacesHalfAwayFromZero holds the one rounding of a
// served USD value: from whole pico-dollars to six decimal places, in integers, half away from
// zero, so 1,500,000 pico-dollars give 0.000002 and -2,500,000 give -0.000003, -2/3 USD gives
// -0.666667 as 2/3 gives 0.666667, and a value of six places or fewer is unchanged. The control is
// 1/3 USD, which rounds down.
func TestEveryExperimentDollarAmountIsRoundedToSixPlacesHalfAwayFromZero(t *testing.T) {
	t.Parallel()
	for _, check := range []struct {
		pico int64
		want float64
	}{
		{666_666_666_667, 0.666667},
		{-666_666_666_667, -0.666667},
		{333_333_333_333, 0.333333},
		{400_000_000_000, 0.4},
		{12_345_678_000_000, 12.345678},
		{1_500_000, 0.000002},
		{-2_500_000, -0.000003},
		{124_500_000, 0.000125},
		{124_499_999, 0.000124},
	} {
		if got := *api.ExperimentUSDForTest(big.NewInt(check.pico)); got != check.want {
			t.Errorf("experimentUSD(%d pico-dollars) = %v, want %v", check.pico, got, check.want)
		}
	}
	if api.ExperimentUSDForTest(nil) != nil {
		t.Error("experimentUSD(nil) is a number, want nil: an unknown amount stays unknown")
	}
}

// TestModelWorkIsNullUntilTheSessionHoursCarryNetModelTime holds model_work and
// failed_request_in_model null in every parts object, each beside the one reason "session hours
// give no model time net of failed requests", because the hours give the model state with its
// failed requests inside: the raw model total is never sent as model work. The control is the same
// hour's work, which the model state does reach: 4,000 ms of model and 1,000 of tool work give
// work 5,000, so the hour holds model time and the null is not for lack of it.
func TestModelWorkIsNullUntilTheSessionHoursCarryNetModelTime(t *testing.T) {
	t.Parallel()
	var group api.ExperimentGroupForTest
	(*api.ExperimentGroupSessionsForTest(&group)) = 1
	api.ExperimentSplitAddSumForTest(api.ExperimentGroupSplitForTest(&group), telemetry.ExperimentSessionSum{
		Hours: 1, OpenMS: 5000,
		States: []telemetry.ExperimentStateTime{{State: "model", MS: 4000}, {State: "tool_work", MS: 1000}},
	})
	parts, unknown := api.ExperimentPartsOfForTest(&group, nil)
	var members map[string]any
	if err := json.Unmarshal([]byte(experimentJSON(t, parts)), &members); err != nil {
		t.Fatal(err)
	}
	if work, ok := members["work"].(float64); !ok || work != 5000 {
		t.Fatalf("UNKNOWN: work = %v, want the hour's 5000 ms, so the null below may be for lack of model time", members["work"])
	}
	reasons := map[string]string{}
	for _, part := range unknown {
		reasons[part.Part] = part.Reason
	}
	for _, name := range []string{"model_work", "failed_request_in_model"} {
		value, present := members[name]
		if !present || value != nil || reasons[name] != "session hours give no model time net of failed requests" {
			t.Errorf("%s = %v (present %t) beside reason %q; want null beside \"session hours give no model time net of failed requests\"",
				name, value, present, reasons[name])
		}
	}
}

// TestNoToolHasWorkByClassAndNoPartMayIncludeMore holds every tools list of the answer, in each
// role, each role's top row, each session and others, to items of {class, ms, work_ms, starts}
// whose work_ms is null beside the list's one reason tools_work_unknown, "session hours give no
// tool work by class", while ms and starts stay as the hours give them; and every object that
// holds parts to carry parts_may_include as an empty list, for Dispatch runs no rule that could
// have examined more. A session's own tools_unknown is null when it has hour rows and names the
// missing hour row when it has none. The control is the hours' 1,000 ms and 2 starts of bash,
// which the items keep.
func TestNoToolHasWorkByClassAndNoPartMayIncludeMore(t *testing.T) {
	t.Parallel()
	read := *api.NewExperimentReadingForTest(api.ExperimentReadingFieldsForTest{
		Ties: []telemetry.ExperimentSessionTie{
			{IssueKey: "SBX-1", Host: "h1", SessionID: "s1", WorkerRole: "implementer"},
			{IssueKey: "SBX-1", Host: "h1", SessionID: "s2", WorkerRole: "implementer"},
		},
		Sums: []telemetry.ExperimentSessionSum{{
			Host: "h1", SessionID: "s1", IssueKey: "SBX-1", Hours: 1, OpenMS: 3_600_000, ModelCalls: 1, PricedPUSD: big.NewInt(100_000_000_000),
			States: []telemetry.ExperimentStateTime{{State: "model", MS: 500}, {State: "tool_work", MS: 1000}},
			Tools:  []telemetry.ExperimentToolTime{{Class: "bash", MS: 1000, Starts: 2}, {Class: "edit", MS: 1000, Starts: 1}},
		}},
	})
	sums := api.ExperimentSumsOfForTest(read)
	sessions := api.ExperimentSumsSessionReadsForTest(sums, api.ExperimentSumsOrderForTest(sums))
	others, _ := api.ExperimentOthersOfForTest([]string{"h1"}, read, nil)
	var answer map[string]any
	if err := json.Unmarshal([]byte(experimentJSON(t, map[string]any{
		"sessions": sessions, "roles": api.ExperimentSumsRoleReadsForTest(sums, nil, nil), "others": others,
	})), &answer); err != nil {
		t.Fatal(err)
	}
	lists, partsObjects := 0, 0
	var walk func(at string, value any)
	walk = func(at string, value any) {
		switch value := value.(type) {
		case []any:
			for index, item := range value {
				walk(fmt.Sprintf("%s.%d", at, index), item)
			}
		case map[string]any:
			if tools, held := value["tools"].([]any); held {
				lists++
				if reason, present := value["tools_work_unknown"]; !present || reason != "session hours give no tool work by class" {
					t.Errorf("%s.tools_work_unknown = %v (present %t), want \"session hours give no tool work by class\"", at, reason, present)
				}
				for index, item := range tools {
					tool, _ := item.(map[string]any)
					if work, present := tool["work_ms"]; !present || work != nil {
						t.Errorf("%s.tools.%d.work_ms = %v (present %t), want null", at, index, work, present)
					}
					if tool["class"] == "bash" && (tool["ms"] != 1000.0 || tool["starts"] != 2.0) {
						t.Errorf("control: %s.tools.%d = %v, want bash's 1000 ms and 2 starts kept", at, index, tool)
					}
				}
			}
			if _, held := value["parts"].(map[string]any); held {
				partsObjects++
				if may, present := value["parts_may_include"].([]any); !present || may == nil || len(may) != 0 {
					t.Errorf("%s.parts_may_include = %v (present %t), want []", at, value["parts_may_include"], present)
				}
			}
			for key, inner := range value {
				walk(at+"."+key, inner)
			}
		}
	}
	walk("answer", answer)
	if lists < 4 || partsObjects < 4 {
		t.Fatalf("UNKNOWN: the walk found %d tools lists and %d objects with parts, want at least 4 of each", lists, partsObjects)
	}
	toolsUnknown := map[string]any{}
	for _, session := range answer["sessions"].([]any) {
		row := session.(map[string]any)
		toolsUnknown[row["session_id"].(string)] = row["tools_unknown"]
	}
	if toolsUnknown["s1"] != nil || !strings.Contains(fmt.Sprint(toolsUnknown["s2"]), "no hour row in the window") {
		t.Errorf("the sessions' tools_unknown = %v; want s1 null and s2 naming its missing hour row", toolsUnknown)
	}
}
