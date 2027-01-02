# lib/plan-answer.ts

Reads an Oh My Pi session file and prints the answer the legion tool gave to the architect's last `register_plan` call.

```sh
bun scripts/e2e/lib/plan-answer.ts SESSION_FILE
```

The answer is the text of the legion tool result whose `toolCallId` is the id of a `register_plan` call the session's assistant made.
A legion result to any other call is no answer, whatever its text.
It prints the answer and exits 0, exits 1 while the session holds no answer or the file is not yet written, and exits 2 on a usage error or a file it cannot read.

[`single-node-acceptance.sh`](../single-node-acceptance.md), which drives a real architect, reads the answer here (`architect_plan_answer`) and judges the text itself.
