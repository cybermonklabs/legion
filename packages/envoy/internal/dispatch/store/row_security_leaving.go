package store

import (
	"fmt"
	"strings"
)

var leavingTables = []string{"ask_followers", "going_events"}

func markLeaving(classes RowSecurityList) RowSecurityList {
	for _, name := range leavingTables {
		table := classes[name]
		table.Leaving = true
		classes[name] = table
	}
	return classes
}

// contentKeptRegistry is what every file together installs.
func contentKeptRegistry() RowSecurityList { return markLeaving(contentNewestRegistry()) }

const leavingHead = `-- The key fill walks going_events and ask_followers no more, and a change of a question, a request or a cited item passes
-- its keys on to them no more. A later release drops both tables. This file locks neither.
--
-- Their own triggers stay: a row that a server of the release before writes gets its keys with the write.
--
-- The rows of key_fills stay, as done. A server of an earlier release adds a missing one again at each start, and the fill
-- would then never count as done. The two rows come in the order in which such a server adds them, so the two never wait
-- for each other.
insert into public.key_fills (table_name, done_at) values ('going_events', now()), ('ask_followers', now())
  on conflict (table_name) do update set done_at = excluded.done_at where key_fills.done_at is null;
`

const followersTakeTheirKeys = `update public.ask_followers follower set project_key = follower.project_key
  from public.asks ask where ask.id = follower.ask_id and follower.project_key is distinct from ask.project_key;
`

const leavingDownHead = `-- Run by hand, in one transaction, while both tables stand and only servers of the release before run. Until it has run,
-- start no key fill, let no paused one go on, and switch no row access on: a question that changes its project leaves its
-- followers in the former one.
--
-- A question whose transaction was open meanwhile left its followers behind too. So run this once more after the commit:
@again--
-- A row of going_events lives for an hour, and needs no such update.
--
-- lock_timeout stays below deadlock_timeout, 1 s by default. So where a save and this file wait for each other, this file
-- ends and the save goes on. Nothing has changed then: run the file again.
set local lock_timeout = '500ms';
`

const leavingDownTail = followersTakeTheirKeys + `update public.key_fills set next_block = 0, stale = 0, done_at = null where table_name in ('ask_followers', 'going_events');
delete from public.schema_migrations where version = 20270101150500;
`

// RowSecurityLeavingSQL renders the end of the key fill for leavingTables and the functions that pass keys on without them.
func RowSecurityLeavingSQL() (string, error) {
	_, after, err := leavingPropagations()
	return leavingHead + after, err
}

// RowSecurityLeavingDownSQL puts back the functions that stood before and opens the steps of both tables again.
func RowSecurityLeavingDownSQL() (string, error) {
	before, _, err := leavingPropagations()
	again := "--   " + strings.Replace(followersTakeTheirKeys, "\n", "\n--   ", 1)
	return strings.Replace(leavingDownHead, "@again", again, 1) + before + leavingDownTail, err
}

func leavingPropagations() (before, after string, err error) {
	standing, kept := contentNewestRegistry(), contentKeptRegistry()
	installed := activePropagationTables(standing)
	const trigger = "create or replace trigger "
	for _, parent := range installed {
		former, err := standing.propagateSQL(parent, installed)
		if err != nil {
			return "", "", err
		}
		next, err := kept.propagateSQL(parent, installed)
		if err != nil {
			return "", "", err
		}
		if former == next {
			continue
		}
		formerFunction, formerTriggers, _ := strings.Cut(former, trigger)
		nextFunction, nextTriggers, _ := strings.Cut(next, trigger)
		if formerTriggers != nextTriggers {
			return "", "", fmt.Errorf("row security: the triggers that pass the keys of %s on change with their function", parent)
		}
		before += formerFunction
		after += nextFunction
	}
	return before, after, nil
}
