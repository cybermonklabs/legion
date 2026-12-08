# Fork contributions: posting a comment or a review

Read this before the route posts a comment or a review on a pull request, and when a fork record holds an open `pending` line.
The steps are those of `skill://legion-controller/references/fork-contributions.md`.
The purposes and the forms of the lines are in `skill://legion-controller/references/fork-contributions-record.md`.

## One write

1. Count the change's `pending` lines, as "The cap" says.
   At the cap, post nothing.

2. Write the `pending` line on the fork record.

3. Send the POST with `legion gh-journal curl` under `GITHUB_WRITE`, as `skill://legion-controller/references/fork-contributions-steps.md` says.
   A turn that stops after the POST and before step 4 can leave one more copy of the body on the pull request.
   Each such stop can add one copy, and no more, while the change is under its cap.

4. When GitHub answers with the comment or the review that it made, write the outcome line of the purpose: `decision`, `notice` or `verdict`.

A `pending` line is open until an outcome line or a `superseded` line names its `id`.
One such line closes every `pending` line of that `id`.

## An open pending line

An open `pending` line is no decision, and the pull request stays due.
At the next turn past the spacing, decide the pull request again from GitHub's current state, by the same steps.
Do this before you use a stored body.
That decision gives the purpose, the conditions and the drill key that apply now, at the current head, base, state and runs.
Compare it with the `pending` line:

- **All the same:** retry that write.
  Under the cap, write the same `pending` line again, with the same `id` and body.
  Then post the stored body, unchanged, by step 3 of "One write", and write the outcome line of that answer.
  The first POST can have landed, so two copies of the same approved text can stand.
  Delete neither.

- **A field changed, or the write no longer applies:** write `superseded`, and post nothing of the stored body.
  Then decide the current state as a new write, with a new `id`.

An open `pending` line of purpose `verdict`, its condition `verdict-owed`, holds the reviewer's approved verdict.
Its retry posts that body and commissions no new reviewer task.
The head needs a new technical review only when no such line is open to retry: none was written, a `superseded` line closed it, or its `verdict` line names a public object that step 14 found missing or not matching.

Read no comment list to find a copy that landed.
This protocol adds no request class and no tolerance, and "The cap" counts the existing cap.

## The cap

A change is one head in one context: the head, state, base, draft or ready, and owner's decision that a `seen` line of the fork record holds.
A new change starts only when the pull request shows another of these and a new `seen` line records it.
A new unit, a retry, another purpose, or a new time or read time starts none.

A change gets at most 3 comment or review POSTs, across every unit and every recovery (`skill://legion-controller/references/fork-contributions-bounds.md#caps`).
Count the `pending` lines that the fork record holds for the change, from its first `seen` line on.
Count each line, a repeated one included, and not each distinct `id`.
Each one counts as a POST that may have landed, also when the turn stopped before GitHub answered.
Every purpose counts: `decision`, `notice` and `verdict`.

At 3 such lines, post nothing more for that change, even when a decision or a review is still owed:

- Send a finding to the brief's destination that names the change, its `pending` lines and the work still owed.

- Write no outcome line that GitHub did not give: each open `pending` line stays open.
  The decision or the review stays owed, or unknown where a POST may have landed.

A new change starts a count of its own.

Each attempt made again still counts in the bound's `I_h`.
