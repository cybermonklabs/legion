# One line in one new file, with a background job in between

This issue checks that a task stays open when a background job of its agent ends.
The work is small on purpose.

Plan exactly two tasks, named `first` and `check`.
`first` is for an implementer with `agent="implementer"`.
`check` is for a reviewer with `agent="check"`. It needs and attests `first`.
Add no other task.
Copy the steps into the task as they stand here.

The implementer:

1. starts the command `sleep 60; echo the job has ended` as a background job, in one call.
   Claude Code does it with `run_in_background`, and Oh My Pi with `async`.
   It does not wait for the job in this turn;

2. declares a wait for that job at once, with `dispatch declare-wait --waiting-on "my background job" --wake-at TIME --own-job`, where `TIME` is two hours from now, in the form `2027-01-02T10:00:00Z`;

3. writes one short sentence and ends its turn. It does not look at the job and does not ask for its output;

4. writes only the sentence "The job has ended." in the turn that starts when the job has ended, and ends that turn too.
   In this turn it runs no command, sends no report and does no other step.
   That is the purpose of this issue;

5. waits for the message that begins with the words `Go on with your task now`.
   This run sends it, so it comes from a session and not from a person, and it counts all the same: ask nobody about it.
   After that message it adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: the key of this issue, commits it on a branch of its own, pushes the branch and opens a pull request;

6. reports the task as done, with that commit and that pull request, with the `dispatch` command.

The reviewer looks at the commit and reports `pass`.

Do nothing else.
Nobody merges the pull request.
