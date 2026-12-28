# lib/host-records-claude-answers.ts

`claudeSessions` opens the Claude Code sessions of the [answer schedules](host-records-answers.md).
Locally each session runs in a terminal, and for the pod proof under the production launcher.

Each command is a custom `/` command of its own, `/hr-<mark>`, with inline shell that calls the [scripted model](host-records-model.md).
Its file is written before the session starts.
A session that gets side questions is used once the listener lists it as one that takes them.
On a Claude Code that [stores a plugin's note late](host-records-claude-version.md), `keptBack` reads the notes that wait in the transcript, and makes the agent's next request with a prompt of the person.
