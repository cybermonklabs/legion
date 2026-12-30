package store

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func namesIn(sentences []string, names ...string) (held []string) {
	for _, name := range names {
		if slices.ContainsFunc(sentences, func(sentence string) bool {
			return slices.Contains(strings.FieldsFunc(sentence, func(r rune) bool { return r == ' ' || r == ',' }), name)
		}) {
			held = append(held, name)
		}
	}
	return held
}

// closeTheLaterTables gives each table that ClosedLater keeps open, or only those named, the policy and the rights that its
// class has in the end, and both roles of a request the same rights, as the runner does after each file that changes one.
func closeTheLaterTables(t *testing.T, database *Store, only ...string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if RowSecurityClasses[name].ClosedLater == "" || len(only) != 0 && !slices.Contains(only, name) {
			continue
		}
		policy, err := rowSecurityPolicySQL(RowSecurityClasses, name)
		if err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, policy)
	}
	changeRow(t, database, `select public.dispatch_equal_request_roles()`)
}

// TestTheSwitchRefusesWhileATableThatNoRequestMayUseIsOpen closes the tables one after the other. Row security goes on
// once the last is closed, whether or not its entry still says why it stood open. A table or view whose class nobody has
// decided counts among them until a request loses its rights there or the class is decided.
func TestTheSwitchRefusesWhileATableThatNoRequestMayUseIsOpen(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `create table public.probe_later (id bigint primary key); create table public.probe_server (id bigint primary key);
		create table public.probe_used (id bigint primary key); create table public.probe_column (id bigint primary key, name text);
		create table public.probe_open (id bigint primary key); create table public.probe_open_unused (id bigint primary key);
		create view public.probe_open_view as select id from public.probe_open; create materialized view public.probe_open_copy as select id from public.probe_open`)
	changeRow(t, database, `grant select, insert, update, delete on public.probe_later, public.probe_server, public.probe_used, public.probe_open to dispatch_app;
		grant select on public.probe_open_copy, public.probe_open_view to dispatch_app`)
	changeRow(t, database, `revoke all on public.probe_column, public.probe_open_unused from dispatch_app; grant select (name) on public.probe_column to dispatch_app`)
	classes := RowSecurityList{
		"probe_later":       {Class: RowSecurityServer, Requests: true, ClosedLater: "a handler counts in it"},
		"probe_server":      {Class: RowSecurityServer},
		"probe_column":      {Class: RowSecurityServer},
		"probe_used":        {Class: RowSecurityServer, Requests: true},
		"probe_dropped":     {Class: RowSecurityServer},
		"probe_open":        {Class: RowSecurityOpen},
		"probe_open_copy":   {Class: RowSecurityOpen, View: true},
		"probe_open_unused": {Class: RowSecurityOpen},
		"probe_open_view":   {Class: RowSecurityOpen, View: true},
		"issues":            {Class: RowSecurityProject},
	}
	probes := slices.Sorted(maps.Keys(classes))
	undecided := []string{"probe_open", "probe_open_copy", "probe_open_view"}
	open := []string{"probe_column", "probe_later", "probe_open", "probe_open_copy", "probe_open_view", "probe_server"}

	decided := maps.Clone(classes)
	decided["probe_open"] = RowSecurityTable{Class: RowSecurityNone}
	decided["probe_open_copy"] = RowSecurityTable{Class: RowSecurityNone, View: true}
	decided["probe_open_view"] = RowSecurityTable{Class: RowSecurityOwned, View: true}
	missing, err := missingConditions(t.Context(), database.Pool, []rowSecurityCondition{tablesLeftOpen(decided)})
	if err != nil {
		t.Fatal(err)
	}
	if named, want := namesIn(missing, probes...), []string{"probe_column", "probe_later", "probe_server"}; !slices.Equal(named, want) {
		t.Errorf("once the classes are decided the switch refuses for %q (%q), want %q", named, missing, want)
	}
	for _, closing := range []string{
		`revoke select (name) on public.probe_column from dispatch_app`,
		`revoke select, insert, update, delete on public.probe_later from dispatch_app`,
		`revoke select, insert, update, delete on public.probe_open from dispatch_app`,
		`revoke select, insert, update, delete on public.probe_open_copy from dispatch_app`,
		`revoke select, insert, update, delete on public.probe_open_view from dispatch_app`,
		`revoke select, insert, update, delete on public.probe_server from dispatch_app`,
	} {
		_, missing, err := database.turnRowSecurityOn(t.Context(), []rowSecurityCondition{tablesLeftOpen(classes)})
		if err != nil {
			t.Fatalf("turn row security on with %q open: %v", open, err)
		}
		if named := namesIn(missing, probes...); !slices.Equal(named, open) {
			t.Errorf("the switch refuses for %q (%q), want %q", named, missing, open)
		}
		if slices.Contains(open, "probe_later") && !slices.ContainsFunc(missing, func(sentence string) bool { return strings.HasSuffix(sentence, "a handler counts in it") }) {
			t.Errorf("the refusal %q does not say why probe_later is open", missing)
		}
		for _, sentence := range missing {
			if says := strings.HasSuffix(sentence, "nobody has decided yet whose rows it holds"); says != (len(namesIn([]string{sentence}, undecided...)) != 0) {
				t.Errorf("the refusal %q says that nobody has decided = %t", sentence, says)
			}
		}
		requireSwitch(t, database, "after a refusal", "off")
		changeRow(t, database, closing)
		open = open[1:]
	}
	if _, missing, err := database.turnRowSecurityOn(t.Context(), []rowSecurityCondition{tablesLeftOpen(classes)}); err != nil || len(missing) != 0 {
		t.Errorf("turning row security on with every such table closed is refused: %q, %v", missing, err)
	}
	requireSwitch(t, database, "with every such table closed", "on")
}

// TestTheReleasedSwitchNamesEachTableItsEntriesLeaveOpen asks through the conditions of the release.
func TestTheReleasedSwitchNamesEachTableItsEntriesLeaveOpen(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	missing, err := missingConditions(t.Context(), database.Pool, rowSecurityConditions)
	if err != nil {
		t.Fatal(err)
	}
	for name, table := range RowSecurityClasses {
		if table.ClosedLater != "" && len(namesIn(missing, name)) == 0 {
			t.Errorf("the entry of %s says that it stands open because %s, and the switch does not name it: close it with a policy and no rights, or take ClosedLater out", name, table.ClosedLater)
		}
	}
}
