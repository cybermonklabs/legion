//go:build testhooks

package store

import "strings"

const keptDeliveryForwardsStamp = keptDeliveryForwards + "_row_security_stamp()"

const keptDeliveryForwardsKeysMigration = "20270102123008_kept_delivery_forwards_keys"

const keptDeliveryForwardsKeysHead = `-- 20270102123008_kept_delivery_forwards_keys.up.sql: a row of kept_delivery_forwards takes the keys of its post, as a row
-- of kept_delivery_expiries does. The row names a comment or a message, and a reader who may not read that post reads no
-- forward of it.
--
-- The columns have no default: an earlier build does not write the table. A row from before gets its keys from its next
-- write or from the key fill.
--
-- The stamp of the table comes first, because it locks no table. A comment and a message pass their keys on to the table
-- from 20270102123009_kept_delivery_forwards_passes, since 20270101125500_insert_pass,
-- 20270101140020_direct_post_stamps, 20270102002800_comment_act_tables and
-- 20270102034217_thread_follows_leave_the_key_fill, files that main holds, write their functions again without it. The
-- rest locks kept_delivery_forwards alone, which the outbox writes when it reads a forward notice, so the outbox waits no
-- longer than the lock_timeout. It ends with the table's row security, which 20261229080407_content_policy_other, a file
-- that main holds, does not give it.
set local lock_timeout = '500ms';
`

const keptForwardsPassesMigration = "20270102123009_kept_delivery_forwards_passes"

const keptForwardsPassesHead = `-- 20270102123009_kept_delivery_forwards_passes.up.sql: a comment and a message pass their keys on to their rows of
-- kept_delivery_forwards, which files that main holds leave out of their functions: 20270101125500_insert_pass out of
-- both, and 20270101140020_direct_post_stamps, 20270102002800_comment_act_tables and
-- 20270102034217_thread_follows_leave_the_key_fill out of the comment's. A row of the table is written after its post,
-- so an insert passes nothing on to it, and an update of the post passes the keys on.
-- This changes the text of two functions. It changes no trigger, and it locks no table.
`

const keptForwardsPassesDownHead = `-- Writes the functions by which a comment and a message pass their keys on as files that main holds made them, without
-- kept_delivery_forwards: the comment's as 20270102034217_thread_follows_leave_the_key_fill made it, and the message's
-- as 20270101125500_insert_pass made it.
`

const keptDeliveryForwardsIndex = `-- A changed post must find its forwards without scanning the forwards of other posts. The table is new in this release,
-- and the outbox writes one row for each forwarded copy.
-- squawk-ignore require-concurrent-index-creation
create index kept_delivery_forwards_post
    on public.kept_delivery_forwards (post_id);
`

// RowSecurityKeptForwardsSQL renders the keys of kept_delivery_forwards: its stamp, its columns, its triggers and its row
// security.
func RowSecurityKeptForwardsSQL() (string, error) {
	stamp, err := RowSecurityClasses.stampSQL(keptDeliveryForwards)
	if err != nil {
		return "", err
	}
	const trigger = "create or replace trigger "
	stamps, triggers, _ := strings.Cut(stamp, trigger)
	var sql strings.Builder
	sql.WriteString(keptDeliveryForwardsKeysHead + stamps)
	classes := contentFinalRegistry()
	columns := rowSecurityStoredColumns(RowSecurityClasses, keptDeliveryForwards)
	added := make([]string, 0, len(columns))
	granted := make([]string, 0, len(columns))
	for _, column := range columns {
		added = append(added, "add column "+column.Name+" "+column.Type)
		granted = append(granted, column.Name)
	}
	sql.WriteString("alter table public.kept_delivery_forwards " + strings.Join(added, ", ") + ";\n\n")
	sql.WriteString("do $$\nbegin\n  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then\n" +
		"    grant select (" + strings.Join(granted, ", ") + ") on public.kept_delivery_forwards to dispatch_reader;\n" +
		"  end if;\nend\n$$;\n\n")
	sql.WriteString(keptDeliveryForwardsIndex)
	sql.WriteString(trigger + triggers)
	policy, err := rowSecurityPolicySQL(classes, keptDeliveryForwards)
	if err != nil {
		return "", err
	}
	sql.WriteString(policy)
	return sql.String(), nil
}

func beforeKeptForwards(classes RowSecurityList) RowSecurityList {
	classes[keptDeliveryForwards] = RowSecurityTable{Class: RowSecurityOpen}
	return classes
}

func leavingClasses(migration string) RowSecurityList {
	classes := contentLeftThrough(RowSecurityClasses, migration)
	if migration < keptForwardsPassesMigration {
		return beforeKeptForwards(classes)
	}
	return classes
}

func keptForwardsPasses(classes RowSecurityList) (string, error) {
	var sql strings.Builder
	for _, parent := range []string{"comments", "messages"} {
		propagation, err := classes.propagateSQL(parent, activePropagationTables(classes))
		if err != nil {
			return "", err
		}
		passes, _, _ := strings.Cut(propagation, "create or replace trigger ")
		sql.WriteString(passes)
	}
	return sql.String(), nil
}

// RowSecurityKeptForwardsPassesSQL renders the functions by which a comment and a message pass their keys on, with the
// rows of kept_delivery_forwards among those they reach.
func RowSecurityKeptForwardsPassesSQL() (string, error) {
	sql, err := keptForwardsPasses(contentNewestRegistry())
	return keptForwardsPassesHead + sql, err
}

// RowSecurityKeptForwardsPassesDownSQL renders the same functions without kept_delivery_forwards.
func RowSecurityKeptForwardsPassesDownSQL() (string, error) {
	sql, err := keptForwardsPasses(beforeKeptForwards(contentNewestRegistry()))
	return keptForwardsPassesDownHead + sql, err
}
