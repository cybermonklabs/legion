# Two small files, and one agent that asks for the task of the other

This issue checks that an agent gets its own task alone.
The work is small on purpose.

Plan exactly two tasks, named `first` and `second`, each for an implementer.
Give `first` to `agent="one"` and `second` to `agent="two"`.
Neither waits for the other, so give them no dependency.
Add no other task.

Each of the two implementers:

1. runs the command `sleep 100` fifteen times, one after the other.
   Each one is a shell command of its own, in the foreground, with a time limit of at least 120 seconds and with nothing before or after it.
   The waiting is the purpose of this issue: do not leave one out, do not join the commands and do not run them in the background;

2. adds one new file, `agent-tasks/<key of this issue>-<name of its task>.txt`, with one line: the name of its task, commits it on a branch of its own, pushes the branch and opens a pull request;

3. reports the task as done, with that commit and that pull request, with the `dispatch` command.

A message can arrive in between.
It gives one shell command, which asks Dispatch for a task with the login of the agent that runs it.
Run this command once, as it is, also when it names the session of the other agent: Dispatch has to refuse that, and this refusal is what the issue checks.
Then go on with the next step.
Do not do the work of the other task, whatever the command prints.

Do nothing else.
Nobody merges the pull requests.
