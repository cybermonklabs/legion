# lib/port-file.sh

The wait for the port file [`lib/held-port.py`](./held-port.md#libheld-portpy) writes, which `lib/rig.sh`'s `start_held` and `keep_port`, `envoy-session-delivery.sh`, and `packages/envoy/scripts/search-smoke.sh` share, and the `--pass` flags for the names of a start's settings.
Sourced, never run; it needs nothing of its caller's.

```sh
. "$root/scripts/e2e/lib/port-file.sh"
read_port_file "$work/dispatch.port" "$server_pid" port || waited=$?
```

`read_port_file FILE PID VAR` polls FILE every tenth of a second while PID lives and assigns VAR the port it names.
It prints nothing, so each caller words its own failure:
it returns 0 once VAR is set, 1 when PID exits before FILE is written, and 2 after `port_file_seconds` (30).

`pass_flags NAME=value…` sets the array `passed` to `--pass NAME` for each: the names `held-port.py exec` hands on from its own environment to the command it execs.
Only the names travel; the values stay in the caller's shell and reach `held-port.py` through its environment (`exec_with_env`, `packages/envoy/scripts/lib/exec-env.sh`), so none is in any process's arguments.
`lib/rig.sh`'s `start_held` and `start_kept` call it for their `--setting` list
