# A secret, a wait and one more task

This issue checks that two agents go on with their conversation and their task in a new pod.
The work is small on purpose.
It changes no file, opens no pull request and merges nothing.

Plan exactly four tasks, with these keys, all for an implementer.
Add no other task, and do none of the steps yourself.
Copy the steps below into each task word for word.

- `code`, with `agent="first"`, after no other task:

  1. Run this command: `echo "code-$(head -c4 /dev/urandom | od -An -tx1 | tr -d ' \n')"`.

  2. Remember the word that it prints, because a later task asks for it.
     Write the word nowhere: not into a file, a comment, a report or a message, and do not say it.

  3. Report the task as done, with the sentence "I know the code."

- `length`, with `agent="first"`, after `code`:

  1. Run nothing.
     Count the characters of the word that the command of the task `code` printed.

  2. Report the task as done, with that number alone.
     Do not write the word.

- `wait`, with `agent="second"`, after no other task:

  1. Run `date -u`.
     Declare a wait until 20 minutes after that time, for "the clock", in the way that your instructions name for a wait.
     Then end your turn, without a report.

  2. When that time has come, and not before, report the task as done, with the sentence "The time has come."

- `tell`, with `agent="first"`, after `code`, `length` and `wait`:

  1. Run nothing to find the word.
     Report the task as done, with the word that the command of the task `code` printed.
     When you do not know it any more, report the sentence "I do not know the code."

If an earlier start of a task already did some of its steps, go on from there.

The issue is done when the four tasks are done.
