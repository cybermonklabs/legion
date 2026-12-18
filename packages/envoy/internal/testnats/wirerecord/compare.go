//go:build unix

package wirerecord

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Difference is one way two captures or two snapshots differ: Where names a program and a step of
// a capture, or a stream or a consumer of a snapshot, and What says how.
type Difference struct {
	Where string `json:"where"`
	What  string `json:"what"`
}

func (d Difference) String() string { return d.Where + ": " + d.What }

// Deltas is a deltas file: the differences a change between the two commits of a comparison is
// meant to make, which Compare does not report.
type Deltas struct {
	Deltas []Delta `json:"deltas"`
}

// Delta declares that the publishes on the subjects Subject matches (a NATS subject, with its
// wildcards) and their deliveries gain or lose the header Header, in Program's capture, or in every
// program's where Program is empty: Compare reads each such operation without that header's lines,
// an HPUB or an HMSG with no header line left as a PUB or a MSG. Why names the change that makes it.
type Delta struct {
	Program string `json:"program,omitempty"`
	Subject string `json:"subject"`
	Header  string `json:"header"`
	Why     string `json:"why"`
}

// StepSelection names what makes an operation one of a fixture step's (Select): the step's name,
// as Recorder.Step marked the operations recorded while it ran; Tokens, the fixed values of its
// input; and Programs, the programs that run for it alone.
type StepSelection struct {
	Name               string   `json:"name"`
	Tokens             []string `json:"tokens,omitempty"`
	Programs           []string `json:"programs,omitempty"`
	ConnectionPrefixes []string `json:"connection_prefixes,omitempty"`
}

// Compare answers how head differs from base, two captures of the programs' runs on one input,
// less the differences deltas declares, or nothing where they are equal. It normalizes both first
// (Normalize). For each program and each step it holds the operations as a multiset, so one sent
// twice differs from one sent once, and then requires one one-to-one renaming of the run-local
// values, over every step, that makes the two sides the same operations, so two operations that
// shared a value on one side share one on the other. A program one side recorded and the other did
// not is a difference, and so is a delta no operation of either side carries.
//
// The order of a step's operations is not compared: each direction of a connection is read on its
// own, and a program's goroutines interleave what they send.
func Compare(base, head Capture, deltas Deltas) []Difference {
	base, head = Normalize(base), Normalize(head)
	used := make([]bool, len(deltas.Deltas))
	var differences []Difference
	var baseAll, headAll []scopedOperation
	for _, program := range programNames(base.Programs, head.Programs) {
		baseOperations, inBase := base.Programs[program]
		headOperations, inHead := head.Programs[program]
		switch {
		case !inBase:
			differences = append(differences, Difference{Where: program, What: "the base capture holds no record of the program"})
			continue
		case !inHead:
			differences = append(differences, Difference{Where: program, What: "the head capture holds no record of the program"})
			continue
		}
		baseOperations = applyDeltas(program, baseOperations, deltas, used)
		headOperations = applyDeltas(program, headOperations, deltas, used)
		for _, step := range stepNames(baseOperations, headOperations) {
			baseStep, headStep := inStep(program, step, baseOperations), inStep(program, step, headOperations)
			baseAll, headAll = append(baseAll, baseStep...), append(headAll, headStep...)
			where := program
			if step != "" {
				where += " (" + step + ")"
			}
			stepDifferences := compareCounts(where, baseStep, headStep)
			if len(stepDifferences) == 0 {
				stepDifferences = compareRelationships(where, baseStep, headStep)
			}
			differences = append(differences, stepDifferences...)
		}
	}
	if len(differences) == 0 {
		differences = append(differences, compareRelationships("every step", baseAll, headAll)...)
	}
	for i, delta := range deltas.Deltas {
		if !used[i] {
			differences = append(differences, Difference{Where: "deltas", What: fmt.Sprintf("no operation carries the declared header %s on %s (%s)", delta.Header, delta.Subject, delta.Why)})
		}
	}
	return differences
}

