package reviewed

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

var listenerProcesses = []string{IdentityListener, IdentityWebhookListener, IdentityDispatchListener}

func TestEachReviewedFileDecodesStrictly(t *testing.T) {
	embedded, err := fs.Glob(files, "*.json")
	if err != nil {
		t.Fatal(err)
	}
	var decoded []string
	for _, file := range fileDecoders {
		decoded = append(decoded, file.name)
	}
	slices.Sort(embedded)
	slices.Sort(decoded)
	if !slices.Equal(embedded, decoded) {
		t.Fatalf("the embedded files are %q, and the decoders read %q", embedded, decoded)
	}
	for _, file := range fileDecoders {
		t.Run(file.name, func(t *testing.T) {
			raw, err := files.ReadFile(file.name)
			if err != nil {
				t.Fatal(err)
			}
			if err := file.decode(raw, &reviewedData{}); err != nil {
				t.Fatalf("the reviewed file does not decode: %v", err)
			}
			mutants := fieldMutants(t, raw)
			if len(mutants) == 0 {
				t.Fatal("the file's first row holds no field to mutate")
			}
			for _, mutant := range mutants {
				if err := file.decode(mutant.raw, &reviewedData{}); err == nil {
					t.Errorf("%s: decoded", mutant.name)
				}
			}
		})
	}
	t.Run("supported-operation-steps", func(t *testing.T) {
		var data reviewedData
		raw := []byte(`[
			{"kind": "topology", "operation": "request", "subject": "$JS.API.CONSUMER.CREATE.S.c", "crosses": true, "steps": ["first-hold"]},
			{"kind": "jsread", "operation": "request", "subject": "$JS.API.INFO", "crosses": true}
		]`)
		if err := decodeSupportedOperations(raw, &data); err != nil {
			t.Fatalf("rows with and without steps do not decode: %v", err)
		}
		stepped, everywhere := data.operations[0], data.operations[1]
		if !stepped.AppliesTo("first-hold") || stepped.AppliesTo("containment") {
			t.Errorf("a row whose steps are [first-hold] applies at first-hold %v and at containment %v", stepped.AppliesTo("first-hold"), stepped.AppliesTo("containment"))
		}
		if !everywhere.AppliesTo("first-hold") || !everywhere.AppliesTo("containment") {
			t.Error("a row with no steps does not apply at every step")
		}
		for name, steps := range map[string]string{
			"an unknown step":   `["no-such-step"]`,
			"no step":           `[]`,
			"a step twice":      `["first-hold", "first-hold"]`,
			"null":              `null`,
			"a step not a list": `"first-hold"`,
		} {
			row := `[{"kind": "topology", "operation": "request", "subject": "$JS.API.INFO", "crosses": true, "steps": ` + steps + `}]`
			if err := decodeSupportedOperations([]byte(row), &reviewedData{}); err == nil {
				t.Errorf("a row whose steps are %s decoded", name)
			}
		}
		found := false
		for _, operation := range SupportedOperations() {
			if operation.Kind != natsgrant.KindTopology || operation.Subject != "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci" {
				continue
			}
			found = true
			if !operation.AppliesTo("first-hold") || operation.AppliesTo("containment") {
				t.Errorf("topology's CI durable create applies at first-hold %v and at containment %v; want the first hold alone",
					operation.AppliesTo("first-hold"), operation.AppliesTo("containment"))
			}
		}
		if !found {
			t.Error("no supported operation is topology's CI durable create")
		}
	})
}

type mutant struct {
	name string
	raw  []byte
}

