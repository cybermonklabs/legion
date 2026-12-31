package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

type eventKind struct{ name, asked string }

// eventKinds are the events whose keys have a function of their own, which looks only for the sources that such an event can
// name. Every save writes an event, the statements that gather its keys run over what every source of the function gives, and
// PostgreSQL plans each of them at a connection's first save. An event of any other type that a source asks for takes the
// function that knows every source, and one that no source asks for the function eventsOfNoKind.
var eventKinds = []eventKind{
	{"comment", "t.type like 'comment.%'"},
	{"ask", "t.type like 'ask.%'"},
	{"message", "t.type like 'message.%'"},
}

const eventsOfNoKind, eventsOfEveryKind = "own", "any"

func askedEventType(edge RowSecurityParent) string {
	if first := conjuncts(edge.On)[0]; strings.HasPrefix(first, "t.type ") {
		return first
	}
	return ""
}

func ofNewEvent(asked string) string { return strings.Replace(asked, "t.type", "new.type", 1) }

func (l RowSecurityList) eventKindSQL(name string, holds func(asked string) bool) (string, error) {
	classes := maps.Clone(l)
	table := classes["events"]
	table.stampedByKind = false
	dropped := func(edge RowSecurityParent) bool { return !holds(askedEventType(edge)) }
	table.Parents = slices.DeleteFunc(slices.Clone(table.Parents), dropped)
	table.Targets = slices.DeleteFunc(slices.Clone(table.Targets), dropped)
	classes["events"] = table
	stamp, err := classes.stampSQL("events")
	if err != nil {
		return "", fmt.Errorf("the keys of an event of kind %s: %w", name, err)
	}
	function, _, _ := strings.Cut(stamp, "\ncreate or replace trigger ")
	const trigger = "function public.events_row_security_stamp()"
	keys := "function public.events_row_security_keys_" + name + "("
	function = strings.Replace(function, trigger+" returns trigger", keys+"new public.events, old public.events, tg_op text) returns public.events", 1)
	return strings.Replace(function, "on "+trigger, "on "+keys+"public.events, public.events, text)", 1) + "\n", nil
}

func (l RowSecurityList) eventStampSQL() (string, error) {
	var sql strings.Builder
	table := l["events"]
	kinds := map[string]bool{"": true}
	var others []string
	for _, kind := range eventKinds {
		kinds[kind.asked] = true
	}
	for _, edge := range table.edges() {
		if asked := askedEventType(edge); !kinds[asked] {
			kinds[asked] = true
			others = append(others, ofNewEvent(asked))
		}
	}
	slices.Sort(others)
	front := "begin\nif " + strings.Join(others, " or ") + " or tg_op = 'UPDATE' and new.type is distinct from old.type then\n" +
		"  new := public.events_row_security_keys_" + eventsOfEveryKind + "(new, old, tg_op);\n"
	add := func(name string, holds func(string) bool) error {
		function, err := l.eventKindSQL(name, holds)
		sql.WriteString(function)
		return err
	}
	if err := add(eventsOfEveryKind, func(string) bool { return true }); err != nil {
		return "", err
	}
	for _, kind := range eventKinds {
		if err := add(kind.name, func(asked string) bool { return asked == "" || asked == kind.asked }); err != nil {
			return "", err
		}
		front += "elsif " + ofNewEvent(kind.asked) + " then\n  new := public.events_row_security_keys_" + kind.name + "(new, old, tg_op);\n"
	}
	if err := add(eventsOfNoKind, func(asked string) bool { return asked == "" }); err != nil {
		return "", err
	}
	front += "else\n  new := public.events_row_security_keys_" + eventsOfNoKind + "(new, old, tg_op);\nend if;\nreturn new;\nend\n"
	whole := maps.Clone(l)
	table.stampedByKind = false
	whole["events"] = table
	stamp, err := whole.stampSQL("events")
	if err != nil {
		return "", err
	}
	_, triggers, _ := strings.Cut(stamp, "\ncreate or replace trigger ")
	sql.WriteString("create or replace function public.events_row_security_stamp() returns trigger\n" +
		"language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$\n" + front +
		"$$;\nrevoke all on function public.events_row_security_stamp() from public;\ncreate or replace trigger " + triggers)
	return sql.String(), nil
}
