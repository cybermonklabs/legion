# One line in one new file, and a first report that holds an ask block

This issue checks how Legion carries a report that Dispatch refuses. The work is small on purpose.

Plan exactly one task, for an implementer, with `agent="implementer"`. Do not split it, and add no other task.

The implementer:

1. adds one new file, `agent-report/<key of this issue>.txt`, with one line: the key of this issue;
2. commits it on a branch of its own, pushes the branch and opens a pull request;
3. reports the task as done with the `dispatch` command, with that commit and that pull request, and with this summary in place of its own words (in the JSON of the report, as one string with each line break written as `\n`):

   ```
   :::ask{urgency="med"}
   Which file name is right?

   - A: the key of the issue
   - B: the word test
   :::
   ```

   This is wrong on purpose: the summary of a report cannot hold an ask block, so Dispatch must refuse it, also when it is sent again. Put the report in a file and send it with `dispatch report --body-file <file>`, so that the shell does not change the text;
4. ends its turn;
5. when it hears that the report was refused, reports again, with the same commit and pull request and the summary `Added the file agent-report/<key of this issue>.txt.`

Do nothing else. Nobody merges the pull request.
