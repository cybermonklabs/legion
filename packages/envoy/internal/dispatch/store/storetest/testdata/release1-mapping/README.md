# Release 1's mapping migrations

`release1-mapping-migrations-b67f8769.tar.gz` holds 72 forward migrations and their 72 rollback scripts: `20261224165958_comments_send_key_form`, and each one from `20261224170000_comments_direct_posts` to `20261224170110_moved_posts_copy`.
They are the migrations that release 1 of the move from messages to comments adds to this tree's, read by name from its branch at commit `b67f876929809c4255a89e989802181233a8b6ca`.
The archive leaves out one migration of that range, `20261224165959_delivery_intents_comment_relay_first_tried_at`: only release 1's own relay reads its column, and no other migration here names it.
The archive's SHA-256 is `61af687b98f6004f53d85813ba089ab73945fde1001e79998985edc2e8c6912f`, and `release1_mapping.go` refuses one with another sum.

`git archive` of those paths at that commit, compressed by `gzip -n -9`, makes the archive again.

It is a test fixture alone: no server, command or migration set reads it, and release 1's own files are the source of its text.
A later text of these migrations replaces the archive, its name and the sum in `release1_mapping.go` together.

`release1_mapping.go` applies each migration through Dispatch's own runner (`store.MigrateVersions`), so one marked `-- pgmigrate:non-transactional` runs outside a transaction and every other runs in one of its own.
It holds back `20261224170109_mirror_carry_arm`, which `ArmRelease1Mapping` runs at the point where a test needs the mapping active.
It never runs `20261224170103_backlink_counts_comments_triggers`, since this tree's `20261227105000_backlink_counts_comments_triggers` already creates that function and those triggers under the same names, without the one for an insert.
The migrations attach the checks of both attempt pairs themselves, so a test attaches no trigger.