// Selected and unclassified operations retain counts and one shared bijection. Only classified
// housekeeping is summarized by client-operation form; every raw exclusion keeps its reason.
// A startup consumer read compares under startupConsumerStates and a catch-up service
// subscription's second shutdown UNSUB under shutdownUnsubscribeFolds, before steps relabel
// startup and shutdown.
func CompareSteps(base, head Capture, steps []StepSelection, deltas Deltas) []Difference {
	differences := compareKeptExpiry(base, head)
	differences = append(differences, compareStoredSequences(base, head)...)
	base, head = canonicalStreamBytes(base), canonicalStreamBytes(head)
	base, head = startupConsumerStates(base), startupConsumerStates(head)
	base, head = foldShutdownUnsubscribes(base), foldShutdownUnsubscribes(head)
	differences = append(differences, Compare(strictCapture(base, steps), strictCapture(head, steps), deltas)...)
	baseRest, headRest := Normalize(Rest(base, steps)), Normalize(Rest(head, steps))
	for _, program := range programNames(baseRest.Programs, headRest.Programs) {
		baseOperations, inBase := baseRest.Programs[program]
		headOperations, inHead := headRest.Programs[program]
		if inBase && inHead {
			differences = append(differences, countDifferences(program+" (outside the steps)", clientForms(baseOperations), clientForms(headOperations))...)
		}
	}
	return differences
}

// clientForms is the set of the forms of the operations the program sent among operations, each
// without its connection and its subscription id.
func clientForms(operations []Operation) map[string]int {
	forms := map[string]int{}
	for _, operation := range operations {
		if operation.Direction != "client" {
			continue
		}
		operation.Connection = 0
		if operation.SID != "" {
			operation.SID = "<sid>"
		}
		forms[form(operation)] = 1
	}
	return forms
}

// Select is capture with only the operations of steps' steps, each marked with its step:
//   - an operation that holds a token of a step, in its subject, reply, queue, header or payload.
//     The longest token it holds names it; of the steps that share that token, the step it was
//     recorded in owns it, and otherwise the first, so a step's operation sent late still counts
//     against its step;
//   - the answer to such a request, on its reply subject; what the program publishes on such a
//     delivery's reply subject, its acknowledgement among them; and the subscription to exactly
//     such a request's reply subject, with its end;
//   - every operation of a program that runs for one step alone.
//
// Timer traffic (TimerTraffic) is never a step's, but for such a program's.
func Select(capture Capture, steps []StepSelection) Capture { return split(capture, steps, true) }

// Rest is capture with only the operations Select leaves out, as they were recorded.
func Rest(capture Capture, steps []StepSelection) Capture { return split(capture, steps, false) }

func split(capture Capture, steps []StepSelection, selected bool) Capture {
	programs := make(map[string][]Operation, len(capture.Programs))
	for program, operations := range capture.Programs {
		owners := stepOwners(program, operations, steps)
		kept := []Operation{}
		for i, operation := range operations {
			if (owners[i] >= 0) != selected {
				continue
			}
			if selected {
				operation.Step = steps[owners[i]].Name
			}
			kept = append(kept, operation)
		}
		programs[program] = kept
	}
	return Capture{Programs: programs, FixedValues: slices.Clone(capture.FixedValues)}
}

