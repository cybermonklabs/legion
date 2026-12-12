//go:build unix

package wirerecord

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Difference is one way two captures or two snapshots differ: Where names a program of a capture,
// or a stream or a consumer of a snapshot, and What says how.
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

// Compare answers how head differs from base, two captures of the programs' runs on one input,
// less the differences deltas declares, or nothing where they are equal. It normalizes both first
// (Normalize), then holds, for each program, the forms of its operations (form) on each side: a
// form one side holds and the other does not is a difference, and so is a program one side recorded
// and the other did not, and a delta no operation of either side carries. A form leaves out what a
// rerun of one binary changes and no change of its bytes can: the connection an operation crossed,
// its subscription id, its order among the program's operations, how often it was sent and the
// number of each placeholder. A program's goroutines and timers interleave its operations and repeat
// them on their own clock, so two runs of one binary on one input differ in each of those.
func Compare(base, head Capture, deltas Deltas) []Difference {
	base, head = Normalize(base), Normalize(head)
	used := make([]bool, len(deltas.Deltas))
	var differences []Difference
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
		baseForms := forms(program, baseOperations, deltas, used)
		headForms := forms(program, headOperations, deltas, used)
		for _, form := range slices.Sorted(maps.Keys(baseForms)) {
			if !headForms[form] {
				differences = append(differences, Difference{Where: program, What: "only in base: " + form})
			}
		}
		for _, form := range slices.Sorted(maps.Keys(headForms)) {
			if !baseForms[form] {
				differences = append(differences, Difference{Where: program, What: "only in head: " + form})
			}
		}
	}
	for i, delta := range deltas.Deltas {
		if !used[i] {
			differences = append(differences, Difference{Where: "deltas", What: fmt.Sprintf("no operation carries the declared header %s on %s (%s)", delta.Header, delta.Subject, delta.Why)})
		}
	}
	return differences
}

// forms is the set of the forms of operations, program's, each read without the header lines of
// each delta that covers it, which it marks used.
func forms(program string, operations []Operation, deltas Deltas, used []bool) map[string]bool {
	set := make(map[string]bool, len(operations))
	for _, operation := range operations {
		for i, delta := range deltas.Deltas {
			if covered, dropped := delta.drop(program, operation); dropped {
				operation, used[i] = covered, true
			}
		}
		set[form(operation)] = true
	}
	return set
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

// form is operation as Compare holds it: its direction, verb, subject, reply, queue, count of
// messages, header lines and payload, each placeholder by its kind alone.
func form(operation Operation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s %s", operation.Direction, operation.Verb, operation.Subject)
	for _, field := range []struct{ name, value string }{
		{"reply", operation.Reply}, {"queue", operation.Queue}, {"max", operation.Max},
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
	return numberedPattern.ReplaceAllString(b.String(), "<$1>")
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
