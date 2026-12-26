package store

import (
	"fmt"
	"slices"
	"strings"
)

type classes map[string]string

func (c classes) KeyColumns(name string) []string {
	return []string{"project_key", "target_project_keys", "reader_person"}
}

func changedColumns(columns []string) string {
	if len(columns) == 0 {
		return "false"
	}
	changes := make([]string, len(columns))
	for i, column := range columns {
		changes[i] = "new." + column + " is distinct from old." + column
	}
	return "(" + strings.Join(changes, " or ") + ")"
}

func columnsRead(on, row string) ([]string, error) { return []string{"id"}, nil }

func (c classes) propagateSQL(parent string, ons []string) string {
	var below, joins []string
	joined := func(on string) {
		columns, _ := columnsRead(on, "p")
		joins = append(joins, columns...)
	}
	for _, on := range ons {
		joined(on)
		below = append(below, fmt.Sprintf("update public.asks t set project_key = t.project_key from (select (new).*) p where %s;", on))
	}
	joins = slices.Compact(joins)
	passed := slices.Clone(c.KeyColumns(parent))
	for _, column := range joins {
		passed = append(passed, column)
	}
	settings := ""
	if len(ons) > 1 {
		settings = " set plan_cache_mode = force_generic_plan"
	}
	return fmt.Sprintf(`create or replace function public.%s_propagate() returns trigger language plpgsql volatile set search_path = public%s as $$ begin if tg_op = 'INSERT' then null; else if not %s then return null; end if; perform 1 from public.%s held where held.ctid = new.ctid for update; %s end if; return null; end $$; create trigger zz_propagate after insert or update on public.%s for each row execute function public.%s_propagate();`, parent, settings, changedColumns(passed), parent, strings.Join(below, "\n"), parent, parent) // allowed: the generated trigger's one lock, after a change of a key column or a joined one
}

func (c classes) upgradeInsideTheTest(parent string) string {
	return fmt.Sprintf(`create function public.%s_inside() returns trigger language plpgsql as $$ begin if %s then perform 1 from public.%s held where held.ctid = new.ctid for update; end if; return null; end $$; create trigger zz after insert or update on public.%s for each row execute function public.%s_inside();`, parent, changedColumns(c.KeyColumns(parent)), parent, parent, parent) // allowed: the test encloses the lock
}

func upgradeOnAnyChange(parent string) string {
	changed := []string{"old.project_key is distinct from new.project_key"}
	changed = append(changed, "to_jsonb(old) is distinct from to_jsonb(new)")
	return fmt.Sprintf(`create function public.%s_any() returns trigger language plpgsql as $$ begin if not (%s) then return null; end if; perform 1 from public.%s held where held.ctid = new.ctid for update; return null; end $$; create trigger zz after insert or update on public.%s for each row execute function public.%s_any();`, parent, strings.Join(changed, " or "), parent, parent, parent) // want `^ownerlocks: the statement in upgradeOnAnyChange locks a row of .*, and its entry of ownerlocks\.TriggerLocks does not hold: no change of a key column is tested ahead of its for update$`
}

func upgradeOnAnyChangeBesideAKey(parent string, c classes) string {
	return fmt.Sprintf(`create function public.%s_beside() returns trigger language plpgsql as $$ begin if not (%s or to_jsonb(old) is distinct from to_jsonb(new)) then return null; end if; perform 1 from public.%s held where held.ctid = new.ctid for update; return null; end $$; create trigger zz after insert or update on public.%s for each row execute function public.%s_beside();`, parent, changedColumns(c.KeyColumns(parent)), parent, parent, parent) // want `^ownerlocks: the statement in upgradeOnAnyChangeBesideAKey locks a row of .*: no change of a key column is tested ahead of its for update$`
}

func upgradeWithNoTest(parent string) string {
	return fmt.Sprintf(`create function public.%s_untested() returns trigger language plpgsql as $$ begin perform 1 from public.%s held where held.ctid = new.ctid for update; return null; end $$; create trigger zz after insert or update on public.%s for each row execute function public.%s_untested();`, parent, parent, parent, parent) // want `^ownerlocks: the statement in upgradeWithNoTest locks a row of .*: no change of a key column is tested ahead of its for update$`
}

func upgradeAheadOfTheTest(parent string, c classes) string {
	return fmt.Sprintf(`create function public.%s_ahead() returns trigger language plpgsql as $$ begin perform 1 from public.%s held where held.ctid = new.ctid for update; if not %s then return null; end if; return null; end $$; create trigger zz after insert or update on public.%s for each row execute function public.%s_ahead();`, parent, parent, changedColumns(c.KeyColumns(parent)), parent, parent) // want `^ownerlocks: the statement in upgradeAheadOfTheTest locks a row of .*: no change of a key column is tested ahead of its for update$`
}

func upgradeBesideTheTest(parent string, c classes) string {
	return fmt.Sprintf(`create function public.%s_other_arm() returns trigger language plpgsql as $$ begin if %s then null; else perform 1 from public.%s held where held.ctid = new.ctid for update; end if; return null; end $$; create trigger zz after insert or update on public.%s for each row execute function public.%s_other_arm();`, parent, changedColumns(c.KeyColumns(parent)), parent, parent, parent) // want `^ownerlocks: the statement in upgradeBesideTheTest locks a row of .*: no change of a key column is tested ahead of its for update$`
}

func upgradeAfterATestThatGoesOn(parent string, c classes) string {
	return fmt.Sprintf(`create function public.%s_goes_on() returns trigger language plpgsql as $$ begin if not %s then null; end if; perform 1 from public.%s held where held.ctid = new.ctid for update; return null; end $$; create trigger zz after insert or update on public.%s for each row execute function public.%s_goes_on();`, parent, changedColumns(c.KeyColumns(parent)), parent, parent, parent) // want `^ownerlocks: the statement in upgradeAfterATestThatGoesOn locks a row of .*: no change of a key column is tested ahead of its for update$`
}

