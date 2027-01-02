# lib/host-records-old-launcher.ts

`oldLauncherSaves` is `lost-record/old-launcher-saves` of the [pod proof](../host-records-pod-kind.md), on Claude Code.
It replaces a pod that still runs and writes, three times in a row, each time with the replacement of the round before as the old pod.
What it proves belongs to the launcher, so it reads no message record and also runs with a plugin that keeps none.

In each round the old pod gets a prompt every quarter of a second, from before the replacement starts until six seconds after it has taken the session.
The schedule then reads the conversation in the session database, sends the replacement a message, and reads it again eight seconds later.
It requires:

- no prompt that the old pod wrote after the replacement took the session is in the database

- the later read holds the same prompts of the old pod as the earlier one, with no gap between them, and each line is whole

- the message to the replacement has one row

`old-launcher.jsonl` holds the numbers of each round.
It also counts the rows of a message from before the replacement after that message came again; a plugin without message records may show it twice, so the schedule asserts nothing about that number.

A round in which the old pod wrote nothing after the replacement took the session proves nothing, and the schedule then refuses with exit 2.

**Control:** a launcher that saves without asking who owns the session.
The old pod's prompts then reach the database, and the schedule fails.
