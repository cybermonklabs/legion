**Outcome:** What a person marks on a question, an issue, an agent or a conversation stands in one row for each, and Dispatch's lists, counts and pins show the same as before. One thing is new to a person: a reply of an agent that they missed stays unread when they read a later one.

**Why:** INFRA-10516 puts a person's marks in four tables in place of eight. Each read of the Inbox joined the eight, each new mark needed a table of its own, and two of them could hold one person under two spellings of their login.

**Change:**

- **Questions and issues.** A snooze of a question stands in the person's row of `user_threads`, in `snoozed_until`. The items that a person pins on an issue stand in `user_issue_state.pinned_items`.
- **Agents.** What a person read, cleared and pinned on an agent stands in one table, `user_agents`, in place of `user_agent_read`, `user_agent_state` and `user_agent_pin`. Where a login was written in two spellings, the later time of each mark stays.
- **Conversations with agents.** A dismissal, with the replies that it leaves out, and the time up to which the person read stand in the conversation's row of `user_threads`. A reply that a person reads after one that they have not seen stays unread until they have seen both. So does a reply after one that the credential of the request hid from them. A reply that is stored late, with an earlier time than one that they read, is unread.
- **A server of the release before can run beside this one.** Triggers carry each mark between the old places and the new, in both directions and in the transaction of the write.
- **One package writes these tables.** `internal/dispatch/marks` takes the locks in one order, so no two writes of this build end in a deadlock. The test `checks/marks` refuses a write elsewhere.

