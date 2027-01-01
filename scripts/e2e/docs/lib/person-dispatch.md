# lib/person-dispatch.sh

The `dispatch` of the person of the rig of [`claude-backend-tmux.sh`](../claude-backend-tmux.md#claude-backend-tmuxsh), for its cases `stop` and `restart`: it does the two things that [`agent-stop.sh`](../agent-stop.md#agent-stopsh) and [`agent-restart.sh`](../agent-restart.md#agent-restartsh) ask of a person's `dispatch` login, against the rig's own Dispatch, as the rig's person.
The rig puts a small program named `dispatch` in its `case-bin`, first on the `PATH` of those scripts, which gives it `work` and `dispatch_base`.

```sh
work=DIR dispatch_base=URL bash scripts/e2e/lib/person-dispatch.sh issue-update --issue KEY --status STATUS
work=DIR dispatch_base=URL bash scripts/e2e/lib/person-dispatch.sh send-to-agent --session ID --delivery WAY --body TEXT
```

- `issue-update` reads the issue's last sequence (`dispatch_get`) and moves it to `STATUS` with that sequence as `expected_sequence`, as the rig's proof human (`dispatch_human`), both of [`lib/workflow.sh`](./workflow.md#libworkflowsh).
  Where Dispatch refuses, as when another write came between the read and the move, it reads again and tries again, five times in all, and then exits 1 with Dispatch's words for each try.
- `send-to-agent` posts `{"body", "delivery"}` to `/api/v1/agents/ID/messages` as the proof human.

Any other command or argument exits 2 with its usage.
