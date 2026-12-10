package envoyload

import (
	"cmp"
	"fmt"
	"slices"
)

// The sides of the checks (README "The checks of side A", and side B's COUNTERS.md). A clause's
// side is the side whose judge gives its verdict; a check of both sides holds clauses of each.
const (
	SideA  = "A"
	SideB  = "B"
	SideAB = "A/B"
)

// VariantUnrelayedPlant is the variant of h-v-events' never-relayed plant control and its three
// copies: the normal clauses and events.unrelayed-population, which no other run requires.
const VariantUnrelayedPlant = "unrelayed_plant"

// ManifestClause is one clause of a check.
type ManifestClause struct {
	// ID is the clause id that expect_fail and the judge's verdicts name.
	ID string
	// Side is the side whose judge gives the clause's verdict, SideA or SideB.
	Side string
	// Only names the control variants that alone require the clause. A clause with none is
	// required by every variant but invalid_build.
	Only []string
	// BaselineNotAvailable marks a comparison of the receipts, hand-overs and moves, which a build
	// before the delivery change cannot make: a pre_counter_baseline run gives it an explicit
	// not_available verdict, which is no pass.
	BaselineNotAvailable bool
}

// CheckManifest is one check of the Verification document: every clause of the complete check,
// listed before any judge registers, and the aggregate clauses' dependencies.
type CheckManifest struct {
	Check string
	// Side is SideA, SideB or SideAB, as the Required clause IDs table gives it.
	Side    string
	Clauses []ManifestClause
	// AggregateDeps maps each aggregate or downstream clause to the clauses it is read from: a
	// dependency that does not pass fails the aggregate, blocked by it.
	AggregateDeps map[string][]string
}

// Clause is the manifest's clause id, and whether the check has it.
func (m CheckManifest) Clause(id string) (ManifestClause, bool) {
	i := slices.IndexFunc(m.Clauses, func(c ManifestClause) bool { return c.ID == id })
	if i < 0 {
		return ManifestClause{}, false
	}
	return m.Clauses[i], true
}

// hasVariant is whether a run of the check may declare variant: normal and pre_counter_baseline
// for every check, a control variant only where a clause of the check names it.
func (m CheckManifest) hasVariant(variant string) bool {
	switch variant {
	case VariantNormal, VariantPreCounterBaseline:
		return true
	case VariantInvalidBuild, VariantUnrelayedPlant:
		return slices.ContainsFunc(m.Clauses, func(c ManifestClause) bool { return slices.Contains(c.Only, variant) })
	}
	return false
}

// RequiredClauses is every clause id a run of variant must give a verdict, in the manifest's
// order. Normal and pre_counter_baseline runs require every clause but those of a control
// variant; invalid_build requires only its clause; unrelayed_plant requires the normal clauses
// and its own. A variant the check does not have is refused.
func (m CheckManifest) RequiredClauses(variant string) ([]string, error) {
	variant = cmp.Or(variant, VariantNormal)
	if !m.hasVariant(variant) {
		return nil, fmt.Errorf("check %s has no variant %q", m.Check, variant)
	}
	var ids []string
	for _, c := range m.Clauses {
		switch {
		case len(c.Only) > 0:
			if slices.Contains(c.Only, variant) {
				ids = append(ids, c.ID)
			}
		case variant != VariantInvalidBuild:
			ids = append(ids, c.ID)
		}
	}
	return ids, nil
}

// ExpandExpectedFailures is the set of clauses of check that fail with leaves: each leaf and,
// through AggregateDeps, each aggregate clause that depends on a clause of the set, in the
// manifest's order. A leaf that is no clause of check is refused.
func ExpandExpectedFailures(check string, leaves []string) ([]string, error) {
	m, ok := CheckClauseManifest(check)
	if !ok {
		return nil, fmt.Errorf("no check %q in the clause manifest", check)
	}
	set := map[string]bool{}
	for _, id := range leaves {
		if _, ok := m.Clause(id); !ok {
			return nil, fmt.Errorf("check %s has no clause %q", check, id)
		}
		set[id] = true
	}
	for grew := true; grew; {
		grew = false
		for agg, deps := range m.AggregateDeps {
			if !set[agg] && slices.ContainsFunc(deps, func(d string) bool { return set[d] }) {
				set[agg], grew = true, true
			}
		}
	}
	var out []string
	for _, c := range m.Clauses {
		if set[c.ID] {
			out = append(out, c.ID)
		}
	}
	return out, nil
}