As before, two cases mark a reply as read unseen: the person opened the agent's page or cleared the agent at a later time than the reply has, or they answered the agent while the reply was being stored. The four cases in which a person sees something new are in [version 12 of INFRA-10505's spec](dispatch://INFRA-10505/spec@v12), which is approved.

**This is one commit for three parts.** Replaces #22997 (snoozes and pinned items). Replaces #23020 (marks on agents). Both close after it.

**Proven by:** two built servers on one database, release 107.0.0 (`856ecea9a76b`) and this change, driven through the API before, across and after the migrations (`c-two-builds`), and the tests of `store`, `marks` and the routes. The runs are under "Verification".

**Not proven:**

- The migrations have not run on a copy of production's rows. The three that copy from one table to another compare both tables, and stop where they differ. The pins move within one row. INFRA-10516's architect saves production's rows before the merge. That every mark stands in its new place there is the check `c-production`, after the merge.
- For a person with 412 agents, the read of all agents takes about 20 ms until PostgreSQL's statistics know them. That is an estimate. For 10,000 agents it was measured: 11.8 s, against 2.7 s before. It ends when autovacuum reads the table.

## The migrations, in their order

Each one that locks a table waits at most 500 ms, and the runner then tries it again.

| Migration | What it does | Lock |
|---|---|---|
| `20270102043727_user_agents` | makes `user_agents`, copies the three older tables, compares both sides, then adds the triggers | SHARE ROW EXCLUSIVE on the three older tables, all at once or none |
| `20270102061500_snoozes_stand_in_user_threads` | adds `snoozed_until`, copies the snoozes, compares, then adds the triggers | ACCESS EXCLUSIVE on `user_threads` and `user_ask_snooze`, both at once or none |
| `20270102061501_user_threads_login_snoozed` | index of a person's snoozes, built concurrently | no write waits |
| `20270102061502_pins_stand_alone` | adds `pinned_items`, copies `dismissed`, then adds the trigger | ACCESS EXCLUSIVE on `user_issue_state` |
| `20270102061503`, `20270102064920`, `20270102084506` | `user_ask_snooze`, the three older tables of agents and the two older tables of dismissals leave the key fill, so a later release can drop them | none |
| `20270102112002_conversations_stand_in_user_threads` | adds `agent_session_id` and `uncovered`; `project_key` may be empty | ACCESS EXCLUSIVE on `user_threads`, which the new constraint reads once |
| `20270102112003`, `20270102112004` | two indexes, built concurrently | no write waits |
| `20270102112005_conversations_agree` | copies the dismissals, compares, then adds the triggers | SHARE ROW EXCLUSIVE on `user_agent_comment_thread_dismissed` and `user_threads`, both at once or none |
| `20270102112006_user_threads_login_thread_in_project` | index of a person's threads without their conversations, built concurrently, so a page of thread marks passes over threads alone | no write waits |

**Order of the rollout:** the migrations run before the new servers take traffic, and both builds then run side by side.

**How to take it back:** deploy release 107.0.0 again, and leave the schema as it is. The triggers have put each mark into the places that 107.0.0 reads, so no mark is lost. That server can then go on writing, and a later move forward finds its marks in the new places.

## Contract change census

The contract is what the tables of a person's marks hold. No route, command, event or refusal changes its form. The descriptions of eight operations and one refusal say in new words which replies count as read, and `packages/contracts/schemas/dispatch-openapi*` holds those words.

| Place | Who writes it now | Who reads it now | Change |
|---|---|---|---|
| `user_threads.snoozed_until` | `marks.Snooze`, `marks.Unsnooze`, the trigger on `user_ask_snooze` | `askrows.SnoozedUnchecked` and its users: the Inbox, the list of marks, the list of agents, the push sender | new |
| `user_threads.agent_session_id`, `uncovered`, and `read_through` and `dismissed_at` of a conversation | `marks.DismissConversations`, `marks.RestoreConversations`, `marks.ReadConversationsSQL`, the triggers on the older table and on `comments` | the lists, counts and marks of conversations in `inbox/inboxsql`, `api/inbox` and `api/conversations` | new |
| The other reads of `user_threads` | | `checks/marks` lists each one | each asks for a part in the thread, or is in the list with its reason |
| `user_issue_state.pinned_items` | `marks.WriteIssueState`, the trigger on the row | `GET /api/v1/me/state`, `PUT /api/v1/me/issues/{key}/state`, `GET /api/v2/me/marks` | new |
| `user_agents` | `marks`, the triggers on the three older tables | `api/inbox`, `api/conversations/direct_posts.go`, `inbox/inboxsql/agents.go` | new |
| `user_ask_snooze`, `user_issue_state.dismissed`, `user_agent_read`, `user_agent_state`, `user_agent_pin`, `user_agent_thread_dismissed`, `user_agent_comment_thread_dismissed` | the release before, and the triggers | the release before | no statement of this build's server names them |
| `user_agent_reply_read` | the release before, and a trigger on `user_threads` | each read of what is unread, for the rows that the release before wrote | each row names the agent of its conversation, also for a reply by a second agent, so the release before does not delete it |
| The role `dispatch_reader` | | reads the tables for reports | gets the right to read the new columns |
| `packages/dispatch/e2e/reset.ts`, `cmd/dispatch-seed`, `store/storetest` | the new places | | changed here |

Searches: `git grep` over this repository for each old and each new name, and GitHub's code search for each old name over `cybermonklabs`, `sjawhar` and `theorem-labs`. In other repositories, two notes of `sami-ctx` name `user_threads`, and one script of `theorem-labs/agent-infra` names the event `user_agent_state.updated`, which stays.

**Two expectations of #22146 change,** each in a test of that pull request:

- `TestADismissalThatLeavesAnAnswerOutEnds` expected two unread replies at its end, and now expects the newer one alone. The person's first dismissal covered the older reply, and what a dismissal covers is read. Before, the count of unread replies and the list of dismissed conversations gave different answers for that reply.
- `TestADismissalCoversTheAnswersThatItsReaderMayRead` ends with a private project that becomes public. It expected all four replies that were hidden from the person to be unread, and now expects the last one alone. INFRA-10505's spec says under "Towards read, after hiding" that such a reply "counts as read if they have read a newer one", and they had for the first three. Where only the person's agent may not read the replies, all four stay unread, as before.

## Verification

@@RUNS@@

The name in brackets is the run on the build cluster.

- **Build, vet and generated files**, at `@@HEAD12@@`: the build, `go vet` with `testhooks` and with `twobuild`, `go generate`, the OpenAPI files, the architecture notes and `./checks/...` pass, and the generator changes no file (`@@GEN@@`).
- **The access rule is asked once for all agents.** `TestTheMarksOfMessagesAndAgentsAreThoseThatTheAccessRulePasses` passes at `9d487d543b6b` (`20270102T121120Z-9d487d543b6b-21fe`). When the program judges the agents one by one, it fails and counts 70 for each of three viewers.

- **No stored reply changes from unread to read.** A dismissal now covers each reply that it does not name. On 2 January at 14:18Z, production on release 107.0.0 held no unread reply that a dismissal covers, for any person.

**Controls.** Each of these fails when the thing that it proves is taken away:

- Without the trigger `user_threads_of_conversation_dismissal`, the two builds answer different lists of dismissed conversations.
- Without the trigger on `user_ask_snooze`, a snooze of the older build is missing in this one.
- Without the trigger `user_agents_from_old_table` on `user_agent_pin`, 7 of the 30 checks of two builds on the marks of agents fail.
- Without the comparison in `20270102043727`, each of ten broken copies goes through. With it, the migration stops at each and leaves the older tables as they were.
- Without the line that names a reply under the agent of its conversation, `TestAReadReplyOfASecondAgentStaysReadOnBothBuilds` fails. Without the rule that a dismissal covers each reply that it does not name, `TestOnlyTheAnswersThatADismissalLeavesOutCountAsUnread` and `TestADismissalThatLeavesAnAnswerOutEnds` fail (`20270102T123918Z-7af5f8c30461-6b56`).
- `TestACopyThatChangesADismissalStopsTheMigration` changes one dismissal during the copy, and the migration stops.
- The test of the two lists of unread replies after a Clear passes at `887b84ebfba3`. It fails when either of the two lists is changed alone (`08ae78690d49`, `5ce3e325afc5`).
- The key fill of the release before stops at `user_ask_snooze`, at `user_issue_state` or at `user_agent_read` when our trigger there names no columns (`TestTheFillOfTheReleaseBeforeEndsPastTheMarks`, `TestTheKeyFillOfTheReleaseBeforeEndsPastAgentMarks`). The triggers of conversations name their columns and also write only a row that differs. Each of the two guards is enough alone. Without both, in either direction, the fill stops and names the other table (`TestTheFillOfTheReleaseBeforeEndsPastConversations`, `20270102T135819Z-0e406cd6ffc2-5e26`). Without the field `Leaving`, the fill fails at a table that a later release drops.
- With `muted: true` in the newer build's mark of a migrated thread, `TestConversationMarksOfTheReleaseBeforeCrossTheMigration` fails (`20270102T131342Z-774c2e95c2c9-6572`).
- Five breaks of the program each fail a test that passes without them (`20270102T134715Z-0e406cd6ffc2-46cd`): a mark takes no lock on the conversations of the agent; two replies of the same time count one by one; a Clear that moved back leaves replies unread; a read by id marks nothing; a second dismissal of the same conversation counts as a change.
- `TestTheStateOfAnAgentLooksOnceForEachConversationOfThePerson` counts the looks for a person's rows: one for each of their conversations, however many replies it has, and none for the conversations of other people. It fails with a look for each reply, with a left join, and with the look before the check of the first post (`@@REPAIR@@`).
- `TestASecondMentionKeepsHowFarThePersonRead` fails when a second mention moves the time up to which the person read.
- With a database that drops the dismissals of one person, `TestBothBuildsMarkConversationsAtOnce` fails: each of the 25 writes of that person's one client finds its mark lost (`20270102T135026Z-4f4528e6a189-5be5`).

**Times.** The limit is 5 ms, or 5 percent where a read takes more than 150 ms. Median, in milliseconds:

@@TIMES@@

- One press that dismisses 1,000 conversations ends within its limit of 3 s (`20270102T130759Z-649392f0880b-1437`).
- 16 writers at once for 30 s on two servers, one of each build, made 6,082 writes of snoozes, pins and comments. None was refused, and the slowest took 0.45 s.
- The median of a snooze on one busy issue went from 0.06 s to 0.10 s, that of a comment from 0.06 s to 0.09 s, and that of a pin from 0.06 s to 0.01 s. A snooze of a question and that person's comment on it now write the same row.

Checks: `dispatch results --issue INFRA-10516` at `@@HEAD@@`.
