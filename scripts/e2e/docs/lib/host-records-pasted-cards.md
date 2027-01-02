# lib/host-records-pasted-cards.ts

`pastedCards` is the `upgrade/pasted-card` schedule of the [relay proof](../host-records-relay.md) for Claude Code.
A person posts a text that is only a pasted card, on the base release, and the card's own message comes after the upgrade.

A second session on the base release is shown two messages, so the schedule pastes cards as that release writes them.
The person then posts each card to the session under test:

- The first post comes during a running turn.
  Its row says nothing of a person, and the base release's `turns/<session>.json` names it.
  On a Claude Code that [takes a plugin's prompt in a turn](host-records-claude-version.md) a base release can write the post as such a prompt, whose row says `asUser` too.

- The second post comes to the idle terminal.
  Its row says `asUser`, and the schedule takes its entry out of that file while the host is stopped, as an older entry falls out of the file's limit.

The schedule fails if the base release leaves other rows or another file than these.

Under the head the message of each card must show once beside the person's post.
It must not show again when it comes once more after a restart.

A head that knows a person's post by only one of the two signs takes the other post for the real card, and that card's message never shows.
`pasted-cards.jsonl` holds which sign each post had.
