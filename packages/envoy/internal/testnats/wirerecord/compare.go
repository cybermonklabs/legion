//go:build unix

package wirerecord

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Difference is one way two captures or two snapshots differ: Where names a program, step,
// stream or consumer, and What says how.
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

// Delta declares that the publishes on the subjects Subject matches and their deliveries gain or
// lose the header Header, in Program's capture or in every program's where Program is empty.
type Delta struct {
	Program string `json:"program,omitempty"`
	Subject string `json:"subject"`
	Header  string `json:"header"`
	Why     string `json:"why"`
}

// Compare answers how head differs from base, two captures of one fixture. It compares each step's
// strict operations as a multiset, so a repeated publication is a difference, and then compares the
// relationships between their run-local values. Order is not compared: each proxy direction and
// each program goroutine can interleave independently. Timer traffic named by housekeeping is
// compared as the set of client operation forms across the whole run, because its count follows the
// run's duration; server answers to timer reads carry live store positions, which CompareStore
// checks instead.
func Compare(base, head Capture, deltas Deltas) []Difference {
	base, head = Normalize(base), Normalize(head)
	used := make([]bool, len(deltas.Deltas))
	var differences []Difference
	var baseStrict, headStrict []scopedOperation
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
		baseKeeping, headKeeping := housekeeping(baseOperations), housekeeping(headOperations)
		differences = append(differences, compareHousekeeping(program, baseOperations, baseKeeping, headOperations, headKeeping)...)
		for _, step := range stepNames(baseOperations, headOperations) {
			baseStep := strictInStep(program, step, baseOperations, baseKeeping)
			headStep := strictInStep(program, step, headOperations, headKeeping)
			baseStrict, headStrict = append(baseStrict, baseStep...), append(headStrict, headStep...)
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
		differences = append(differences, compareRelationships("relationships across steps", baseStrict, headStrict)...)
	}
	for i, delta := range deltas.Deltas {
		if !used[i] {
			differences = append(differences, Difference{Where: "deltas", What: fmt.Sprintf("no operation carries the declared header %s on %s (%s)", delta.Header, delta.Subject, delta.Why)})
		}
	}
	return differences
}

type scopedOperation struct {
	scope     string
	operation Operation
}

func applyDeltas(program string, operations []Operation, deltas Deltas, used []bool) []Operation {
	result := make([]Operation, len(operations))
	sids := map[string]string{}
	for index, operation := range operations {
		for i, delta := range deltas.Deltas {
			if covered, dropped := delta.drop(program, operation); dropped {
				operation, used[i] = covered, true
			}
		}
		if operation.SID != "" {
			key := operationKey(operation.Connection, operation.SID)
			if _, ok := sids[key]; !ok {
				sids[key] = fmt.Sprintf("<sid#%d>", len(sids)+1)
			}
			operation.SID = sids[key]
		}
		result[index] = operation
	}
	return result
}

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

func strictInStep(program, step string, operations []Operation, keeping []bool) []scopedOperation {
	var strict []scopedOperation
	for i, operation := range operations {
		if operation.Step == step && !keeping[i] {
			strict = append(strict, scopedOperation{scope: program + "\x00" + step, operation: operation})
		}
	}
	return strict
}

func compareCounts(where string, base, head []scopedOperation) []Difference {
	baseCounts, headCounts := map[string]int{}, map[string]int{}
	for _, each := range base {
		baseCounts[form(each.operation)]++
	}
	for _, each := range head {
		headCounts[form(each.operation)]++
	}
	return countDifferences(where, baseCounts, headCounts, "")
}

func countDifferences(where string, baseCounts, headCounts map[string]int, label string) []Difference {
	var differences []Difference
	for _, form := range slices.Sorted(maps.Keys(baseCounts)) {
		if baseCounts[form] > headCounts[form] {
			differences = append(differences, Difference{Where: where, What: countWhat("base", baseCounts[form], headCounts[form], label+form)})
		}
	}
	for _, form := range slices.Sorted(maps.Keys(headCounts)) {
		if headCounts[form] > baseCounts[form] {
			differences = append(differences, Difference{Where: where, What: countWhat("head", headCounts[form], baseCounts[form], label+form)})
		}
	}
	return differences
}

