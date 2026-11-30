# The steps of an acceptance

Read this when `skill://legion-architect/references/acceptance.md` sends you here; that file states the rule each section here carries out.

## A merge hold

Before every `sign_off`, read the project's merge holds: `dispatch doc-read --project <PROJECT> --artifact merge-holds-md`, `<PROJECT>` the project of the issue's key. A line under `Holds` reads `- <repositories> | <reason> | <end>`. It holds the sign-off when it names the pull request's repository, or `all`, and its end is not past: an end is past only when it is an RFC 3339 time before now, so `until the controller lifts it` and an end of any other form never are. `not found by slug` is no hold. Any other failed read decides nothing: sign off nothing, and end the turn with a WAITING line that names the failed read.

1. While a line holds the sign-off, end the turn with a WAITING line that names the hold, and subscribe to nothing for it.
2. On a `merge-holds-changed` notice, read the document again: wait again while a line holds, else accept.
3. Read the document again before you sign off on any wake.

The controller lifts a hold by deleting its line; send it no message about a hold.

## A check that fails on the base

When the merger holds the merge for a required check that fails on the base too, the change does not fail it, so nothing goes back:

1. Find the issue that tracks the base's failure with `dispatch search`, or file one when none does.
2. Add it to this issue's `blocked_by` links, as `skill://dispatch` says for every wait; `dispatch issue-update --blocked-by` replaces the whole list, so read the list first.
3. Once the base's fix lands, tell the merger on its role topic, so it merges the base forward and the check runs on the fixed base.
