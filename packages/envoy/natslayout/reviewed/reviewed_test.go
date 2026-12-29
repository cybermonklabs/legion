package reviewed

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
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

func TestTheWakeRowsNameTheirWriters(t *testing.T) {
	for _, pattern := range []string{"notifications.legion.*.wake", "private.*.notifications.legion.*.wake"} {
		family, ok := familyOf(Families(), pattern)
		if !ok {
			t.Fatalf("no family row for %s", pattern)
		}
		if err := namesWakeWriters(family); err != nil {
			t.Error(err)
		}
		withoutRole := family
		withoutRole.Writers = slices.DeleteFunc(slices.Clone(family.Writers), func(writer string) bool { return writer == IdentityRoleStorage })
		if namesWakeWriters(withoutRole) == nil {
			t.Error("a wake row without role storage passed")
		}
	}
	listenersAlone := Family{
		Pattern:        "notifications.legion.*.wake",
		Writers:        listenerProcesses,
		WriterAccounts: map[string][]string{"first-hold": {"CLIENTS"}, "containment": {"CLIENTS"}},
	}
	if namesWakeWriters(listenersAlone) == nil {
		t.Error("a wake row naming the listener processes alone passed")
	}
}

func namesWakeWriters(family Family) error {
	want := append(slices.Clone(listenerProcesses), IdentityFanout, IdentityRoleStorage)
	if !sameSet(family.Writers, want) {
		return fmt.Errorf("the row %s names the writers %q, not %q", family.Pattern, family.Writers, want)
	}
	for _, step := range steps {
		if accounts := family.WriterAccounts[step]; !sameSet(accounts, []string{"CLIENTS", "FANOUT"}) {
			return fmt.Errorf("the row %s puts its writers in %q at %s, not CLIENTS and FANOUT", family.Pattern, accounts, step)
		}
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

func TestTheMailboxRowExcludesTheMailboxBarrier(t *testing.T) {
	if err := mailboxRowExcludesBarrier(Families()); err != nil {
		t.Fatal(err)
	}
	withOperator := Families()
	for index, family := range withOperator {
		if family.Pattern == "notifications.envoy.mailbox.>" {
			withOperator[index].Writers = append(family.Writers, IdentityHeldOperator)
			withOperator[index].Except = nil
		}
	}
	if mailboxRowExcludesBarrier(withOperator) == nil {
		t.Error("a notifications.envoy.mailbox.> row naming the held operator, with no exception, passed")
	}
}

func mailboxRowExcludesBarrier(families []Family) error {
	mailbox, ok := familyOf(families, "notifications.envoy.mailbox.>")
	if !ok {
		return fmt.Errorf("no row for notifications.envoy.mailbox.>")
	}
	barrier, ok := familyOf(families, "notifications.envoy.mailbox.hold.barrier")
	if !ok {
		return fmt.Errorf("no row for notifications.envoy.mailbox.hold.barrier")
	}
	if !slices.Equal(barrier.Writers, []string{IdentityHeldOperator}) {
		return fmt.Errorf("the mailbox barrier's writers are %q, not the held operator alone", barrier.Writers)
	}
	if !slices.Contains(mailbox.Except, barrier.Pattern) {
		return fmt.Errorf("the mailbox row's exceptions %q leave out %s", mailbox.Except, barrier.Pattern)
	}
	if slices.Contains(mailbox.Writers, IdentityHeldOperator) {
		return fmt.Errorf("the mailbox row names the held operator among its writers %q", mailbox.Writers)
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

func TestThePublisherCoverageRowsNameTheStatedWriters(t *testing.T) {
	for pattern, writers := range map[string][]string{
		"notifications.envoy.kept.role.>":                      {"listener", "webhook-listener", "dispatch-listener", "dispatch-outbox"},
		"notifications.envoy.kept.cursor.>":                    {"listener", "webhook-listener", "dispatch-listener", "role-move"},
		"notifications.envoy.kept.for.>":                       {"listener", "webhook-listener", "dispatch-listener"},
		"notifications.envoy.kept.for.*.cursor.>":              {"listener", "webhook-listener", "dispatch-listener", "role-move"},
		"notifications.envoy.takeover.>":                       {"listener", "webhook-listener", "dispatch-listener"},
		"notifications.envoy.resume.>":                         {"listener", "webhook-listener", "edge-listener"},
		"notifications.envoy.exceptions.notifications.agent.>": {"listener", "webhook-listener", "dispatch-listener", "edge-listener"},
		"notifications.envoy.exceptions.notifications.team.>":  {"listener", "webhook-listener", "dispatch-listener"},
		"notifications.envoy.kept.expired.>":                   {"listener", "webhook-listener", "dispatch-listener", "role-storage"},
		"notifications.envoy.kept.session.>":                   {"role-storage"},
		"notifications.envoy.kept.daemon.>":                    {"role-storage"},
		"notifications.envoy.github_rate.>":                    {"daemon", "dispatch-outbox"},
		"notifications.envoy.notice.>":                         {"listener", "webhook-listener", "dispatch-listener", "catchup-store", "role-storage"},
		"notifications.envoy.list.*":                           {"catchup-store"},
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
		"$KV.envoy_privacy_answer.>":                           {"dispatch-outbox", "held-operator"},
		"$KV.envoy_access_list.>":                              {"dispatch-outbox", "held-operator"},
		"$KV.envoy_session_marks.>":                            {"owner", "fanout", "end-tool", "held-operator"},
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
		natsgrant.KindDispatch, natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindDaemon,
		natsgrant.KindMeasure, natsgrant.KindJSRead, natsgrant.KindProofFrontier, natsgrant.KindStepDown,
		natsgrant.KindOSSVFind, natsgrant.KindOSSVFindConsumers, natsgrant.KindTopology, natsgrant.KindEdgeListener,
		natsgrant.KindOperator, natsgrant.KindProbe, natsgrant.KindConsumerAge, natsgrant.KindConsumerDrill,
		natsgrant.KindCaptureRead, natsgrant.KindClickHouse, natsgrant.KindFanout, natsgrant.KindCatchupStore,
		natsgrant.KindCatchupAnswer, natsgrant.KindCatchupCensus, natsgrant.KindIntakeReceiver,
		natsgrant.KindAuditRead, natsgrant.KindAuditDrill, natsgrant.KindAuditDrillControl,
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
