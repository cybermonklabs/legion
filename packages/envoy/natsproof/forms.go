package natsproof

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

const word = `(?:(?:[^\pC\pZ\x{FFFD}.*>$%{}"\\]|%[0-9A-Fa-f]{2})+|\$[A-Z]+)`

var (
	nameForm    = regexp.MustCompile(`^(?:\$G|[A-Za-z0-9_-]+)$`)
	plainForm   = regexp.MustCompile(`^` + word + `(?:\.` + word + `)*$`)
	subjectForm = regexp.MustCompile(`^(?:(?:` + word + `|\*)\.)*(?:` + word + `|\*|>)$`)
	targetForm  = regexp.MustCompile(`^(?:(?:` + word + `|\*|\$[0-9]+)\.)*(?:` + word + `|\*|\$[0-9]+|>)$`)
)

type crossing struct{ account, kind, subject, to string }

type otherForms []string

func refuseOtherForms(graph natslayout.DeclaredGraph) error {
	const top = "the top level"
	var others otherForms
	others.keys(top, graph.Options, "leafnodes", "mappings")
	others.mappings(top, graph.Options["mappings"])
	if _, declared := graph.Accounts[natsserver.DEFAULT_GLOBAL_ACCOUNT]; declared && graph.Options["mappings"] != nil {
		others.add(fmt.Sprintf("%s: mappings beside an account %q", top, natsserver.DEFAULT_GLOBAL_ACCOUNT))
	}
	exported := map[crossing]bool{}
	names := slices.Sorted(maps.Keys(graph.Accounts))
	for _, name := range names {
		others.exports(name, graph, exported)
	}
	for _, name := range names {
		at, account := fmt.Sprintf("account %q", name), graph.Accounts[name]
		if name == natsserver.DEFAULT_SYSTEM_ACCOUNT {
			others.keys(at, account, "users")
			continue
		}
		if !nameForm.MatchString(name) {
			others.add(at + ": its name")
		}
		others.keys(at, account, "exports", "imports", "jetstream", "mappings", "users")
		if stream, set := account["jetstream"]; set && stream != "enabled" {
			others.add(at + ": jetstream")
		}
		others.imports(at, account["imports"], exported)
		others.mappings(at, account["mappings"])
	}
	if len(others) == 0 {
		return nil
	}
	return errors.New("natsproof: could not compare, and another run does not help: the comparison takes no file with " + strings.Join(others, "; "))
}

func (o *otherForms) add(form string) {
	if !slices.Contains(*o, form) {
		*o = append(*o, form)
	}
}

func (o *otherForms) keys(at string, block map[string]any, taken ...string) {
	for _, key := range slices.Sorted(maps.Keys(block)) {
		if !slices.Contains(taken, key) {
			o.add(at + ": " + key)
		}
	}
}

func (o *otherForms) text(where, what string, value any, form *regexp.Regexp) string {
	text, _ := value.(string)
	if !form.MatchString(text) {
		o.add(where + ": " + what)
	}
	return text
}

func rowsOf(value any) []map[string]any {
	list, _ := value.([]any)
	rows := make([]map[string]any, len(list))
	for i, row := range list {
		rows[i], _ = row.(map[string]any)
	}
	return rows
}

func kindOf(row map[string]any) string {
	if _, service := row["service"]; service {
		return "service"
	}
	return "stream"
}

func (o *otherForms) exports(account string, graph natslayout.DeclaredGraph, exported map[crossing]bool) {
	where := fmt.Sprintf("account %q: an export", account)
	for _, row := range rowsOf(graph.Accounts[account]["exports"]) {
		kind := kindOf(row)
		if kind == "service" {
			o.keys(where, row, kind, "accounts", "response_type", "response_threshold")
		} else {
			o.keys(where, row, kind, "accounts")
		}
		export := crossing{account: account, kind: kind, subject: o.text(where, "a subject of another form", row[kind], subjectForm)}
		if exported[export] {
			o.add(where + ": one subject twice")
		}
		exported[export] = true
		importers, _ := row["accounts"].([]any)
		if len(importers) == 0 {
			o.add(where + ": no accounts")
		}
		for _, importer := range importers {
			name, _ := importer.(string)
			if _, declared := graph.Accounts[name]; !declared {
				o.add(where + ": an account that the file does not declare")
			}
		}
		if answer, set := row["response_type"]; set && answer != "singleton" && answer != "stream" {
			o.add(where + ": response_type")
		}
		if threshold, set := row["response_threshold"]; set {
			if _, text := threshold.(string); !text {
				o.add(where + ": response_threshold")
			}
		}
	}
}

func (o *otherForms) imports(at string, value any, exported map[crossing]bool) {
	where := at + ": an import"
	seen := map[crossing]bool{}
	for _, row := range rowsOf(value) {
		kind := kindOf(row)
		if kind == "service" {
			o.keys(where, row, kind, "to", "share")
		} else {
			o.keys(where, row, kind, "to")
		}
		if share, set := row["share"]; set {
			if _, whether := share.(bool); !whether {
				o.add(where + ": share")
			}
		}
		from, _ := row[kind].(map[string]any)
		o.keys(where, from, "account", "subject")
		account, _ := from["account"].(string)
		imported := crossing{account: account, kind: kind, subject: o.text(where, "a subject of another form", from["subject"], subjectForm)}
		if !exported[imported] {
			o.add(where + ": no export of exactly its subject")
		}
		if to, set := row["to"]; set {
			const what = "a to of another form"
			imported.to = o.text(where, what, to, plainForm)
			o.text(where, what, imported.subject, plainForm)
		}
		if seen[imported] {
			o.add(where + ": one row twice")
		}
		seen[imported] = true
	}
}

func (o *otherForms) mappings(at string, value any) {
	mappings, _ := value.(map[string]any)
	where, sources := at+": a mapping", slices.Sorted(maps.Keys(mappings))
	for i, source := range sources {
		o.text(where, "a source of another form", source, subjectForm)
		if slices.ContainsFunc(sources[:i], func(other string) bool { return natsserver.SubjectsCollide(source, other) }) {
			o.add(at + ": two mappings that overlap")
		}
		targets, several := mappings[source].([]any)
		if !several {
			o.text(where, "a target of another form", mappings[source], targetForm)
			continue
		}
		if len(targets) == 0 {
			o.add(where + ": no target")
		}
		for _, target := range rowsOf(targets) {
			o.keys(where, target, "destination", "weight")
			o.text(where, "a target of another form", target["destination"], targetForm)
			if _, whole := target["weight"].(int64); !whole {
				o.add(where + ": weight")
			}
		}
	}
}
