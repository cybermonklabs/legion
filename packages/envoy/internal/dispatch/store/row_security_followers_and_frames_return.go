//go:build testhooks

package store

import "strings"

const followersTakeTheirKeys = `update public.ask_followers follower set project_key = follower.project_key
  from public.asks ask where ask.id = follower.ask_id and follower.project_key is distinct from ask.project_key;
`

const followersAndFramesReturnHead = `-- Run by hand, in one transaction, while both tables stand and only servers of the release before run. Until it has run,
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

// RowSecurityFollowersAndFramesReturnSQL renders the down file of the migration with which ask_followers and going_events
// leave the key fill: the functions that stood before it, and the steps of both tables open again.
func RowSecurityFollowersAndFramesReturnSQL() (string, error) {
	migration := RowSecurityClasses["ask_followers"].Leaving
	version, _, _ := strings.Cut(migration, "_")
	changed, err := changedStatements(contentLeftThrough(RowSecurityClasses, migration), contentLeftThrough(RowSecurityClasses, version))
	again := "--   " + strings.Replace(followersTakeTheirKeys, "\n", "\n--   ", 1)
	return strings.Replace(followersAndFramesReturnHead, "@again", again, 1) + changed + followersTakeTheirKeys +
		`update public.key_fills set next_block = 0, stale = 0, done_at = null where table_name in ('ask_followers', 'going_events');
delete from public.schema_migrations where version = ` + version + ";\n", err
}
