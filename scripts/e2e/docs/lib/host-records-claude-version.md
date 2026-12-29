# lib/host-records-claude-version.ts

`claudeInstall` says which package files install a version of Claude Code for the [relay proof](../host-records-relay.md).
Without a version they are the worker's own, in `packages/daemon/docker/claude-code`.
For `--claude-version` they are in `scripts/e2e/testdata/host-records-claude/<version>`.

Each directory has a `package.json` that pins the one version, and a `package-lock.json` with the digest of each archive.
`npm ci --ignore-scripts` in the [stack helper](host-records-stack.md) refuses an archive with another digest.
A version without both files is refused before anything starts.
To add one, make the lock file with `npm install --package-lock-only --ignore-scripts` beside such a `package.json`.

`storesNotesLate` says whether a version writes a plugin's note into the conversation only with the model request that carries it, which holds from 2.1.326 on.
Until then the transcript has a line with the same `rowUuid`, an empty `content` and the words in `heldContent`.

`takesPromptsInATurn` says whether a person's message in a running turn is a prompt that waits for it, which holds from 2.1.333 on.

`isClaudeAtLeast` compares two versions, for the schedules that need a newer Claude Code than the worker's.
