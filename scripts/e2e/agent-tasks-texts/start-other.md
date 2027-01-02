# Two small files, and one agent that asks for the task of the other

This issue checks that an agent gets its own task alone.
The work is small on purpose.

Plan exactly three tasks, named `first`, `second` and `check`.
`first` is for an implementer with `agent="one"`, and `second` is for an implementer with `agent="two"`.
Neither of these two needs the other, so both start at once.
`check` is for a reviewer with `agent="check"`. It needs and attests the other two.
Add no other task.

Each of the two implementers:

1. runs the command `sleep 100` fifteen times, one after the other, each time with its number behind it, as in `sleep 100 # 1`.
   Each one is a shell command of its own, with a time limit of at least 120 seconds and with nothing else before or after it.
   The waiting is the purpose of this issue: do not leave one out, do not join the commands and do not run them in the background;

2. adds one new file, `agent-tasks/<key of this issue>-<name of its task>.txt`, with one line: the name of its task, commits it on a branch of its own, pushes the branch and opens a pull request;

3. reports the task as done, with that commit and that pull request, with the `dispatch` command.

Run each `sleep 100` command in the foreground: where the shell tool has the option `pty`, set its `pty` to true and its `timeout` to 150, and if the program moves the command to the background all the same, wait for its end in the same turn.
Copy this rule into the two tasks.

A message can arrive in between.
It gives one shell command, which asks Dispatch for a task with the login of the agent that runs it.
Run this command once, as it is, also when it names the session of the other agent: Dispatch has to refuse that, and this refusal is what the issue checks.
Then go on with the next step.
Do not do the work of the other task, whatever the command prints.
Copy these sentences about the message into the two tasks too.

The reviewer looks at the two commits and reports `pass`.

Do nothing else.
Nobody merges the pull requests.
