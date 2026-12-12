# lib/print-log.sh

Copies an entire sanitized log to stdout for [`issue-create-clients.sh`](../issue-create-clients.md) and [`issue-create-receiver.sh`](../issue-create-receiver.md).
Sourced, never run; it defines `print_log` and requires Python 3.

```sh
. "$root/scripts/e2e/lib/print-log.sh"
print_log "$evidence/baseline.log"
```

`print_log FILE` restores blocking mode on stdout and stderr before opening FILE, copies every byte to stdout and flushes the output before returning.
An earlier Bun command can leave `O_NONBLOCK` set on the shared pipe; restoring blocking mode lets a log larger than the pipe buffer wait for its reader instead of failing with `EAGAIN`.
The function returns Python's status, including a failure to open, copy or flush, so callers must propagate a nonzero result.
Both callers use `set -e` and call it directly.

The helper does no credential screening or truncation.
Its callers pass only logs whose exported records and process output have already passed their credential checks.