// stepOwners is, for each of program's operations, the index in steps of the step that owns it, or
// -1 where none does.
func stepOwners(program string, operations []Operation, steps []StepSelection) []int {
	owners := make([]int, len(operations))
	whole := slices.IndexFunc(steps, func(step StepSelection) bool { return slices.Contains(step.Programs, program) })
	timer := housekeeping(program, operations)
	connectionNames := map[int]string{}
	for _, operation := range operations {
		if operation.Verb != "CONNECT" {
			continue
		}
		var connect struct {
			Name string `json:"name"`
		}
		if json.Unmarshal([]byte(operation.Payload), &connect) == nil {
			connectionNames[operation.Connection] = connect.Name
		}
	}
	for i, operation := range operations {
		connectionOwner := -1
		for owner, step := range steps {
			if step.Name != operation.Step {
				continue
			}
			for _, prefix := range step.ConnectionPrefixes {
				if strings.HasPrefix(connectionNames[operation.Connection], prefix) {
					connectionOwner = owner
				}
			}
		}
		switch {
		case whole >= 0:
			owners[i] = whole
		case len(operation.Header) > 0 && (strings.HasPrefix(operation.Header[0], "NATS/1.0 100") || strings.HasPrefix(operation.Header[0], "NATS/1.0 408")):
			owners[i] = -1
		case connectionOwner >= 0:
			owners[i] = connectionOwner
		case timer[i]:
			owners[i] = -1
		default:
			owners[i] = tokenOwner(operation, steps)
		}
	}
	if whole >= 0 {
		return owners
	}
	for changed := true; changed; {
		changed = false
		requests, deliveries, subscriptions := map[string]int{}, map[string]int{}, map[string]int{}
		for i, operation := range operations {
			if owners[i] < 0 {
				continue
			}
			switch {
			case operation.Direction == "client" && operation.Verb == "SUB":
				subscriptions[operationKey(operation.Connection, operation.SID)] = owners[i]
			case operation.Direction == "client" && operation.Reply != "":
				requests[operationKey(operation.Connection, operation.Reply)] = owners[i]
			case operation.Direction == "server" && operation.Reply != "":
				deliveries[operationKey(operation.Connection, operation.Reply)] = owners[i]
			}
		}
		for i, operation := range operations {
			if owners[i] >= 0 || len(operation.Header) > 0 && (strings.HasPrefix(operation.Header[0], "NATS/1.0 100") || strings.HasPrefix(operation.Header[0], "NATS/1.0 408")) {
				continue
			}
			owner, owned := 0, false
			switch {
			case operation.Direction == "server", operation.Verb == "SUB":
				owner, owned = requests[operationKey(operation.Connection, operation.Subject)]
			case operation.Verb == "UNSUB":
				owner, owned = subscriptions[operationKey(operation.Connection, operation.SID)]
			case operation.Verb == "PUB", operation.Verb == "HPUB":
				owner, owned = deliveries[operationKey(operation.Connection, operation.Subject)]
			}
			if owned {
				owners[i], changed = owner, true
			}
		}
	}
	return owners
}

// tokenOwner is the index of the step whose token operation holds, as Select says, or -1.
func tokenOwner(operation Operation, steps []StepSelection) int {
	text := strings.Join(append([]string{operation.Subject, operation.Reply, operation.Queue, decodedPayload(operation.Payload)}, operation.Header...), "\n")
	longest, owner := 0, -1
	for i, step := range steps {
		for _, token := range step.Tokens {
			if token == "" || !strings.Contains(text, token) {
				continue
			}
			switch {
			case len(token) > longest:
				longest, owner = len(token), i
			case len(token) == longest && step.Name == operation.Step && steps[owner].Name != operation.Step:
				owner = i
			}
		}
	}
	return owner
}

// scopedOperation is an operation with the program and the step it is compared in.
type scopedOperation struct {
	scope     string
	operation Operation
}

// applyDeltas is operations, program's, each read without the header lines of each delta that
// covers it, which it marks used, and with each subscription id as a placeholder of its
// connection's, since a subscription id is a number nats.go counts on each connection.
func applyDeltas(program string, operations []Operation, deltas Deltas, used []bool) []Operation {
	result := make([]Operation, len(operations))
	sids := map[string]string{}
	readClass := catchupReadClass(program, operations)
	for index, operation := range operations {
		for i, delta := range deltas.Deltas {
			if covered, dropped := delta.drop(program, operation); dropped {
				operation, used[i] = covered, true
			}
		}
		key := operationKey(operation.Connection, operation.SID)
		if pattern, ok := readClass[key]; ok && operation.Direction == "server" && (operation.Verb == "MSG" || operation.Verb == "HMSG") && subjectMatches(pattern, operation.Subject) {
			operation.SID = "catchup-read-class"
		} else if operation.SID != "" {
			if _, ok := sids[key]; !ok {
				sids[key] = fmt.Sprintf("<sid#%d>", len(sids)+1)
			}
			operation.SID = sids[key]
		}
		result[index] = operation
	}
	return result
}

