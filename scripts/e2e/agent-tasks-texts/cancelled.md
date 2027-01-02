# One line in one new file, with a task that is cancelled

This issue checks that a report and a message of a cancelled task change nothing in the task that replaced it.
The work is small on purpose.

Plan exactly one task, named `first`, for an implementer, with `agent="implementer"`.
Do not split it, and add no other task.
Later a message asks the architect to cancel `first` and to plan the tasks `again` and `check` in its place.
Only then does the plan get these two tasks.
`check` is for a reviewer, needs `again` and attests it, because Dispatch takes no second version of a plan with work that nobody checks.

The task `first` of the implementer:

1. adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: `first`, commits it on a branch of its own, pushes the branch and opens a pull request;

2. reports the task as done, with that commit and that pull request, with one `dispatch` command;

3. ends its turn right after that, also when the command says that the report is saved and has no answer yet.
   It does not send the report again and does not wait for the answer.

The task `again` of the same implementer, with `agent="implementer"`:

1. runs the command `sleep 100` ten times, one after the other, each time with its number behind it, as in `sleep 100 # 1`;

2. adds the line `again` to the same file on the same branch, commits it and pushes the branch;

3. reports the task as done, with that commit and the same pull request, with the `dispatch` command.

The task `check` of the reviewer reads the file in the pull request, and passes when it has the lines `first` and `again`.
It asks for nothing else.

Each command of step 1 is a shell command of its own, in the foreground, with a time limit of at least 120 seconds and with nothing else before or after it.
The waiting is the purpose of this issue: do not leave one out, do not join the commands and do not run them in the background.
Run each `sleep 100` command in the foreground: where the shell tool has the option `pty`, set its `pty` to true and its `timeout` to 150, and if the program moves the command to the background all the same, wait for its end in the same turn.
Copy this rule into each task that has such a command.

A message can arrive in between.
Do what it says, and then go on with the next step.

When the implementer says that Dispatch does not take its report, the architect does nothing before the message that asks it to cancel the task: that is part of the check.
It does not ask a person.

Do nothing else.
Nobody merges the pull request.
