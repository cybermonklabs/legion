package envoyload

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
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

// The case variants of the split checks h-v-counters and h-v-traffic: each is a run file of its
// own, the repair or gauge case whose record alone can pass the clauses that name it, so a normal
// run of its check leaves those clauses out.
const (
	VariantRepairWindow       = "repair_window"
	VariantGaugeTwoProcess    = "gauge_two_process"
	VariantGaugeBindingExpiry = "gauge_binding_expiry"
)

type variantKind int

const (
	caseVariant variantKind = iota + 1
	additionVariant
)

var variantKinds = map[string]variantKind{
	VariantInvalidBuild:       caseVariant,
	VariantUnrelayedPlant:     additionVariant,
	VariantRepairWindow:       caseVariant,
	VariantGaugeTwoProcess:    caseVariant,
	VariantGaugeBindingExpiry: caseVariant,
}

func init() {
	if err := checkVariantKinds(checkManifests, variantKinds); err != nil {
		panic("envoyload: the variant table and the clause manifest disagree: " + err.Error())
	}
}

func checkVariantKinds(manifests []CheckManifest, kinds map[string]variantKind) error {
	var errs []error
	named := map[string]bool{}
	for _, m := range manifests {
		for _, c := range m.Clauses {
			for _, variant := range c.Only {
				named[variant] = true
				if _, ok := kinds[variant]; !ok {
					errs = append(errs, fmt.Errorf("clause %s of check %s names the variant %q, which the variant table lacks", c.ID, m.Check, variant))
				}
			}
		}
	}
	for _, variant := range slices.Sorted(maps.Keys(kinds)) {
		switch kind := kinds[variant]; {
		case variant == VariantNormal || variant == VariantPreCounterBaseline:
			errs = append(errs, fmt.Errorf("the variant table holds %q, which every check has with its own rule", variant))
		case kind != caseVariant && kind != additionVariant:
			errs = append(errs, fmt.Errorf("the variant table gives %q no kind, neither case nor addition", variant))
		case !named[variant]:
			errs = append(errs, fmt.Errorf("the variant table holds %q, which no clause names", variant))
		}
	}
	return errors.Join(errs...)
}

// ManifestClause is one clause of a check. Shared says that the registry itself judges it
// (refusalsVerdict), whichever side holds the check's other clauses.
type ManifestClause struct {
	Shared               bool
	ID                   string
	Side                 string
	Only                 []string
	BaselineNotAvailable bool
}