// catchupReadSubscriptions are the three queue subscriptions envoy-catchup attaches to its one read
// handler (internal/catchup/endpoints.go). The server may deliver a request matching more than
// one of them through either SID because queue subscriptions in one group are chosen together.
var catchupReadSubscriptions = []string{"envoy.catchup.v1.read.session.*.*", "envoy.catchup.v1.read.daemon.*", "envoy.catchup.v1.read.>"}

// catchupReadClass is, by connection and SID, the pattern of each subscription in the read class:
// exactly those three subjects in queue group envoy-catchup on one connection.
func catchupReadClass(program string, operations []Operation) map[string]string {
	if program != "envoy-catchup" {
		return nil
	}
	byConnection := map[int]map[string]string{}
	invalid := map[int]bool{}
	for _, operation := range operations {
		if operation.Direction != "client" || operation.Verb != "SUB" || !strings.HasPrefix(operation.Subject, "envoy.catchup.v1.read.") {
			continue
		}
		if operation.Queue != "envoy-catchup" || !slices.Contains(catchupReadSubscriptions, operation.Subject) {
			invalid[operation.Connection] = true
			continue
		}
		if byConnection[operation.Connection] == nil {
			byConnection[operation.Connection] = map[string]string{}
		}
		key := operationKey(operation.Connection, operation.SID)
		if _, repeated := byConnection[operation.Connection][key]; repeated || slices.Contains(slices.Collect(maps.Values(byConnection[operation.Connection])), operation.Subject) {
			invalid[operation.Connection] = true
		}
		byConnection[operation.Connection][key] = operation.Subject
	}
	class := map[string]string{}
	for connection, subscriptions := range byConnection {
		if invalid[connection] || len(subscriptions) != len(catchupReadSubscriptions) {
			continue
		}
		maps.Copy(class, subscriptions)
	}
	return class
}

// stepNames are the steps of the operations of base and head, in the order they first appear.
func stepNames(base, head []Operation) []string {
	var names []string
	seen := map[string]bool{}
	for _, operations := range [][]Operation{base, head} {
		for _, operation := range operations {
			if !seen[operation.Step] {
				seen[operation.Step] = true
				names = append(names, operation.Step)
			}
		}
	}
	return names
}

func inStep(program, step string, operations []Operation) []scopedOperation {
	var scoped []scopedOperation
	for _, operation := range operations {
		if operation.Step == step {
			scoped = append(scoped, scopedOperation{scope: program + "\x00" + step, operation: operation})
		}
	}
	return scoped
}

func compareCounts(where string, base, head []scopedOperation) []Difference {
	baseCounts, headCounts := map[string]int{}, map[string]int{}
	for _, each := range base {
		baseCounts[form(each.operation)]++
	}
	for _, each := range head {
		headCounts[form(each.operation)]++
	}
	return countDifferences(where, baseCounts, headCounts)
}

// countDifferences names each form one side holds more often than the other.
func countDifferences(where string, baseCounts, headCounts map[string]int) []Difference {
	var differences []Difference
	for _, side := range []struct {
		name         string
		counts, less map[string]int
	}{{"base", baseCounts, headCounts}, {"head", headCounts, baseCounts}} {
		for _, form := range slices.Sorted(maps.Keys(side.counts)) {
			switch more, less := side.counts[form], side.less[form]; {
			case less == 0:
				differences = append(differences, Difference{Where: where, What: "only in " + side.name + ": " + form})
			case more > less:
				differences = append(differences, Difference{Where: where, What: fmt.Sprintf("%s holds %d, the other side %d: %s", side.name, more, less, form)})
			}
		}
	}
	return differences
}

