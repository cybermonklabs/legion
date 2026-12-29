# lib/host-records-pi-cannot-tell-saves.ts

Three schedules of the [relay proof](../host-records-relay.md) with an Oh My Pi that lacks `flushSyncThenConfirm()`, the function that tells when a line is saved.
The program is the pinned one, and an [extension that loads first](host-records-pi-older-build.md) takes that function away before the plugin looks for it.
Each start that should lack it must say in the evidence that the function was there and is gone.
The plugin must say in the program's log once for each such start that this Oh My Pi cannot tell a save, and never at another start.

`handled/cannot-tell-saves` begins a session on that program.
A session's message, a person's message and a post on a followed topic must each show once and get their answer.
Then the session starts on the same program again, with a post that came while it was down.

`upgrade/over-an-older-build` and `upgrade/over-an-older-build-on-the-database` need `--base`.
The second keeps the journal in PostgreSQL, with one program at a time for a session.
One session goes through three programs:

1. The base release's plugin follows a topic and handles four messages.

2. The candidate's plugin starts on the Oh My Pi without the function, and handles one more message of a person.

3. The candidate's plugin starts on the pinned Oh My Pi.

A post waits on the topic before the second and the third start.
It must show once, and the session must follow the topic after each.
No message that showed before may show again when it comes once more.

**The 73 hours:** no clock changes, and nothing waits.
While the session is stopped before the third start, `age` in [`host-records-pi-handled.ts`](host-records-pi-handled.md) moves the times in the journal back, in each line and each record of a message.
The first three messages become 73 hours older and the others 71, as in `handled/later-attempts`.
Then a person sends three messages again:

- One that the base release showed 71 hours ago, and one that the candidate showed on the second program 71 hours ago.
  Neither may show again.

- One that the base release showed 73 hours ago.
  It must show again, which also proves that the times did move.

**Controls:** a build that takes no follows from the base release loses the post before the second start.
A build that reads neither its records nor the conversation shows an earlier message again.