// CheckManifest is one check of the Verification document: every clause of the complete check,
// listed before any judge registers, and the aggregate clauses' dependencies.
type CheckManifest struct {
	Check         string
	Side          string
	Clauses       []ManifestClause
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

func (m CheckManifest) hasVariant(variant string) bool {
	if variant == VariantNormal || variant == VariantPreCounterBaseline {
		return true
	}
	return slices.ContainsFunc(m.Clauses, func(c ManifestClause) bool { return slices.Contains(c.Only, variant) })
}

// RequiredClauses is every clause id a run of variant must give a verdict, in the manifest's
// order. Normal and pre_counter_baseline runs require every clause with no Only; a case variant
// of variantKinds requires only the clauses that name it (invalid_build: job.invalid-build), and
// an addition variant the clauses with no Only and its own (unrelayed_plant). A variant the check
// does not have is refused.
func (m CheckManifest) RequiredClauses(variant string) ([]string, error) {
	variant = cmp.Or(variant, VariantNormal)
	if !m.hasVariant(variant) {
		return nil, fmt.Errorf("check %s has no variant %q", m.Check, variant)
	}
	withNormal := variantKinds[variant] != caseVariant
	var ids []string
	for _, c := range m.Clauses {
		if len(c.Only) == 0 && withNormal || slices.Contains(c.Only, variant) {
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

func clauseIDs(side, prefix string, names ...string) []ManifestClause {
	out := make([]ManifestClause, 0, len(names))
	for _, name := range names {
		out = append(out, ManifestClause{ID: prefix + "." + name, Side: side})
	}
	return out
}

func sideAEventClauses() []ManifestClause {
	return append(clauseIDs(SideA, "events", "counts", "timings", "consumer-reads", "stream-bytes", "kv-rate", "resources",
		"no-loss", "drop", "count-at-send", "drive-faults"), refusals(SideA, "events"))
}

// refusals is the clause that the system refused nothing a run asked of it, but what an event
// explains. Every check that sends load has it but the two of the stepped schedule, whose load
// goes on past what the system can serve: a run ends on no refusal, so the check has to say it.
func refusals(side, prefix string) ManifestClause {
	return ManifestClause{ID: prefix + ".refusals", Side: side, Shared: true}
}

func withBaselineNotAvailable(clauses []ManifestClause, ids ...string) []ManifestClause {
	for i := range clauses {
		if slices.Contains(ids, clauses[i].ID) {
			clauses[i].BaselineNotAvailable = true
		}
	}
	return clauses
}

func prefixed(prefix string, names ...string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, prefix+"."+name)
	}
	return out
}

var checkManifests = []CheckManifest{
	{
		Check: "h-v-job",
		Side:  SideA,
		Clauses: append(
			clauseIDs(SideA, "job", "cluster", "replicas", "harness-identity", "target-identity", "not-served", "durable-results", "profile", "chart-once"),
			refusals(SideA, "job"),
			ManifestClause{ID: "job.invalid-build", Side: SideA, Only: []string{VariantInvalidBuild}},
		),
	},
	{
		Check: "h-v-profiles",
		Side:  SideA,
		Clauses: append(clauseIDs(SideA, "profiles", "axes", "burst", "question-map", "compare", "ten-times",
			"recipient-distribution", "topic-distribution", "stress-fanout", "stress-topics", "independent-offer"), refusals(SideA, "profiles")),
	},
	{
		Check:   "h-v-event-faults",
		Side:    SideA,
		Clauses: sideAEventClauses(),
	},
	{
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
		Clauses: append(clauseIDs(SideA, "replay", "corpus", "answers", "rate", "public-input", "signature"), refusals(SideA, "replay")),
	},
	{
		Check: "h-v-drive-events",
		Side:  SideA,
		Clauses: append(clauseIDs(SideA, "drives", "registration", "first-delivery", "role-kill", "handback", "refused-role",
			"revoked-role", "failed-requests", "resends", "replay-inflight", "bad-envelope", "unreadable-role", "event-exists"), refusals(SideA, "drives")),
	},
	{
		Check: "h-v-counters",
		Side:  SideB,
		Clauses: withBaselineNotAvailable(
			slices.Concat(
				clauseIDs(SideB, "counters", "no-move", "sent", "delivered", "handover", "completed", "nak", "refused", "expired",
					"deadletter", "gap", "minute-stored", "minute-delivered", "minute-refused", "minute-again", "minute-deadletter",
					"owed-age", "awaiting", "refusal-causes", "missing-consumer", "restart", "lifecycle", "forget-case", "open",
					"alert-refusal", "alert-missing", "alert-restart", "series", "lost-window"),
				[]ManifestClause{{ID: "counters.repair-window", Side: SideB, Only: []string{VariantRepairWindow}}},
				clauseIDs(SideB, "counters", "api-source-proof"),
				[]ManifestClause{refusals(SideB, "counters")},
			),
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
		Clauses: append(clauseIDs(SideB, "recipients", "scripted", "maximum", "families", "webhook", "outbox", "other", "completion",
			"api-source-proof"), refusals(SideB, "recipients")),
	},
	{
		Check:   "h-v-api-accounting",
		Side:    SideB,
		Clauses: clauseIDs(SideB, "api-accounting", "head", "cases", "native-exact", "completeness", "controls", "artifacts"),
	},
	{
		Check: "h-v-traffic",
		Side:  SideB,
		Clauses: slices.Concat(
			clauseIDs(SideB, "traffic", "served", "logical", "records", "retries", "role-caller-log", "versions", "hooks",
				"actions", "sizes", "cardinality", "registrations", "resume", "role-sends", "live-sessions", "session-starts",
				"session-ends", "roles", "relay-replies", "webhooks", "check-observations", "api-coherent", "api-cumulative",
				"api-interval", "api-attribution", "operation-outcomes", "api-source-proof", "next-excluded"),
			[]ManifestClause{
				{ID: "traffic.binding-gauges", Side: SideB, Only: []string{VariantGaugeTwoProcess}},
				{ID: "traffic.binding-freshness", Side: SideB, Only: []string{VariantGaugeBindingExpiry}},
			},
			clauseIDs(SideB, "traffic", "series"),
			[]ManifestClause{refusals(SideB, "traffic")},
		),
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
			append(clauseIDs(SideB, "probe", "intervals", "delivery-each-15s", "late-no-alert", "role-stop-alert", "both-stop-alert",
				"send-stop-alert", "process-stop-alert", "normal-no-alert", "last-send", "oldest", "overdue", "histogram", "series",
				"receipts", "handover", "open", "moves", "api-source-proof"), refusals(SideB, "probe")),
			prefixed("probe", "receipts", "handover", "open", "moves")...,
		),
		AggregateDeps: map[string][]string{
			"probe.series": prefixed("probe", "last-send", "oldest", "overdue", "histogram", "receipts", "handover", "open",
				"moves", "api-source-proof"),
		},
	},
	{
		Check: "hb-v-production",
		Side:  SideB,
		Clauses: append(clauseIDs(SideB, "hb-production", "merge-build", "cluster", "probe-series", "rule-states", "no-unplanted-fire",
			"counters-complete", "counters-tolerance"), refusals(SideB, "hb-production")),
	},
	{
		Check:   "h-v-production",
		Side:    SideA,
		Clauses: append(clauseIDs(SideA, "production", "merge-build", "cluster", "durable-results", "counts", "profile"), refusals(SideA, "production")),
	},
}