// CheckClauseManifest is the manifest of check.
func CheckClauseManifest(check string) (CheckManifest, bool) {
	i := slices.IndexFunc(checkManifests, func(m CheckManifest) bool { return m.Check == check })
	if i < 0 {
		return CheckManifest{}, false
	}
	return checkManifests[i], true
}

// AllCheckManifests is every check of the manifest, in the Verification document's order.
func AllCheckManifests() []CheckManifest {
	return slices.Clone(checkManifests)
}

// clauseIDs makes the clauses of side, one for each id written after its check's prefix.
func clauseIDs(side, prefix string, names ...string) []ManifestClause {
	out := make([]ManifestClause, 0, len(names))
	for _, name := range names {
		out = append(out, ManifestClause{ID: prefix + "." + name, Side: side})
	}
	return out
}

// sideAEventClauses are side A's event and fault clauses, the whole of h-v-event-faults and side
// A's part of h-v-events.
func sideAEventClauses() []ManifestClause {
	return clauseIDs(SideA, "events", "counts", "timings", "consumer-reads", "stream-bytes", "kv-rate", "resources",
		"no-loss", "drop", "count-at-send", "drive-faults")
}

// withBaselineNotAvailable marks each clause of ids as one a pre_counter_baseline run reports
// not_available.
func withBaselineNotAvailable(clauses []ManifestClause, ids ...string) []ManifestClause {
	for i := range clauses {
		if slices.Contains(ids, clauses[i].ID) {
			clauses[i].BaselineNotAvailable = true
		}
	}
	return clauses
}

// prefixed is each name written after prefix.
func prefixed(prefix string, names ...string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, prefix+"."+name)
	}
	return out
}

