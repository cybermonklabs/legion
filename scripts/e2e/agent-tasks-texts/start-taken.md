# One line in one new file, after a task that is cancelled while its agent works

This issue checks what an agent hears when its task is taken from it.
The work is small on purpose.

Plan exactly two tasks, named `first` and `check`.
`first` is for an implementer with `agent="one"`.
`check` is for a reviewer with `agent="check"`. It needs and attests `first`.
Add no other task.
Later a message asks the architect to cancel `first` and to plan the task `again` in its place.
Only then does the plan get that task, and `check` then needs and attests `again`.

The task `first` of the implementer `one` is this command, ten times, one after the other:

```sh
log=$XDG_STATE_HOME/start-taken.log; n=0; while [ $n -lt 120 ]; do at=$(date +%s); said=$(dispatch task start 2>&1 >/dev/null); code=$?; printf '%s\t%s\t%s\n' "$at" "$code" "$(printf %s "$said" | tr '\n\t' '  ')" >>"$log"; sleep 1; n=$((n+1)); done
```

Each time it is a shell command of its own, without a change, with a time limit of 10 minutes (600000 ms in Claude Code, 600 seconds in Oh My Pi).
Run it in the foreground: where the shell tool has the option `pty`, set its `pty` to true, and if the program moves the command to the background all the same, wait for its end in the same turn.
It asks Dispatch for the task every few seconds and writes the answers into a file.
That is the whole task: it makes no file in the repository and no pull request.
When the tool ends the command at its time limit, that counts as one time.
After the tenth time, the implementer `one` reports the task as done, with the `dispatch` command.
Copy the command and these sentences into the task without a change.

The task `again` is for another implementer, with `agent="two"`:

1. it adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: `again`, commits it on a branch of its own, pushes the branch and opens a pull request;

2. it reports the task as done, with that commit and that pull request, with the `dispatch` command.

The reviewer looks at the commit and reports `pass`.

Until the message comes, the architect does nothing.
It does not ask a person.

Do nothing else.
Nobody merges the pull request.
