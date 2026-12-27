# Release 1's mapping migrations

`release1-mapping-migrations-34daf9c6.tar.gz` holds 71 forward migrations and their 71 rollback scripts, from `20261224170000_comments_direct_posts` to `20261224170110_moved_posts_copy`.
They are the migrations that release 1 of the move from messages to comments adds to this tree's, and `34daf9c6` is the commit of release 1's branch that they were read from.
The archive is the supplier's file, byte for byte: its SHA-256 is `2aeb7f5e15fde443ed380005f9175c07c7cd56ad5220e542572a7983f71c10b3`, and `base_attempt_identity_test.go` refuses a file with another sum.

It is a test fixture alone: no server, command or migration set reads it, and release 1's own files are the source of its text.
A later text of these migrations replaces the archive, its name and the sum in the test together.

The test applies each migration through Dispatch's own runner (`store.MigrateVersions`), so one marked `-- pgmigrate:non-transactional` runs outside a transaction and every other runs in one of its own.
It holds back `20261224170109_mirror_carry_arm` from the template, and each test runs that migration at the point where it needs the mapping active.
The migrations create `validate_comment_attempt_pair` and `validate_message_attempt_pair` and attach neither, so the test attaches both as `before insert or update` triggers on `comment_deliveries` and `message_deliveries`.