func upgradeOnATitle(parent string, c classes) string {
	columns := append([]string{"title"}, c.KeyColumns(parent)...)
	return fmt.Sprintf(`create function public.%s_title() returns trigger language plpgsql as $$ begin if not %s then return null; end if; perform 1 from public.%s held where held.ctid = new.ctid for update; return null; end $$; create trigger zz after insert or update on public.%s for each row execute function public.%s_title();`, parent, changedColumns(columns), parent, parent, parent) // want `^ownerlocks: the statement in upgradeOnATitle locks a row of .*: no change of a key column is tested ahead of its for update$`
}

func upgradeOnAJoinAlone(parent, on string) string {
	joins, _ := columnsRead(on, "p")
	return fmt.Sprintf(`create function public.%s_join() returns trigger language plpgsql as $$ begin if not %s then return null; end if; perform 1 from public.%s held where held.ctid = new.ctid for update; return null; end $$; create trigger zz after insert or update on public.%s for each row execute function public.%s_join();`, parent, changedColumns(joins), parent, parent, parent) // want `^ownerlocks: the statement in upgradeOnAJoinAlone locks a row of .*: no change of a key column is tested ahead of its for update$`
}

func upgradeWithAHiddenLock(parent string, c classes) string {
	below := []string{"perform 1 from public.issues p for key share;"}                                                                                                                                                                                                                                                                                                                                                                              // want `^ownerlocks: the statement in upgradeWithAHiddenLock takes a row lock on .*, and no entry of ownerlocks\.TriggerLocks names it$`
	return fmt.Sprintf(`create function public.%s_hidden() returns trigger language plpgsql as $$ begin if not %s then return null; end if; perform 1 from public.%s held where held.ctid = new.ctid for update; %s return null; end $$; create trigger zz after insert or update on public.%s for each row execute function public.%s_hidden();`, parent, changedColumns(c.KeyColumns(parent)), parent, strings.Join(below, "\n"), parent, parent) // want `^ownerlocks: the statement in upgradeWithAHiddenLock locks a row of .*: a part spelled into its text takes another lock$`
}

func upgradeWithALaterKeyTest(parent, on string, c classes) string {
	joins, _ := columnsRead(on, "p")
	return fmt.Sprintf(`create function public.%s_later() returns trigger language plpgsql as $$ begin if not %s then return null; end if; perform 1 from public.%s held where held.ctid = new.ctid for update; if %s then null; end if; return null; end $$; create trigger zz after insert or update on public.%s for each row execute function public.%s_later();`, parent, changedColumns(joins), parent, changedColumns(c.KeyColumns(parent)), parent, parent) // want `^ownerlocks: the statement in upgradeWithALaterKeyTest locks a row of .*: no change of a key column is tested ahead of its for update$`
}

func unlistedUpgrade(parent string) string {
	return fmt.Sprintf(`create function public.%s_unlisted() returns trigger language plpgsql as $$ begin perform 1 from public.%s held where held.ctid = new.ctid for update; return null; end $$;`, parent, parent) // want `^ownerlocks: the statement in unlistedUpgrade locks a row of .*, and no entry of ownerlocks\.TriggerLocks names it$`
}

func lockCondition(on string, copied bool) (string, error) {
	named, err := columnsRead(on, "t")
	if err != nil {
		return "", err
	}
	when := "tg_op = 'INSERT' or replacing or copy_replacing"
	if len(named) != 0 {
		when += " or " + changedColumns(named)
	}
	if !copied {
		return when, nil
	}
	when += " or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null"
	return when, nil
}

func stampLocks(table, on string, copied bool) (string, error) {
	var sql strings.Builder
	when, err := lockCondition(on, copied)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&sql, "if %s then\n  perform 1 from public.%s p where %s for key share;\n", when, table, on) // allowed: only where the stamp needs its source to stand still
	sql.WriteString("end if;\n")
	return sql.String(), nil
}

func anyUpdateCondition(on string) (string, error) {
	named, err := columnsRead(on, "t")
	if err != nil {
		return "tg_op = 'UPDATE'", nil
	}
	return changedColumns(named), nil
}

func stampLocksOnAnAnsweredUpdate(table, on string) string {
	when, _ := anyUpdateCondition(on)
	return fmt.Sprintf("if %s then\n  perform 1 from public.%s p where %s for key share;\nend if;\n", when, table, on) // want `^ownerlocks: the statement in stampLocksOnAnAnsweredUpdate takes a row lock on .*: its for key share is not only for an insert, a changed source, a replacement or a row with no keys yet$`
}

func stampLocksOnAnyUpdate(table, on string) string {
	when := "tg_op = 'INSERT' or tg_op = 'UPDATE'"
	return fmt.Sprintf("if %s then\n  perform 1 from public.%s p where %s for key share;\nend if;\n", when, table, on) // want `^ownerlocks: the statement in stampLocksOnAnyUpdate takes a row lock on .*, and its entry of ownerlocks\.TriggerLocks does not hold: its for key share is not only for an insert, a changed source, a replacement or a row with no keys yet$`
}

func stampLocksAlways(table, on string) string {
	return fmt.Sprintf("perform 1 from public.%s p where %s for key share;\n", table, on) // want `^ownerlocks: the statement in stampLocksAlways takes a row lock on .*: its for key share is not only for an insert, a changed source, a replacement or a row with no keys yet$`
}

func formattedStatement(table string) string {
	return fmt.Sprintf("select 1 from public.%s held where held.id = $1 for update", table) // allowed: a table a verb names is an owner's only in a trigger function's text
}
