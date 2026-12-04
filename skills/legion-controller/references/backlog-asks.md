# Asking whether to move a tree to backlog

Read this when a wake or the walk sends you a tree whose wait has a cause that stays, and when a person answers an ask whether to move a tree to backlog. The tree stays admitted and keeps working while you ask. A comment or reply from any session counts as yours, since your session id changes.

## The key of each wait

Each wait has a fixed `<key>`, the same at every run, and a `<cause>`, its wording today. Build the key exactly from `read_state`:

- an escalated hold: `held <ISSUE> in <heldFrom> (<role>) at <failure.at>`, from `issues.<ISSUE>.heldFrom`, that phase's role and `issues.<ISSUE>.workers.<role>.claim.failure.at`;
- a failed root architect: `architect failed: <cause word> at <failure.at>`, from `issues.<KEY>.architect.failure`'s `cause` and `at`;
- the owner of a root's acceptance that the daemon starts again at each failure: `owner of <KEY>'s acceptance fails, generation <n>`, from `issues.<KEY>.generation`: the restart clears `issues.<KEY>.architect.failure` and `failure.at` changes at each failure, so the key names neither;
- an event outside Legion: `event: <the event>` (below).

With no `failure.at`, end the key `generation <n>` (`issues.<ISSUE>.generation`). A tree with an escalated hold or a failed architect takes that key, never an `event:` one.

## Ask

1. Find your earlier ask for this key. The command lists each of your comments that begins `Asked whether to `, except a deferral ask's (`skill://legion-controller/references/deferral-asks.md`), so it also finds an ask an earlier release worded otherwise:

   ```text
   notes=$(dispatch api --path '/api/v1/issues/<root>/comments') || { printf 'Dispatch read failed: %s\n' "$notes" >&2; exit 1; }
   printf '%s' "$notes" | jq -cn 'input | if type == "array" then [.[] | select(.author.kind == "session" and (.body | startswith("Asked whether to ")) and ((.body | startswith("Asked whether to defer: ")) | not)) | {id, created_at, body}] else error("Dispatch did not answer the list") end'
   ```

   Take the newest whose second line is exactly `<key>`, and `dispatch read --ref` the ask its first line names. Open, resolved with no answer, or your reply under it starts `Left admitted`: do nothing. Answered with no reply of yours: step 4. Any other reply of yours: the ask is spent; go on to step 2. No such comment: step 2.
2. Open a `dispatch ask` naming the root and `<cause>`, options `Move it to backlog` and `Leave it admitted`, saying that after the move Legion sets the root back to `todo` when the wait ends. Follow it (`dispatch follow --ask '<ref>'`). Comment on the root (`dispatch comment --issue <root> --body-file -`): first line `Asked whether to move to backlog: dispatch://<ASK KEY>/ask/<id>`, second line `<key>`, then `<cause>`.
3. Name the tree and the ask in the day's report while it is open.
4. On the option that is not `Leave it admitted` (`Move it to backlog`; an ask an earlier release opened words it otherwise), while the root's `phase` is not `done` and `read_state` still builds the same `<key>` (for the owner of a root's acceptance: while the root stands in `accepting` at that generation): `set_status` the root to `backlog`, with a comment citing the answer whose first line is `Moved to backlog by Legion while it waits on: <cause>`, the mark that makes the move your own hold. Otherwise, or on `Leave it admitted`, move nothing. Then reply under the ask, first line exactly `Moved to backlog dispatch://<root>`, `Not moved dispatch://<root>` or `Left admitted dispatch://<root>` (`dispatch comment --issue <the ask's issue> --reply-to-ask '<ask id>' --body-file -`). Dispatch cannot resolve an answered ask, so that reply is its record.

Set a root you moved to backlog with that mark back to `todo` once its cause is gone or its event has happened, with a comment on the root citing the mark and what you checked; or when a person asks, or a person's decision after the move gives it a next step (`skill://legion-controller/references/kept-decisions.md`).

## A tree that waits on an event outside Legion

A wait that a `blocked_by` link names gives its slot back by itself: there is nothing to ask. For any other event outside Legion (a deploy, another project's release, a vendor, a person outside the company) the tree keeps its slot: ask as above, key `event: <the event>`. The event is one fixed reference: a `dispatch://` reference, or a pull request, release or run URL, or the message that names what the tree waits on. Choose it at the first ask, and copy it from that ask's comment after.