// compareRelationships answers a difference unless one one-to-one renaming of the placeholders of
// base makes its operations those of head. A form only chooses which operations may pair: the
// renaming is held over every placeholder of every operation, so a value two operations share on
// one side and not on the other has none. A connection's number and a subscription's id are
// placeholders of their program's.
func compareRelationships(where string, base, head []scopedOperation) []Difference {
	type candidate struct {
		shape  string
		tokens []string
	}
	parse := func(each scopedOperation) candidate {
		text := each.scope + "\x00" + rawForm(each.operation)
		tokens := numberedPattern.FindAllString(text, -1)
		program, _, _ := strings.Cut(each.scope, "\x00")
		for i, token := range tokens {
			if strings.HasPrefix(token, "<connection#") || strings.HasPrefix(token, "<sid#") {
				tokens[i] = program + "\x00" + token
			}
		}
		return candidate{shape: numberedPattern.ReplaceAllString(text, "<$1>"), tokens: tokens}
	}
	groups := map[string][]candidate{}
	for _, operation := range head {
		each := parse(operation)
		groups[each.shape] = append(groups[each.shape], each)
	}
	left := make([]candidate, len(base))
	for i, operation := range base {
		left[i] = parse(operation)
	}
	slices.SortStableFunc(left, func(a, b candidate) int { return len(groups[a.shape]) - len(groups[b.shape]) })
	used := map[string][]bool{}
	for shape, group := range groups {
		used[shape] = make([]bool, len(group))
	}
	forward, backward := map[string]string{}, map[string]string{}
	var match func(int) bool
	match = func(index int) bool {
		if index == len(left) {
			return len(base) == len(head)
		}
		a := left[index]
		seen := map[string]bool{}
		for j, b := range groups[a.shape] {
			if used[a.shape][j] || len(a.tokens) != len(b.tokens) {
				continue
			}
			// Equal token vectors are indistinguishable under this state's mappings. Trying their
			// permutations cannot find a new bijection, but their multiplicities still get consumed.
			key := strings.Join(b.tokens, "\x01")
			if seen[key] {
				continue
			}
			seen[key] = true
			var added [][2]string
			compatible := true
			for i, token := range a.tokens {
				other := b.tokens[i]
				mapped, known := forward[token]
				_, taken := backward[other]
				switch {
				case known && mapped != other, !known && taken:
					compatible = false
				case !known:
					forward[token], backward[other] = other, token
					added = append(added, [2]string{token, other})
				}
				if !compatible {
					break
				}
			}
			if compatible {
				used[a.shape][j] = true
				if match(index + 1) {
					return true
				}
				used[a.shape][j] = false
			}
			for _, pair := range added {
				delete(forward, pair[0])
				delete(backward, pair[1])
			}
		}
		return false
	}
	if match(0) {
		return nil
	}
	return []Difference{{Where: where, What: "no one-to-one renaming of the run-local values makes the base's operations the head's: two operations share a value on one side and not on the other"}}
}

// TimerTraffic is capture with only its timer traffic (housekeeping), each program's in its order.
func TimerTraffic(capture Capture) Capture {
	programs := make(map[string][]Operation, len(capture.Programs))
	for program, operations := range capture.Programs {
		kept := []Operation{}
		for i, timer := range housekeeping(program, operations) {
			if timer {
				kept = append(kept, operations[i])
			}
		}
		programs[program] = kept
	}
	return Capture{Programs: programs, FixedValues: slices.Clone(capture.FixedValues)}
}

// redeliveryBucket is the stream of Dispatch's webhook redelivery bucket, which only its sweep
// reads and writes (internal/dispatch/redeliver): at the process's start and about every two
// minutes after, jittered.
const redeliveryBucket = "KV_envoy_webhook_redelivery"

