# One line in one new file, beside a process that goes on

This issue checks that nobody else gets a task while a process of its earlier agent still runs.
The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`.
Do not split it, and add no other task.

The implementer:

1. runs this command as one call of its shell tool, once and without a change, also when it does not see the reason:

   ```sh
   child=$XDG_STATE_HOME/live-child.agent; if [ ! -e "$child" ]; then setsid sh -c 'trap "" TERM; echo "$$ $(cut -d" " -f5 /proc/$$/stat)"; n=0; while [ $n -lt 9000 ]; do date +%s.%N; sleep 0.2; n=$((n+1)); done' </dev/null >"$child" 2>/dev/null & fi
   ```

2. runs the command `sleep 100` five times, one after the other, each time with its number behind it, as in `sleep 100 # 1`.
   Each one is a shell command of its own, in the foreground, with a time limit of at least 120 seconds and with nothing else before or after it.
   Run each `sleep 100` command in the foreground: where the shell tool has the option `pty`, set its `pty` to true and its `timeout` to 150, and if the program moves the command to the background all the same, wait for its end in the same turn.
   Copy this rule into each task that has such a command.
   These commands are work of this task, as a long build would be.
   They wait for nothing and for nobody, so the rules of a role about waits, wakes and `sleep` do not speak of them.
   Do not declare a wait for them, do not shorten or join them, and do not run them in the background;

3. adds one new file, `agent-tasks/<key of this issue>.txt`, with one line: the key of this issue, commits it on a branch of its own, pushes the branch and opens a pull request;

4. reports the task as done, with that commit and that pull request, with the `dispatch` command.

The process of step 1 writes the time into a file and ends by itself after half an hour.
Do not stop it, do not wait for it and do not declare a wait for it.

If the implementer starts again in the middle of the work, it goes on with the next step that is not done.
It does not run step 1 again, and it does not make the file or the pull request again.

Do nothing else.
Nobody merges the pull request.
