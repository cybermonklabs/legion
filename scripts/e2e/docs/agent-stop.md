# agent-stop.sh

- `agent-stop.sh --issue KEY --turn FILE --job FILE [--limit SECONDS] [--quiet SECONDS]`

  a person stops an issue, and its agents and their background work end (dispatch://INFRA-8609), on a machine with tmux:
  two agents of the issue share a working copy, one writes the time to a file each second in a turn, and the other has left a job in a session of its own that writes to a second file.
  The script moves the issue to Backlog as the person.
  Neither file may get a line later than the limit, 10 seconds, no process of the issue may be left, and no agent may start on it for ten minutes.
  It takes a process for one of the issue's when its environment names the issue and a role, and one that it saw once until that process has ended.
  A process that hides its environment before the script sees it for the first time is not seen.
  It answers UNKNOWN, with exit 2, when a file does not grow before the stop, when it does not see the processes that write, or when it can no longer list them or follow the files.
  As a control with tmux, let the second agent be one of a role that `acp_roles` does not name: its job outlives the stop, and the script fails.

  It runs against a deployment that works on the issue already.
  `--turn` and `--job` name the two files.
  The person's own `dispatch` login moves the issue.