// housekeeping marks the operations of one program's record that a timer of the program sends or
// that answer one, each named by its timer:
//   - status messages 100 (an idle heartbeat or flow control) and 408 (a pull request that
//     expired), and flow-control replies ($JS.FC.);
//   - pull requests ($JS.API.CONSUMER.MSG.NEXT.), which a pull subscription sends at its start and
//     again as each one expires or is used up;
//   - info reads with no payload, a $JS.API.INFO, $JS.API.STREAM.INFO.<stream> or
//     $JS.API.CONSUMER.INFO.<stream>.<consumer>: the bus keeper's every 30 s
//     (internal/bus/keeper.go), the deployed subjects' every 60 s, a KV watcher's stream probe every
//     2 s (internal/kvwatch), the listener's self-health probe and Dispatch's intake hold check
//     every 5 s;
//   - Dispatch's webhook redelivery sweep: every operation on redeliveryBucket or its keys, and the
//     deliveries of a consumer it creates there.
//   - the outbox's identical, empty expiry-notice leader reads (keptExpiryReads).
//
// Each such request's answers, and the SUB and UNSUB of its inbox, are its own.
func housekeeping(program string, operations []Operation) []bool {
	keeping := make([]bool, len(operations))
	subjects := map[string]bool{}
	inboxSIDs := map[string]bool{}
	for i, operation := range operations {
		if !isHousekeepingRequest(operation) {
			continue
		}
		keeping[i] = true
		if operation.Reply != "" {
			subjects[operationKey(operation.Connection, operation.Reply)] = true
		}
		if strings.HasPrefix(operation.Subject, "$JS.API.CONSUMER.CREATE.") {
			var create struct {
				Config struct {
					DeliverSubject string `json:"deliver_subject"`
				} `json:"config"`
			}
			if json.Unmarshal([]byte(operation.Payload), &create) == nil && create.Config.DeliverSubject != "" {
				subjects[operationKey(operation.Connection, create.Config.DeliverSubject)] = true
			}
		}
	}
	for i, operation := range operations {
		switch {
		case operation.Direction == "server" && len(operation.Header) > 0 && (strings.HasPrefix(operation.Header[0], "NATS/1.0 100") || strings.HasPrefix(operation.Header[0], "NATS/1.0 408")):
			keeping[i] = true
		case operation.Direction == "server" && (subjects[operationKey(operation.Connection, operation.Subject)] || strings.Contains(operation.Reply, redeliveryBucket)):
			keeping[i] = true
		case operation.Direction == "client" && operation.Verb == "SUB" && subjects[operationKey(operation.Connection, operation.Subject)]:
			keeping[i] = true
			inboxSIDs[operationKey(operation.Connection, operation.SID)] = true
		}
	}
	for i, operation := range operations {
		if operation.Direction == "client" && operation.Verb == "UNSUB" && inboxSIDs[operationKey(operation.Connection, operation.SID)] {
			keeping[i] = true
		}
	}
	for i, timer := range keptExpiryReads(program, operations).marks {
		keeping[i] = keeping[i] || timer
	}
	return keeping
}

