**Outcome:** One row holds how far a person read each conversation with an agent and whether they dismissed it, and a reply of the agent that they missed stays unread when they read a later one. Two cases mark a reply as read unseen, as before: the person opened the agent's page or cleared the agent at a later time than the reply has, or they answered the agent while the reply was being stored.

**Why:** INFRA-10516 puts a person's marks for each thread in one row of `user_threads`. The dismissal of a conversation stood in a table of its own, and each reply that a person read was a row in another.

**Change:**

- A dismissed conversation stands in `user_threads`, and production's dismissals move there with the migration. The lists, the marks and the counts answer as before.
- A reply that a person reads after one that they have not seen stays unread, until they see it again after the one before. The same holds for a reply after one that the credential of the request hid from them. An unread reply by a second agent holds nothing up, unless it was hidden.
- A reply that is stored late, with an earlier time than one that the person read in its conversation, is unread. The exception is a person who opened the agent's page after that earlier time: that mark covers every reply of the agent up to it, as before.
- The dismissals, the restores and the reads of one person run one after the other, and no two of them end with a deadlock.
- A server of the release before can run beside this one. Triggers carry each dismissal and its end both ways between the older table and `user_threads`. They also put each reply that a person reads here into the older list of read replies. A reply that the older server adds to that list counts as read here too, but moves no time in `user_threads`.

As before, a person's own reply marks each reply of the agent in that conversation as read, also one that is stored while they type. A reply that they send through a personal token marks nothing as read and restores nothing.

**What holds the merge:** the build of #11493 runs alone in production and its copy is done; `PREVIOUS_RELEASE_COMMIT` names that release and both two-build tests passed with it; and the rows of production are saved. INFRA-10516's architect says when. The four cases in which a person sees something new are in [version 12 of INFRA-10505's spec](dispatch://INFRA-10505/spec@v12), which is approved.

**Order of the merges:** this branch holds the commits of #22160, #22997 and #23020, which merge first. Until then their commits show in this diff. To read the change of this pull request, use `git diff dc8756c99f43 <head>`. That diff also shows `0e4f9c2a953` and `811f680d7b8`, two commits that are on `main` already.

**Proven by:** two built servers on one database, the release of #11493 (`1fa43df4aa`) and this change, driven through the API before, across and after the migrations; and the tests of `store`, `marks` and the routes. The runs are under "Verification".

**Not proven:**

- The migrations have not run on a copy of production's rows. The migration compares the two tables and stops where they differ. That each dismissal stands in `user_threads` in production is a check after the merge.
- One pair of writes can still meet beside a server of the release before. That server's own reply locks the post before the person's marks, and this build locks them in the other order. PostgreSQL may then end one of the two writes. Dispatch runs such a write again, three times at most (`MaxWriteAttempts`), and then answers 503. No test forces that pair.

## Contract change census

The contract is what the tables of a person's marks hold. No route, command, event or refusal changes its form. The descriptions of eight operations and one refusal say in new words which replies count as read, and `packages/contracts/schemas/dispatch-openapi*` holds those words.

**`user_threads`** gets the column `agent_session_id`, and `project_key` may be empty. Exactly one of the two stands (`user_threads_project_or_agent`).

| Who | What they do | Change |
|---|---|---|
| `marks.DismissConversations`, `marks.RestoreConversations`, `marks.ReadConversationsSQL` | write the row of a conversation | new; no other Go statement of the server writes one (`TestOnlyMarksWritesItsTables`) |
| The triggers on the two dismissal tables and on `comments` | write it for a server of the release before, and when a reply is stored | new, `20270102062005` |
| The lists, counts and marks of conversations (`inbox/inboxsql`, `api/inbox`, `api/core/unread_replies.go`, `api/conversations/direct_posts.go`) | read the dismissal and the time | read `user_threads` instead of the older table |
| The reads of the other threads | pass over a row without a project | none; #20233 taught them, and `TestEachReadOfThreadsAsksForAPart` lists each one |
| The role `dispatch_reader` | reads tables for reports | gets the right to read the new column |
| The key fill and the access keys | a row takes the keys of its first post | none; proven by `TestAConversationHasTheKeysOfItsFirstPost` |