func countWhat(side string, more, less int, form string) string {
	if less == 0 {
		return "only in " + side + ": " + form
	}
	return fmt.Sprintf("%s holds %d, the other side %d: %s", side, more, less, form)
}

func compareHousekeeping(program string, base []Operation, baseKeeping []bool, head []Operation, headKeeping []bool) []Difference {
	forms := func(operations []Operation, keeping []bool) map[string]int {
		set := map[string]int{}
		for i, operation := range operations {
			if keeping[i] && operation.Direction == "client" {
				set[form(operation)] = 1
			}
		}
		return set
	}
	return countDifferences(program+" (timer traffic)", forms(base, baseKeeping), forms(head, headKeeping), "")
}

// A shape chooses candidates only. Equality still requires a bijection over every placeholder
// occurrence, including reuse across steps; no hash or token-erasing form can establish equality.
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
	slices.SortStableFunc(left, func(a, b candidate) int {
		return len(groups[a.shape]) - len(groups[b.shape])
	})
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
		for j, b := range groups[a.shape] {
			if used[a.shape][j] {
				continue
			}
			var added [][2]string
			compatible := true
			for i, token := range a.tokens {
				other := b.tokens[i]
				if mapped, ok := forward[token]; ok {
					if mapped != other {
						compatible = false
						break
					}
				} else if _, taken := backward[other]; taken {
					compatible = false
					break
				} else {
					forward[token], backward[other] = other, token
					added = append(added, [2]string{token, other})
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
	return []Difference{{Where: where, What: "no consistent one-to-one renaming of run-local values preserves these operations"}}
}

// TimerTraffic is capture with only the operations Compare holds as timer traffic (housekeeping),
// each program's in its order: what a program's timers send and what answers them, which a step's
// strict comparison leaves out.
func TimerTraffic(capture Capture) Capture {
	programs := make(map[string][]Operation, len(capture.Programs))
	for program, operations := range capture.Programs {
		kept := []Operation{}
		for i, timer := range housekeeping(operations) {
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
//   - outside fixture steps, pull requests ($JS.API.CONSUMER.MSG.NEXT.), which renew on expiry;
//   - outside fixture steps, unfiltered info reads, a $JS.API.INFO, $JS.API.STREAM.INFO.<stream> or
//     $JS.API.CONSUMER.INFO.<stream>.<consumer> with no payload: the bus keeper's every 30 s
//     (internal/bus/keeper.go), a KV watcher's stream probe every 2 s (internal/kvwatch), the
//     listener's self-health probe and Dispatch's intake hold check every 5 s;
//   - Dispatch's webhook redelivery sweep: every operation on redeliveryBucket or its keys, and the
//     deliveries of a consumer it creates there.
//
// Each such request's answers, and the SUB and UNSUB of its inbox, are its own.
func housekeeping(operations []Operation) []bool {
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
	return keeping
}

func isHousekeepingRequest(operation Operation) bool {
	if operation.Direction != "client" || (operation.Verb != "PUB" && operation.Verb != "HPUB") {
		return false
	}
	switch {
	case strings.HasPrefix(operation.Subject, "$JS.FC."):
		return true
	case strings.HasPrefix(operation.Subject, "$JS.API.CONSUMER.MSG.NEXT."):
		return !strings.HasPrefix(operation.Step, "step ")
	case strings.Contains(operation.Subject, redeliveryBucket), strings.HasPrefix(operation.Subject, "$KV.envoy_webhook_redelivery."):
		return true
	case operation.Payload != "" || operation.PayloadBase64 != "":
		return false
	case operation.Subject == "$JS.API.INFO", strings.HasPrefix(operation.Subject, "$JS.API.STREAM.INFO."), strings.HasPrefix(operation.Subject, "$JS.API.CONSUMER.INFO."):
		return !strings.HasPrefix(operation.Step, "step ")
	}
	return false
}

func operationKey(connection int, value string) string {
	return fmt.Sprintf("%d\x00%s", connection, value)
}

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

func form(operation Operation) string {
	return numberedPattern.ReplaceAllString(rawForm(operation), "<$1>")
}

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