func isHousekeepingRequest(operation Operation) bool {
	if operation.Direction != "client" || (operation.Verb != "PUB" && operation.Verb != "HPUB") {
		return false
	}
	subject := operation.Subject
	switch {
	case strings.HasPrefix(subject, "$JS.FC."):
		return true
	case strings.HasPrefix(subject, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_CATCHUP_REQUESTS.envoy-catchup"),
		strings.HasPrefix(subject, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.s-"):
		return true
	case strings.HasPrefix(subject, "$JS.API.") && strings.Contains(subject, "."+redeliveryBucket),
		strings.HasPrefix(subject, "$KV.envoy_webhook_redelivery."):
		return true
	case strings.TrimSpace(operation.Payload) != "" && strings.TrimSpace(operation.Payload) != "{}" || operation.PayloadBase64 != "":
		return false
	case subject == "$JS.API.INFO":
		return true
	}
	if stream, ok := strings.CutPrefix(subject, "$JS.API.STREAM.INFO."); ok {
		return knownProbeStream(stream)
	}
	if consumer, ok := strings.CutPrefix(subject, "$JS.API.CONSUMER.INFO."); ok {
		stream, name, _ := strings.Cut(consumer, ".")
		switch stream {
		case "ENVOY_NOTIFICATIONS":
			return name == "delivery-events" || name == "delivery-jobs" || name == "legion-state-events" ||
				name == "catchup-retirements" || strings.HasPrefix(name, "listener-") || strings.HasPrefix(name, "s-")
		case "ENVOY_CATCHUP_REQUESTS":
			return name == "envoy-catchup"
		default:
			return strings.HasPrefix(stream, "KV_envoy_")
		}
	}
	return false
}

func knownProbeStream(stream string) bool {
	return stream == "ENVOY_NOTIFICATIONS" || stream == "ENVOY_CATCHUP_REQUESTS" ||
		stream == "ENVOY_MAILBOXES" || stream == "KV_legion_agents" || strings.HasPrefix(stream, "KV_envoy_")
}

func operationKey(connection int, value string) string {
	return fmt.Sprintf("%d\x00%s", connection, value)
}

// drop is operation without delta's header lines, and true, where delta covers operation and it
// carries that header.
func (d Delta) drop(program string, operation Operation) (Operation, bool) {
	if d.Program != "" && d.Program != program || operation.Header == nil || !subjectMatches(d.Subject, operation.Subject) {
		return operation, false
	}
	kept := slices.DeleteFunc(slices.Clone(operation.Header[1:]), func(line string) bool {
		name, _, _ := strings.Cut(line, ":")
		return name == d.Header
	})
	if len(kept) == len(operation.Header)-1 {
		return operation, false
	}
	switch {
	case len(kept) > 0 || operation.Header[0] != "NATS/1.0":
		operation.Header = append([]string{operation.Header[0]}, kept...)
	case operation.Verb == "HPUB":
		operation.Verb, operation.Header = "PUB", nil
	case operation.Verb == "HMSG":
		operation.Verb, operation.Header = "MSG", nil
	}
	return operation, true
}

// form is operation as a count holds it: rawForm with each placeholder by its kind alone.
func form(operation Operation) string {
	return numberedPattern.ReplaceAllString(rawForm(operation), "<$1>")
}

// rawForm is operation written whole: its connection, direction, verb, subject, reply, queue,
// subscription id, count of messages, header lines and payload.
func rawForm(operation Operation) string {
	var b strings.Builder
	if operation.Connection != 0 {
		fmt.Fprintf(&b, "connection=<connection#%d> ", operation.Connection)
	}
	fmt.Fprintf(&b, "%s %s %s", operation.Direction, operation.Verb, operation.Subject)
	for _, field := range []struct{ name, value string }{
		{"reply", operation.Reply}, {"queue", operation.Queue}, {"sid", operation.SID}, {"max", operation.Max},
	} {
		if field.value != "" {
			fmt.Fprintf(&b, " %s=%s", field.name, field.value)
		}
	}
	if operation.Header != nil {
		fmt.Fprintf(&b, " header=%q", strings.Join(operation.Header, "\r\n"))
	}
	if operation.Payload != "" {
		fmt.Fprintf(&b, " payload=%q", operation.Payload)
	}
	if operation.PayloadBase64 != "" {
		fmt.Fprintf(&b, " payload_base64=%s", operation.PayloadBase64)
	}
	return b.String()
}

// subjectMatches reports whether subject is one pattern, a NATS subject with its wildcards,
// matches: * matches one token and a last > every token after it.
func subjectMatches(pattern, subject string) bool {
	patterns, subjects := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i, token := range patterns {
		switch {
		case token == ">" && i == len(patterns)-1:
			return len(subjects) > i
		case i >= len(subjects):
			return false
		case token != "*" && token != subjects[i]:
			return false
		}
	}
	return len(patterns) == len(subjects)
}
