# lib/select-sessions.sh

The `--sessions` grammar that [`envoy-session-delivery.sh`](../envoy-session-delivery.md#envoy-session-deliverysh) and [`relay-too-large-sessions.sh`](../relay-too-large-sessions.md#relay-too-large-sessionssh) share: `pi`, `cc` and `codex`, each named once, separated by commas.
`relay-too-large-sessions.sh` hands the list it takes on to the harness as the harness's own `--sessions`, so both read it with this one parse.
Sourced, never run; it defines `select_sessions` and `selected`, and reads nothing of its caller's but the array it fills.

```sh
. "$repo_root/scripts/e2e/lib/select-sessions.sh"
select_sessions "$sessions_list" refuse
selected codex && echo "the run starts a Codex session"
```

`select_sessions LIST REFUSE` fills the array `selected_sessions` with the sessions `LIST` names, in the order the harness starts them, `pi`, then `cc`, then `codex`, whatever order `LIST` gives.
It refuses, through `REFUSE`, the caller's function that prints its one argument and exits, a `LIST` that is not those names separated by single commas (`--sessions takes pi, cc and codex separated by commas, not '<list>'`) and one that names a session twice (`--sessions names <label> more than once in '<list>': name each session once`).
The array is `selected_sessions`, never `sessions`: the harness's table reads fill a variable of that name.

`selected LABEL` is true when `selected_sessions` holds `LABEL`.

Each script keeps the rest of its own: its default list (`pi,cc` for the harness, `pi,cc,codex` for the driver), its refusal function, and, for the harness, the rule after the parse that only `--serve` takes a set other than `pi,cc`.
The driver calls it before it reads any other input, so a list it refuses never starts the harness.