**`user_agent_thread_dismissed` and `user_agent_comment_thread_dismissed`:** the server reads and writes neither. Triggers keep them for the release before. Both leave the key fill, so a later release can delete them.

**`user_agent_reply_read`:** a trigger writes it, and no Go statement does. Each read of what is unread still asks it, also for the rows that a server of the release before wrote.

Searches: `git grep -nE 'user_agent_((comment_)?thread_dismissed|reply_read)|user_threads'` over this repository, and the code search of GitHub for each of the four names over `cybermonklabs`, `sjawhar` and `theorem-labs`. Outside this repository only two notes of `sami-ctx` name `user_threads`.

**Order of the rollout:** the migrations run before the new server takes traffic, and both builds then run side by side. A return to the release before loses no mark, because the triggers put each dismissal and each read reply into its tables.

## Verification

**Two builds on one database,** the release of #11493 (`1fa43df4aa`) and this change at `d794c8db8b`: both tests ran and passed, no write was refused, and the longest took 596 ms (run `20270102T111315Z-d794c8db8b3e-0ac2` of the remote test runner). CI skips both tests at this head, because the release that `PREVIOUS_RELEASE_COMMIT` names here is older than #11493. The next push names 107.0.0, which holds it.

```
"$LEGION_REMOTE_TEST" --ref <head> --bazel //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test \
  --test-arg '-test.run=ConversationMarks|MarkConversations' --two-builds-previous 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
```

- `TestConversationMarksOfTheReleaseBeforeCrossTheMigration`: the older build leaves marks, this change migrates, and then each build dismisses, restores and reads. A snoozed question, a pinned item, a pinned agent and three threads of an issue stand beside them. After each step both builds give the same answers, and they are the expected ones.
- `TestBothBuildsMarkConversationsAtOnce`: one person marks on both builds while two agents reply. Each write is stored within 3 s, no deadlock occurs, and the older tables equal `user_threads` at the end.
- Control: the same run without the trigger `user_threads_of_conversation_dismissal` fails: the two builds answer different lists of dismissed conversations, and the older table differs from `user_threads` (run `20270102T111513Z-653f97237188-1242`).

**The migration stops on a wrong copy.** `TestACopyThatChangesADismissalStopsTheMigration` changes one dismissal during the copy. With the triggers before the copy, the migration ended without an error and the older table lost the time. Now the copy is compared before a trigger exists, and the migration stops.

**Tests of the packages,** at `0a3763b786`, on the build cluster:

- `store` and the packages that read its files: 50 of 52 targets passed. The two others are repaired here, and pass alone.
- `marks`, `inbox/integration` and the route tests for access, asks, conversations, inbox, issues, legion, requests, rest, routes and sight: 215 of 217 passed. `TestMyRepliesQueriesReadTheirStatesIndex` and `TestTheRequestWritersLocksWaitPastTheRolesDefault` failed through their own fixtures. Both are repaired here and pass.

**Times,** of this change joined with #23020 (`5c5bc78533`), against #23020 alone, one machine, the mean of the medians of two rounds. The limit is 5 ms or 5 percent above 150 ms:

| Page of 50 marks | #23020 | with this change |
|---|---|---|
| A person with 1,230 conversations, 415 of them dismissed and answered later | 1,029 ms | 1,070 ms |
| A person with two conversations of 2,000 answers each that they may not read, one of them dismissed | 973 ms | 1,003 ms |
| A person with 1,230 conversations of mixed kinds | 123 ms | 128 ms |

The whole Inbox of these three takes at most 1.8 percent longer.

- `TestDismissedConversationsMoveIntoThreads` and `TestSnoozesMoveIntoThreads` migrate to the version that they test, not to the newest. So the first one passes with and without the migration of #22848, which adds the column `muted`. Before this repair it failed beside that migration, with `"muted": false` in each row.
- A control for the key fill, at `0321459e1d`: without the field `Leaving` of the two tables, the test that deletes them under a running fill fails with `relation "public.user_agent_comment_thread_dismissed" does not exist`.
- One press of a person with 1,000 conversations, before the join with #23020: 1.8 s to dismiss all, 0.6 s to restore all and 1.4 s to mark all as read. A press may take 3 s.

Checks: `dispatch results --issue INFRA-10516` at `d794c8db8b3e74f79b209bdb73d2169d75255ad0`.
