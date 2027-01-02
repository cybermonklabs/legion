# Trial of the SQL of `talks` (INFRA-10516)

It ran on PostgreSQL 18.7 on 2 January 2027, on the schema of #11493 at `524cf0ae70`. No server ran: these are statements alone.

`LEGION_TEST_PG_DSN` names the test server. `migrate.py <migrations directory> <dsn of an empty database>` makes the schema in about 3 minutes. Name that database `talks_base`. Then `create database talks_new template talks_base`, run `migration.sql` in it, and copy it to `talks_race`.

| File | What it shows | Result |
| --- | --- | --- |
| `migration.sql` | the columns, the index, the triggers and the copy | runs in 0.3 s on an empty table |
| `reads.sql` | each statement of the program, to fit into the Go functions | |
| `keys.sql` | the row security keys of a conversation row, for five kinds of first post | the same as in `user_agent_comment_thread_dismissed` |
| `app.sql` | the same rows as a person in the role `dispatch_app` | reading and writing allow and refuse the same rows as the old table |
| `stmts.sql` | a dismissal: first, again, later, after a restore | the count of new dismissals is right, and both tables are equal |
| `moved.sql` | a message whose comment `message_comments_make` makes after our migration | its dismissal stands in `user_threads` |
| `mirrored.sql` | a late reply that the message bridge makes, with `dispatch.mirroring` on | it is unread, and the dismissal stays. Control: if the function returns at once in that state, as in version 2, the reply counts as read |
| `race.sh <label> [<sql before the run>] [<seconds>]` | both builds at once, 12 connections | 0 deadlocks in 6 runs of 15 to 25 s, and no difference between the tables. The last two had the triggers of version 3, and the last one also the rule of version 4 |
| the same with `update race_mode set alone = false` | control: the person's lock shared | 11 deadlocks in 20 s |
| the same with `update race_mode set roots = false` | control: no lock of the first post | 7 deadlocks in 20 s |
| `order.py <dsn of talks_race>` | a late reply, and a reply that is not committed yet, each with its control | without our rule, a reply counts as read that nobody saw |
| `second.py <dsn of talks_race>` | a second agent writes in the conversation, in seven orders | its older reply is read with a newer one of the first agent, also in the list for the older build. If it wrote last, its reply stays unread |
| `perf.sh`, `reads.py` | the reads on 10,000 conversations, before and after | the same answers, and none slower |
| `markall.sql` | one press on 10,000 conversations | 2.9 s for reading 2,000 of them, 9.2 s for dismissing all 10,000, with the triggers of version 1 |
| `press.sql` with `-v n=2000` or `n=10000` | a dismissal of n unread conversations and their read, in the database of `perf.sh` | 2,000: 2.6 s, and 0.5 s in the release before. 10,000: 9 s and 11 s, and 2.4 s before. Production holds 1,087 dismissals of all people |

`race.sh` writes `w_*.sql`, `out.txt` and `err.txt` beside itself.

Version 2 makes two triggers faster. A change that only comes back from the other table ends before its insert, which would run the stamp of the access keys for nothing, and both keep one plan. A dismissal of 2,000 conversations then takes 1.2 s in place of 2.4 s. The time that is left is the stamp itself (0.3 ms for each row) and the list of read replies.

Version 3 changes `user_agent_comment_thread_dismissed_clear`. It moves only the time, and it does so for a comment of the bridge too. The end of the dismissal reaches `user_threads` through the trigger on the old table.

Version 4 changes statement 3 of `reads.sql` and `reads_of` in `race-setup.sql`: an unread reply of a second agent holds nothing up, and the time never moves past the newest reply that was shown or is in the list.