func fieldMutants(t *testing.T, raw []byte) []mutant {
	t.Helper()
	var paths [][]string
	var walk func(object map[string]any, path []string)
	walk = func(object map[string]any, path []string) {
		paths = append(paths, path)
		for key, value := range object {
			if inner, ok := value.(map[string]any); ok {
				walk(inner, append(slices.Clone(path), key))
			}
		}
	}
	walk(firstRow(t, decodeAny(t, raw)), nil)

	var mutants []mutant
	for _, path := range paths {
		document := decodeAny(t, raw)
		objectAt(t, document, path)["unreviewed"] = true
		mutants = append(mutants, mutant{name: fmt.Sprintf("an unknown field in %q", path), raw: encodeAny(t, document)})
		for key := range objectAt(t, decodeAny(t, raw), path) {
			document := decodeAny(t, raw)
			delete(objectAt(t, document, path), key)
			mutants = append(mutants, mutant{name: fmt.Sprintf("%q missing from %q", key, path), raw: encodeAny(t, document)})
		}
	}
	return mutants
}

func decodeAny(t *testing.T, raw []byte) any {
	t.Helper()
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	return document
}

func encodeAny(t *testing.T, document any) []byte {
	t.Helper()
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func firstRow(t *testing.T, document any) map[string]any {
	t.Helper()
	switch value := document.(type) {
	case map[string]any:
		return value
	case []any:
		if len(value) > 0 {
			if row, ok := value[0].(map[string]any); ok {
				return row
			}
		}
	}
	t.Fatalf("the file is neither one object nor a list of objects: %v", document)
	return nil
}

func objectAt(t *testing.T, document any, path []string) map[string]any {
	t.Helper()
	object := firstRow(t, document)
	for _, key := range path {
		object = object[key].(map[string]any)
	}
	return object
}

func TestTheWakeRowsNameEachWriter(t *testing.T) {
	for _, pattern := range []string{"notifications.legion.wake", "notifications.legion.*.wake", "private.*.notifications.legion.wake"} {
		family, ok := familyOf(Families(), pattern)
		if !ok {
			t.Fatalf("no family row for %s", pattern)
		}
		if err := namesEachWakeWriter(family); err != nil {
			t.Error(err)
		}
		withoutRole := family
		withoutRole.Writers = slices.DeleteFunc(slices.Clone(family.Writers), func(writer string) bool { return writer == IdentityRoleStorage })
		if namesEachWakeWriter(withoutRole) == nil {
			t.Error("a wake row without role storage passed")
		}
	}
	listenersAlone := Family{Pattern: "notifications.legion.*.wake", Writers: listenerProcesses}
	if namesEachWakeWriter(listenersAlone) == nil {
		t.Error("a wake row naming the listener processes alone passed")
	}
}

func namesEachWakeWriter(family Family) error {
	want := append(slices.Clone(listenerProcesses), IdentityFanout, IdentityRoleStorage)
	if !sameSet(family.Writers, want) {
		return fmt.Errorf("the row %s names the writers %q, not %q", family.Pattern, family.Writers, want)
	}
	return nil
}

func TestNoFamilyRowHidesAnotherWithOtherWriters(t *testing.T) {
	families := Families()
	if hiding := rowsHidingOthers(families); len(hiding) > 0 {
		t.Errorf("these rows name other writers than the rows they cover: %q", hiding)
	}
	keptWhole := append(Families(), Family{Pattern: "notifications.envoy.kept.>", Writers: listenerProcesses, Class: ClassMayJoin})
	if hiding := rowsHidingOthers(keptWhole); !slices.Contains(hiding, "notifications.envoy.kept.>") {
		t.Errorf("one notifications.envoy.kept.> row with one writer set passed; the rows refused are %q", hiding)
	}
}

func rowsHidingOthers(families []Family) []string {
	var hiding []string
	for _, row := range families {
		covered := false
		var want []string
		for _, other := range families {
			if other.Pattern == row.Pattern || !bus.SubjectContains(row.Pattern, other.Pattern) {
				continue
			}
			if slices.ContainsFunc(row.Except, func(except string) bool { return bus.SubjectContains(except, other.Pattern) }) {
				continue
			}
			covered = true
			for _, writer := range other.Writers {
				if !slices.Contains(want, writer) {
					want = append(want, writer)
				}
			}
		}
		if covered && !sameSet(row.Writers, want) {
			hiding = append(hiding, row.Pattern)
		}
	}
	return hiding
}

func TestEachMailboxRowExcludesItsBarriers(t *testing.T) {
	const all, role = "notifications.envoy.mailbox.>", "notifications.envoy.mailbox.role.>"
	const barrier, roleBarrier = "notifications.envoy.mailbox.hold.barrier", "notifications.envoy.mailbox.role.hold.barrier"
	for _, row := range [][2]string{{all, barrier}, {all, roleBarrier}, {role, roleBarrier}} {
		if err := rowExcludesBarrier(Families(), row[0], row[1]); err != nil {
			t.Error(err)
		}
	}
	withOperator := Families()
	for index, family := range withOperator {
		if family.Pattern == all {
			withOperator[index].Writers = append(family.Writers, IdentityHeldOperator)
			withOperator[index].Except = nil
		}
	}
	if rowExcludesBarrier(withOperator, all, barrier) == nil {
		t.Error("a notifications.envoy.mailbox.> row naming the held operator, with no exception, passed")
	}
}

func rowExcludesBarrier(families []Family, pattern, barrierPattern string) error {
	mailbox, ok := familyOf(families, pattern)
	if !ok {
		return fmt.Errorf("no row for %s", pattern)
	}
	barrier, ok := familyOf(families, barrierPattern)
	if !ok {
		return fmt.Errorf("no row for %s", barrierPattern)
	}
	if !slices.Equal(barrier.Writers, []string{IdentityHeldOperator}) {
		return fmt.Errorf("the writers of %s are %q, not the held operator alone", barrierPattern, barrier.Writers)
	}
	if !slices.Contains(mailbox.Except, barrier.Pattern) {
		return fmt.Errorf("the exceptions %q of %s leave out %s", mailbox.Except, pattern, barrier.Pattern)
	}
	if slices.Contains(mailbox.Writers, IdentityHeldOperator) {
		return fmt.Errorf("the row %s names the held operator among its writers %q", pattern, mailbox.Writers)
	}
	return nil
}

// Catch-up's records have their rows, written here as literals: the pair in the notification
// stream, and the control pair with their lane in the control store, each a never-joining family
// whose one writer is catch-up's storage identity, writing from CATCHUP_STORE at each step, and
// captured in the account that holds its stream; and the route-exclusion rows cover each of the four
// records, holding the control lane itself, so no record of the lane is left to a literal row.
func TestCatchupsRecordsHaveTheirRows(t *testing.T) {
	const lane = "notifications.envoy.control.catchup.>"
	captured := map[string]map[string]string{
		"notifications.envoy.catchup.visibility":         {"first-hold": "JETSTREAM", "containment": "JETSTREAM"},
		"notifications.envoy.catchup.witness":            {"first-hold": "JETSTREAM", "containment": "JETSTREAM"},
		"notifications.envoy.control.catchup.>":          {"first-hold": "JETSTREAM", "containment": "STORE"},
		"notifications.envoy.control.catchup.visibility": {"first-hold": "JETSTREAM", "containment": "STORE"},
		"notifications.envoy.control.catchup.witness":    {"first-hold": "JETSTREAM", "containment": "STORE"},
	}
	for pattern, accounts := range captured {
		family, ok := familyOf(Families(), pattern)
		if !ok {
			t.Errorf("no family row for %s", pattern)
			continue
		}
		if family.Class != ClassNeverJoins {
			t.Errorf("the row %s has the class %q, not %q", pattern, family.Class, ClassNeverJoins)
		}
		if !slices.Equal(family.Writers, []string{IdentityCatchupStore}) {
			t.Errorf("the row %s names the writers %q, not %s alone", pattern, family.Writers, IdentityCatchupStore)
		}
		for _, step := range steps {
			if !slices.Equal(family.WriterAccounts[step], []string{"CATCHUP_STORE"}) {
				t.Errorf("the row %s puts its writers in %q at %s, not CATCHUP_STORE alone", pattern, family.WriterAccounts[step], step)
			}
			if family.CaptureAccount[step] != accounts[step] {
				t.Errorf("the row %s is captured in %q at %s, not %s", pattern, family.CaptureAccount[step], step, accounts[step])
			}
		}
	}
	exclusions := RouteExclusions()
	for pattern := range captured {
		if pattern == lane {
			continue
		}
		if !slices.ContainsFunc(exclusions, func(row string) bool { return bus.SubjectContains(row, pattern) }) {
			t.Errorf("no route-exclusion row covers %s among %q", pattern, exclusions)
		}
	}
	if !slices.Contains(exclusions, lane) {
		t.Errorf("the route-exclusion rows %q do not hold the lane %s", exclusions, lane)
	}
}

// The denies (natsgrant.ProtectedFamilies) and this table each hold a list of writers, written apart.
// Each row that differs, or that one of the two lacks, is named here, but for a store's hold barrier,
// which only the denies name. The listener beside Dispatch signs in with a grant of its own or with
// Dispatch's, so the denies name both where this table names that listener.
func TestBothTablesNameTheSameWriters(t *testing.T) {
	wanted := map[string]string{
		"$KV.envoy_fanout.>":                 "the operator writes the note of a turn of the lead outside a hold too, which this table names with that right's crossing",
		"notifications.envoy.kept.for.>":     "the deny covers the cursors too, which role-move writes",
		"notifications.envoy.mailbox.>":      "the deny covers the barrier too, which the held operator writes",
		"notifications.envoy.mailbox.role.>": "the deny covers the barriers too, which the held operator writes",
	}
	wantReviewedAlone := []string{
		"$O.envoy_intake_bodies.>", "envoy.intake.deliveries.>", "envoy.intake.deliveries.fence",
		"notifications.envoy.control.catchup.visibility", "notifications.envoy.control.catchup.witness",
	}
	wantReleasedAlone := []string{
		"$KV.envoy_fanout.behind", "$KV.envoy_fanout.checkpoint", "$KV.envoy_fanout.loss", "$KV.envoy_fanout.mail", "$KV.envoy_fanout.newest", "$KV.envoy_fanout.owner", "$KV.envoy_fanout.place", "$KV.envoy_fanout.projects", "$KV.envoy_fanout.readiness",
		"$KV.envoy_presence._listeners", "$KV.envoy_presence._read_service", "$KV.envoy_role_leases.cutoff", "$KV.envoy_roles.cutoff", "$KV.envoy_waiting_items",
		"envoy.controller-feed.intake-answers", "envoy.controller-feed.intake.*", "envoy.controller-feed.receipt",
		"envoy.dispatch.controller-delivery", "envoy.dispatch.controller-delivery-reply", "envoy.dispatch.controller-projection",
		"envoy.dispatch.edge-controller-claim-reply", "envoy.dispatch.edge-controller-claim.*", "envoy.dispatch.marked-expiry.v1",
		"notifications.envoy.control", "notifications.envoy.control.fanout", "notifications.envoy.kept.cutoff",
		"notifications.envoy.kept.fence", "notifications.envoy.kept.for.*.role", "notifications.envoy.mailbox.role.*.*",
		"notifications.envoy.mailbox.role.*.cutoff", "notifications.envoy.mailbox.role.*.hold.barrier",
		"notifications.envoy.mark.*", "notifications.envoy.mark.owner", "notifications.envoy.ownerwake",
		"private.*.notifications.legion.*.wake",
	}
	captures := map[string]string{"notifications.envoy.fanout.>": "notifications.envoy.fanout.owner.>"}
	identities := map[string]string{
		"Listener": IdentityListener, "ListenerHost": IdentityListener,
		"WebhookListener": IdentityWebhookListener, "WebhookListenerHost": IdentityWebhookListener,
		"DispatchListener": IdentityDispatchListener,
		"Edge":             IdentityEdgeListener, "Daemon": IdentityDaemon, "WithinProjects(Daemon)": IdentityDaemon,
		"Operator(held)": IdentityHeldOperator, "OperatorHeldIn": IdentityHeldOperator, "Operator(prepare)": "operator", "Operator(released)": "operator", "Topology": IdentityTopology,
		"ControllerCutoverOperator": natsgrant.KindCutoverOperator,
	}
	dispatch := map[string][]string{IdentityDispatchListener: {IdentityDispatchListener, "Dispatch"}, IdentityDispatchOutbox: {"Dispatch"}}
	stem := func(pattern string) string { return strings.TrimSuffix(strings.TrimSuffix(pattern, ".>"), ".*") }
	released := map[string][]string{}
	for _, family := range natsgrant.ProtectedFamilies() {
		if strings.HasPrefix(family.Capture, "$KV.") && strings.HasSuffix(stem(family.Capture), ".hold.barrier") {
			continue
		}
		var writers []string
		for _, writer := range family.Writers {
			kind, service := strings.CutPrefix(writer, "kind:")
			switch {
			case strings.HasPrefix(writer, "static:"):
				continue
			case service || writer == "Dispatch":
				writers = append(writers, kind)
			default:
				identity, known := identities[writer]
				if !known {
					t.Fatalf("%s names the writer %s, which this test maps to no identity", family.Capture, writer)
				}
				writers = append(writers, identity)
			}
		}
		slices.Sort(writers)
		released[stem(family.Capture)] = slices.Compact(writers)
	}
	var alone []string
	for _, family := range Families() {
		var writers []string
		for _, writer := range family.Writers {
			if builders, ok := dispatch[writer]; ok {
				writers = append(writers, builders...)
				continue
			}
			writers = append(writers, writer)
		}
		slices.Sort(writers)
		writers = slices.Compact(writers)
		capture := cmp.Or(captures[family.Pattern], family.Pattern)
		denied, both := released[stem(capture)]
		if !both {
			alone = append(alone, family.Pattern)
			continue
		}
		if _, named := wanted[family.Pattern]; named == slices.Equal(writers, denied) {
			t.Errorf("%s has the writers %q here and %q in natsgrant, and this test names it as a difference: %t", family.Pattern, writers, denied, named)
		}
		delete(released, stem(capture))
	}
	slices.Sort(alone)
	if !slices.Equal(alone, wantReviewedAlone) {
		t.Errorf("this table alone holds %q, not %q", alone, wantReviewedAlone)
	}
	if left := slices.Sorted(maps.Keys(released)); !slices.Equal(left, wantReleasedAlone) {
		t.Errorf("natsgrant alone holds %q, not %q", left, wantReleasedAlone)
	}
}

func TestThePublisherCoverageRowsNameTheStatedWriters(t *testing.T) {
	for pattern, writers := range map[string][]string{
		"notifications.envoy.kept.role.>":                      {"listener", "webhook-listener", "dispatch-listener", "dispatch-outbox", "role-move"},
		"notifications.envoy.kept.cursor.>":                    {"listener", "webhook-listener", "dispatch-listener", "role-move"},
		"notifications.envoy.kept.delivery-permit.>":           {"listener", "webhook-listener", "dispatch-listener", "dispatch-outbox"},
		"notifications.envoy.kept.delivery-duplicate.>":        {"listener", "webhook-listener", "dispatch-listener", "dispatch-outbox"},
		"notifications.envoy.kept.for.>":                       {"listener", "webhook-listener", "dispatch-listener"},
		"notifications.envoy.kept.for.*.cursor.>":              {"listener", "webhook-listener", "dispatch-listener", "role-move"},
		"notifications.envoy.takeover.>":                       {"listener", "webhook-listener", "dispatch-listener"},
		"notifications.envoy.resume.>":                         {"listener", "webhook-listener", "edge-listener"},
		"notifications.envoy.exceptions.notifications.agent.>": {"listener", "webhook-listener", "dispatch-listener", "edge-listener"},
		"notifications.envoy.exceptions.notifications.team.>":  {"listener", "webhook-listener", "dispatch-listener"},
		"notifications.envoy.kept.expired.>":                   {"listener", "webhook-listener", "dispatch-listener", "role-storage", "role-move"},
		"notifications.envoy.exceptions.notifications.role.>":  {"listener", "webhook-listener", "dispatch-listener", "edge-listener"},
		"notifications.envoy.deliver.>":                        {"listener", "webhook-listener", "dispatch-listener", "edge-listener"},
		"notifications.envoy.relayreply.>":                     {"edge-listener"},
		"notifications.legion.wake":                            {"listener", "webhook-listener", "dispatch-listener", "fanout", "role-storage"},
		"notifications.legion.*.wake":                          {"listener", "webhook-listener", "dispatch-listener", "fanout", "role-storage"},
		"notifications.envoy.kept.session.>":                   {},
		"notifications.envoy.kept.daemon.>":                    {"role-storage", "role-move"},
		"notifications.envoy.kept.unseen":                      {"dispatch-outbox"},
		"notifications.envoy.github_rate.>":                    {"daemon", "dispatch-outbox"},
		"notifications.envoy.notice.>":                         {"listener", "webhook-listener", "dispatch-listener", "catchup-store", "role-storage", "role-move"},
		"notifications.envoy.list.>":                           {"catchup-store"},
		"notifications.envoy.brokerwake.>":                     {"broker-wake"},
		"notifications.envoy.refused_message_end.>":            {"listener", "webhook-listener", "edge-listener"},
		"notifications.envoy.mailbox.session.>":                {"fanout"},
		"notifications.envoy.mailbox.role.>":                   {"role-storage", "role-move"},
		"$KV.envoy_presence.>":                                 {"listener", "webhook-listener", "edge-listener", "catchup-store", "held-operator"},
		"$KV.envoy_session_records.>":                          {"catchup-store", "held-operator"},
		"$KV.envoy_fanout.>":                                   {"fanout", "held-operator"},
		"$KV.envoy_fanout_liveness.>":                          {"fanout", "held-operator"},
		"$KV.envoy_role_leases.>":                              {"role-storage", "role-move", "held-operator"},
		"$KV.envoy_role_succession.>":                          {"role-storage", "role-move", "held-operator"},
		"$KV.envoy_role_outcomes.>":                            {"role-storage", "role-move", "held-operator"},
		"$KV.envoy_role_groups.>":                              {"role-storage", "role-move", "topology", "held-operator"},
		"$KV.envoy_role_groups_copy.>":                         {"role-storage", "role-move", "topology", "held-operator"},
		"$KV.envoy_role_groups.proof.pod_logins":               {"role-move", "held-operator"},
		"$KV.envoy_transfers.>":                                {"session-move", "held-operator"},
		"$KV.envoy_private_projects.>":                         {"dispatch-outbox", "held-operator"},
		"$KV.envoy_privacy_answer.>":                           {"dispatch-outbox", "topology", "held-operator"},
	} {
		family, ok := familyOf(Families(), pattern)
		if !ok {
			t.Errorf("no family row for %s", pattern)
			continue
		}
		if !sameSet(family.Writers, writers) {
			t.Errorf("the row %s names the writers %q, not %q", pattern, family.Writers, writers)
		}
	}
}

// A second copy of residual-exceptions.json, so that an added or widened exception fails here
// unless it is made twice.
func TestTheResidualExceptionsAreTheStatedOnes(t *testing.T) {
	want := []ResidualException{
		{Identity: "held-operator", Phase: "held", Route: "any", EndsAt: ""},
		{Identity: "jsapi-requester", Phase: "", Route: "reply", EndsAt: "first-hold"},
		{Identity: "stream-creator", Phase: "", Route: "republish", EndsAt: "stream-configuration-cut"},
		{Identity: "consumer-creator", Phase: "", Route: "deliver", EndsAt: "containment"},
	}
	got := ResidualExceptions()
	if len(got) != len(want) || slices.ContainsFunc(want, func(e ResidualException) bool { return !slices.Contains(got, e) }) {
		t.Errorf("the residual exceptions are %+v, not %+v", got, want)
	}
}

func TestTheReviewedKindsAreNatsgrantKinds(t *testing.T) {
	kinds := []string{
		natsgrant.KindDispatch, natsgrant.KindDispatchListener, natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindDaemon,
		natsgrant.KindMeasure, natsgrant.KindJSRead, natsgrant.KindProofFrontier, natsgrant.KindStepDown,
		natsgrant.KindOSSVFind, natsgrant.KindOSSVFindConsumers, natsgrant.KindTopology, natsgrant.KindEdgeListener,
		natsgrant.KindOperator, natsgrant.KindProbe, natsgrant.KindConsumerAge, natsgrant.KindConsumerDrill, natsgrant.KindCutoverOperator,
		natsgrant.KindCaptureRead, natsgrant.KindRoleService, natsgrant.KindRoleStorage, natsgrant.KindClickHouse, natsgrant.KindFanout, natsgrant.KindFanoutAnswer, natsgrant.KindCatchupStore,
		natsgrant.KindCatchupAnswer, natsgrant.KindCatchupCensus, natsgrant.KindIntakeReceiver,
		natsgrant.KindBrokerWake,
		natsgrant.KindAuditRead, natsgrant.KindAuditDrill, natsgrant.KindAuditDrillControl, natsgrant.KindSessionMove, natsgrant.KindConnectionCut, natsgrant.KindSessionWatch,
	}
	placeable := append(slices.Clone(kinds), "session", "static")
	for _, step := range steps {
		var placed []string
		for _, placement := range Placements(step) {
			placed = append(placed, placement.Kind)
		}
		if unknown := outside(placed, placeable); len(unknown) > 0 {
			t.Errorf("%s places the kinds %q, which natsgrant does not name", step, unknown)
		}
		if missing := outside(placeable, placed); len(missing) > 0 {
			t.Errorf("%s places no %q", step, missing)
		}
	}
	var operated []string
	for _, operation := range SupportedOperations() {
		operated = append(operated, operation.Kind)
	}
	if unknown := outside(operated, append(slices.Clone(kinds), "session")); len(unknown) > 0 {
		t.Errorf("the supported operations name the kinds %q, which natsgrant does not name", unknown)
	}
	if unknown := outside([]string{"lsitener"}, placeable); !slices.Equal(unknown, []string{"lsitener"}) {
		t.Errorf("a misspelt kind was taken: %q", unknown)
	}
}

func TestNoReviewedEdgeGrantReadsAnotherListenersSessionAccessAnswer(t *testing.T) {
	judged := 0
	for _, step := range steps {
		for occupant, grant := range CutWriters(step) {
			if occupant.Kind != natsgrant.KindEdgeListener {
				continue
			}
			judged++
			for _, answer := range []string{"_INBOX_envoy._session_access.x", "_INBOX_envoy._session_access_edge.other.x"} {
				if slices.ContainsFunc(grant.Subscribe, func(entry string) bool { return bus.SubjectContains(entry, answer) }) {
					t.Errorf("%s's %+v subscribes %q, which holds %s", step, occupant, grant.Subscribe, answer)
				}
			}
		}
	}
	if judged == 0 {
		t.Fatal("no step reviews a grant of an edge listener, so the test judged nothing")
	}
}

func outside(values, known []string) []string {
	var out []string
	for _, value := range values {
		if !slices.Contains(known, value) && !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	return out
}

func familyOf(families []Family, pattern string) (Family, bool) {
	for _, family := range families {
		if family.Pattern == pattern {
			return family, true
		}
	}
	return Family{}, false
}

func sameSet(a, b []string) bool {
	return len(outside(a, b)) == 0 && len(outside(b, a)) == 0
}