// checkManifests is the Required clause IDs table of the plan and of README "The checks of side
// A": every clause of every check of the Verification document, side B's among them.
var checkManifests = []CheckManifest{
	{
		Check: "h-v-job",
		Side:  SideA,
		Clauses: append(
			clauseIDs(SideA, "job", "cluster", "replicas", "harness-identity", "target-identity", "not-served", "durable-results", "profile", "chart-once"),
			ManifestClause{ID: "job.invalid-build", Side: SideA, Only: []string{VariantInvalidBuild}},
		),
	},
	{
		Check: "h-v-profiles",
		Side:  SideA,
		Clauses: clauseIDs(SideA, "profiles", "axes", "burst", "question-map", "compare", "ten-times",
			"recipient-distribution", "topic-distribution", "stress-fanout", "stress-topics", "independent-offer"),
	},
	{
		// h-v-event-faults is side A's events check (Verification v18): the event and fault
		// clauses of h-v-events, judged with no receipt, move, bind, counter or excess comparator.
		Check:   "h-v-event-faults",
		Side:    SideA,
		Clauses: sideAEventClauses(),
	},
	{
		// h-v-events is the sibling issue's complete events check: side A's event and fault
		// clauses, given by side A's judge, and side B's comparisons, given by side B's.
		Check: "h-v-events",
		Side:  SideAB,
		Clauses: slices.Concat(
			sideAEventClauses(),
			withBaselineNotAvailable(
				clauseIDs(SideB, "events", "receipts", "handover", "open", "machine-moves", "binding-rule", "bind-records", "records", "excess"),
				prefixed("events", "receipts", "handover", "open", "machine-moves", "binding-rule", "bind-records", "records", "excess")...,
			),
			[]ManifestClause{{ID: "events.unrelayed-population", Side: SideB, Only: []string{VariantUnrelayedPlant}}},
		),
	},
	{
		Check:   "h-v-memory",
		Side:    SideA,
		Clauses: clauseIDs(SideA, "memory", "points", "complete", "window", "heap-default", "memstats", "no-audit", "latencies"),
	},
	{
		Check: "h-v-api-audit",
		Side:  SideA,
		Clauses: clauseIDs(SideA, "audit", "same-schedule", "readiness", "pinned", "quiet", "drain", "marker", "dimensions",
			"programs", "no-next", "step-volume", "step-total", "whole-total", "no-drop", "cost-reads"),
	},
	{
		Check:   "h-v-replay",
		Side:    SideA,
		Clauses: clauseIDs(SideA, "replay", "corpus", "answers", "rate", "public-input", "signature"),
	},
	{
		Check: "h-v-drive-events",
		Side:  SideA,
		Clauses: clauseIDs(SideA, "drives", "registration", "first-delivery", "role-kill", "handback", "refused-role",
			"revoked-role", "failed-requests", "resends", "replay-inflight", "bad-envelope", "unreadable-role", "event-exists"),
	},
	{
		Check: "h-v-counters",
		Side:  SideB,
		Clauses: withBaselineNotAvailable(
			clauseIDs(SideB, "counters", "no-move", "sent", "delivered", "handover", "completed", "nak", "refused", "expired",
				"deadletter", "gap", "minute-stored", "minute-delivered", "minute-refused", "minute-again", "minute-deadletter",
				"owed-age", "awaiting", "refusal-causes", "missing-consumer", "restart", "lifecycle", "forget-case", "open",
				"alert-refusal", "alert-missing", "alert-restart", "series", "lost-window", "repair-window", "api-source-proof"),
			prefixed("counters", "delivered", "handover", "open")...,
		),
		AggregateDeps: map[string][]string{
			"counters.series": prefixed("counters", "sent", "delivered", "handover", "completed", "nak", "refused", "expired",
				"deadletter", "gap", "minute-stored", "minute-delivered", "minute-refused", "minute-again", "minute-deadletter",
				"owed-age", "awaiting", "refusal-causes", "missing-consumer", "restart", "lifecycle", "open", "api-source-proof"),
		},
	},
	{
		Check: "h-v-recipients",
		Side:  SideB,
		Clauses: clauseIDs(SideB, "recipients", "scripted", "maximum", "families", "webhook", "outbox", "other", "eligibility",
			"completion", "committed-uncounted", "record-loss", "full-erasure", "baseline-clock", "api-source-proof"),
	},
	{
		Check:   "h-v-api-accounting",
		Side:    SideB,
		Clauses: clauseIDs(SideB, "api-accounting", "head", "cases", "native-exact", "completeness", "controls", "artifacts"),
	},
	{
		Check: "h-v-traffic",
		Side:  SideB,
		Clauses: clauseIDs(SideB, "traffic", "served", "logical", "records", "retries", "role-caller-log", "versions", "hooks",
			"actions", "sizes", "cardinality", "registrations", "resume", "role-sends", "live-sessions", "session-starts",
			"session-ends", "roles", "relay-replies", "webhooks", "check-observations", "api-coherent", "api-cumulative",
			"api-interval", "api-attribution", "operation-outcomes", "api-source-proof", "next-excluded", "binding-gauges",
			"binding-freshness", "series"),
		// The API clause dependency graph: an interval needs a coherent cut; a cumulative count
		// needs a coherent cut and its attribution; the series aggregate needs every API leaf and
		// the native operation and source-proof leaves.
		AggregateDeps: map[string][]string{
			"traffic.api-interval":   {"traffic.api-coherent"},
			"traffic.api-cumulative": {"traffic.api-coherent", "traffic.api-attribution"},
			"traffic.series": prefixed("traffic", "api-coherent", "api-cumulative", "api-interval", "api-attribution",
				"operation-outcomes", "api-source-proof"),
		},
	},
	{
		Check: "h-v-probe",
		Side:  SideB,
		Clauses: withBaselineNotAvailable(
			clauseIDs(SideB, "probe", "intervals", "delivery-each-15s", "late-no-alert", "role-stop-alert", "both-stop-alert",
				"send-stop-alert", "process-stop-alert", "normal-no-alert", "last-send", "oldest", "overdue", "histogram", "series",
				"receipts", "handover", "open", "moves", "api-source-proof"),
			prefixed("probe", "receipts", "handover", "open", "moves")...,
		),
		AggregateDeps: map[string][]string{
			"probe.series": prefixed("probe", "last-send", "oldest", "overdue", "histogram", "receipts", "handover", "open",
				"moves", "api-source-proof"),
		},
	},
	{
		Check:   "h-v-production",
		Side:    SideA,
		Clauses: clauseIDs(SideA, "production", "merge-build", "cluster", "durable-results", "counts", "profile"),
	},
}

// checkOfClause is the check of the manifest that holds clause id, if any.
func checkOfClause(id string) (string, bool) {
	for _, m := range checkManifests {
		if _, ok := m.Clause(id); ok {
			return m.Check, true
		}
	}
	return "", false
}
