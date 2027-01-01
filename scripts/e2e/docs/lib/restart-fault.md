# lib/restart-fault.sh

The `AGENT_RESTART_FAULT` of the case `restart` of [`claude-backend-tmux.sh`](../claude-backend-tmux.md#claude-backend-tmuxsh): what [`agent-restart.sh`](../agent-restart.md#agent-restartsh) reads of the rig's run in its case `daemon-restart`.
The rig runs it through a small program in its `case-bin` that gives it `work`, `dispatch_base`, `state` and `project`.

```sh
work=DIR dispatch_base=URL state=DIR project=KEY bash scripts/e2e/lib/restart-fault.sh work daemon-restart ISSUE
work=DIR dispatch_base=URL state=DIR project=KEY bash scripts/e2e/lib/restart-fault.sh read daemon-restart ISSUE
```

- `work` prints the rig's Dispatch answer to `GET /api/v2/issues/ISSUE/workflow`, through [`lib/workflow.sh`](./workflow.md#libworkflowsh).
- `read` prints `{"session", "heard"}`: the implementer's conversation and the text of each user entry that it holds, without the results of tool calls.
  The first call asks the daemon's `legion claims list` for the one implementer claim of the issue that names a conversation, and keeps its session and file in `work/case/conversation-ISSUE.json`; where the claim names no file, it takes the one `STATE/claude/*/projects/*/SESSION.jsonl`.
  Each later call reads that file on disk alone, so a read while the daemon is down asks nobody.

It exits non-zero where the claim, the file or the workflow cannot be read, and `agent-restart.sh` then says UNKNOWN.
