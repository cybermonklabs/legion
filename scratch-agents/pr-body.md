**Outcome:** What a person read, cleared and pinned on an agent stands in one table, `user_agents`, and their Inbox, their agents and their pins show the same as before.

**Why:** INFRA-10516 puts a person's marks in four tables in place of eight. The marks on an agent stand in three of them today: `user_agent_read`, `user_agent_state` and `user_agent_pin`. So a read of one agent's marks joins three tables, and two of the three spell the person's login in different ways.

**Change:**

- The migration `20270102043727` makes `user_agents`, with one row for each person and agent, and copies every mark into it. Where a person has two rows for an agent because their login was written in two spellings, the later time of each mark stays.
- A server of the release before can run beside this one. Triggers carry each mark from the three old tables to the new one and back, and a mark that one build writes stands on the other at once.
- This build reads and writes `user_agents` alone. The package `internal/dispatch/marks` is its only writer, and the test `checks/marks` refuses another one. It also refuses a program file that names an old table.
- The fill of the row-security keys no longer walks the three old tables (migration `LEAVE`). A fill that has begun goes on to its end.
- No route, answer or event changes.
