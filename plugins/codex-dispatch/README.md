# Dispatch for Codex

`@sjawhar/codex-dispatch` supplies the `dispatch` tool and `bin/dispatch` for a terminal.
The tool runs commands outside the Codex sandbox for the thread in `_meta.threadId`.
It requires `@sjawhar/codex-envoy` to identify the thread and its working directory.
The tool refuses a command when the thread is missing or has no active registration.

Run `dispatch --help` in a terminal to list the commands.
The tool permits a subset of them. Use a terminal for `dispatch login` and `dispatch proxy`.

At startup the plugin reads open questions for the registered session, or for the Codex thread in a standalone session.
The `dispatch-first` skill describes how to find the relevant issue.
