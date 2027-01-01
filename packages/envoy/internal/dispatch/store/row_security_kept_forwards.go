package store

import "strings"

const keptDeliveryForwards = "kept_delivery_forwards"

// keptDeliveryForwardsStamp is the stamp of kept_delivery_forwards, which 20261231201248_kept_delivery_forwards_keys makes
// with onePlanSettings in its own text.
const keptDeliveryForwardsStamp = keptDeliveryForwards + "_row_security_stamp()"

// keptDeliveryForwardsKeysMigration is the file that gives kept_delivery_forwards its keys.
const keptDeliveryForwardsKeysMigration = "20261231201248_kept_delivery_forwards_keys"

const keptDeliveryForwardsKeysHead = `-- 20261231201248_kept_delivery_forwards_keys.up.sql: a row of kept_delivery_forwards takes the keys of its post, as a row
-- of kept_delivery_expiries does. The row names a comment or a message, and a reader who may not read that post reads no
-- forward of it.
--
-- The columns have no default: an earlier build does not write the table. A row from before gets its keys from its next
-- write or from the key fill.
--
-- The functions come first, because they lock no table: the stamp of the table, and the functions by which a comment and
-- a message pass their keys on, which now also reach the table. The rest locks kept_delivery_forwards alone, which the
-- outbox writes when it reads a forward notice, so the outbox waits no longer than the lock_timeout. It ends with the
-- table's row security, which 20261229080407_content_policy_other, a file that main holds, does not give it.
set local lock_timeout = '500ms';
`

const keptDeliveryForwardsIndex = `-- A changed post must find its forwards without scanning the forwards of other posts. The table is new in this release,
-- and the outbox writes one row for each forwarded copy.
-- squawk-ignore require-concurrent-index-creation
create index kept_delivery_forwards_post
    on public.kept_delivery_forwards (post_id);
`

// RowSecurityKeptForwardsSQL renders the keys of kept_delivery_forwards: its stamp, the functions of comments and messages
// that pass their keys on to it, its columns, its triggers and its row security.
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
	for _, parent := range []string{"comments", "messages"} {
		propagation, err := classes.propagateSQL(parent, activePropagationTables(classes))
		if err != nil {
			return "", err
		}
		passes, _, _ := strings.Cut(propagation, trigger)
		sql.WriteString(passes)
	}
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
