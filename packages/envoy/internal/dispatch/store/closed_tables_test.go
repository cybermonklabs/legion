package store

import (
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

// TestTheSwitchRefusesWhileATableThatNoRequestMayUseIsOpen closes the tables one after the other. Row security goes on
// once the last is closed, whether or not its entry still says why it stood open.
func TestTheSwitchRefusesWhileATableThatNoRequestMayUseIsOpen(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `create table public.probe_later (id bigint primary key); create table public.probe_server (id bigint primary key);
		create table public.probe_used (id bigint primary key); create table public.probe_column (id bigint primary key, name text)`)
	changeRow(t, database, `grant select, insert, update, delete on public.probe_later, public.probe_server, public.probe_used to dispatch_app`)
	changeRow(t, database, `revoke all on public.probe_column from dispatch_app; grant select (name) on public.probe_column to dispatch_app`)
	classes := RowSecurityList{
		"probe_later":   {Class: RowSecurityServer, Requests: true, ClosedLater: "a handler counts in it"},
		"probe_server":  {Class: RowSecurityServer},
		"probe_column":  {Class: RowSecurityServer},
		"probe_used":    {Class: RowSecurityServer, Requests: true},
		"probe_dropped": {Class: RowSecurityServer},
		"issues":        {Class: RowSecurityProject},
	}
	probes := []string{"issues", "probe_column", "probe_dropped", "probe_later", "probe_server", "probe_used"}
	open := []string{"probe_column", "probe_later", "probe_server"}
	for _, closing := range []string{
		`revoke select (name) on public.probe_column from dispatch_app`,
		`revoke select, insert, update, delete on public.probe_later from dispatch_app`,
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
