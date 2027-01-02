# lib/nats-login.sh

A NATS that asks each connection for a login, and Envoy's role service on it, for a rig whose Dispatch sends to a role or reads a role's holder.
The role service refuses a NATS without a login, and the listener takes the role service's messages only behind one.
Sourced after [`lib/rig.sh`](./rig.md#librigsh), never run; it reads the caller's `root`, `work`, `evidence`, `nats_url` and `fail`.

```sh
. "$root/scripts/e2e/lib/nats-login.sh"
nats_login_build "$work/bin"
nats_login_prepare "$machine_id"
start_process natsd "$work/bin/natsd" -p -1 -store_dir "$work/nats-store" "${nats_login_natsd_args[@]}"
# wait for natsd, then set nats_url
nats_login_serve "$work/bin"
# start the listener with "${nats_login_listener_env[@]}" and Dispatch with "${nats_login_dispatch_env[@]}"
start_role_service "$work/bin" "http://127.0.0.1:$listener_port"
```

`calloutd` answers each login.
It admits a service by the token in the service's file, under the identity that `nats_login_prepare` gave that token, and a session or a tool by a key that admits everything.

- `nats_login_build DIR`

  builds `natsd`, `fixturebuckets`, `calloutd` and `envoy-role-service` from this checkout into DIR.

- `nats_login_prepare MACHINE_ID [LISTENER_ID]…`

  makes the tokens and the grants under `$work/nats-login`, for Dispatch, the role service, the listener MACHINE_ID and each further listener LISTENER_ID, and keeps the tokens that are there.
  It needs `work` alone, and returns 1 with a message where it cannot make them.
  It sets:

  - `nats_login_natsd_args`, the flags that make natsd ask for a login; a restart of natsd needs them too

  - `nats_login_listener_env`, the settings of the listener MACHINE_ID, which serves the endpoints at which Dispatch asks for sessions

  - `nats_login_dispatch_env`, the settings of a Dispatch that asks that listener

  - `nats_login_session_env`, the setting by which a session or a tool signs in, and `nats_login_seed`, its key's file

  - `nats_login_calloutd_args` and `nats_login_role_service_env`, which the two starts below read

- `nats_login_listener_token LISTENER_ID`

  prints the path of the token file of one listener, for `NATS_SERVICE_TOKEN_FILE`.

- `nats_login_serve DIR [FLAG]…`

  provisions the buckets on `nats_url` with `DIR/fixturebuckets`, those that Dispatch and the role service read included, and passes each FLAG on.
  Then it starts `calloutd` and waits until it answers logins.
  A service that starts before then is refused.

- `start_role_service DIR LISTENER_URL`

  starts `DIR/envoy-role-service` on port 9040 of the host in `nats_url`, and sets `role_service_url`.
  It waits until the role service is ready and the listener at LISTENER_URL takes its messages.
  The port is fixed because the role service refuses port 0, so each run needs a loopback address of its own, as natsd claims one when it gets no `-a`.

The caller's cleanup stops `role_service_pid` and `calloutd_pid`.
