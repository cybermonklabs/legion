# dispatch-plain-session.sh

- `dispatch-plain-session.sh`

  the plain-session lists and help of INFRA-6331's check `c-dispatch-factoring`:
  a plain session, Oh My Pi with this checkout's pi-envoy alone, against a scratch Dispatch built from the checkout, offers the Dispatch skills pi-envoy ships and none of the retired `dispatch`, `outside-message` and `approval-review` skills, and its `dispatch search --help` holds the search patterns.
  The driver's stand-in answers every request, which the run keeps; no real model or model reader runs.
  `search-help-no-patterns` mutates only the run's plugin copy.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable LEGION_OMP_PATH=/opt/omp/bin/omp \
  bash scripts/e2e/dispatch-plain-session.sh      # → "dispatch plain session[check]: PASS in <n>s (evidence: <dir>)", exit 0
LEGION_TEST_PG_DSN=… LEGION_OMP_PATH=… \
  bash scripts/e2e/dispatch-plain-session.sh --control <name>      # → "dispatch plain session[<name>]: PASS (<name>): the run ended where the control must: …", exit 0
```

The plain-session lists and help of INFRA-6331's check `c-dispatch-factoring`.
A plain session is Oh My Pi with this checkout's `@sjawhar/pi-envoy` alone: packed as the release packs it ([`lib/pack-plugin.sh`](./lib/pack-plugin.md#libpack-pluginsh)) and installed with `omp plugin install` into a profile of the run's own, with no pi-legion, no role prompt and no Legion environment.
It registers with an Envoy listener and works against a Dispatch, each built from the checkout over a nats-server of the run's.
The script starts the services and packs the plugin; the driver, [`dispatch-plain-session.ts`](../dispatch-plain-session.ts), installs the plugin and starts one plain session through `omp --mode rpc` in a scratch repository.
Every model request goes through a recorder of the driver's own, which keeps its body in `model-requests/` and answers it as the stand-in.
The steps read what the session sends, never what a model answers, and no real model or model reader runs.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `pi-envoy-ships` | the packed tarball | its `dist/skills`: the four Dispatch skills ship (`ships-the-four-dispatch-skills`), and none of `dispatch`, `outside-message` and `approval-review` does (`ships-no-retired-skill`) |
| `plain-session-offers` | a session told to reply `READY` | the `<skills>` block of its first model request offers the four Dispatch skills (`offers-the-four-dispatch-skills`) and none of the retired three (`offers-no-retired-skill`) |
| `dispatch-search-help` | the plugin's own `dispatch search --help` | the help names two or three words, removing a word before adding one, and `OR` for alternatives (`search-help-holds-the-patterns`) |

The retired skills ship from no plugin, so their assertions fail on any head that still ships or offers one.
Each control runs the steps it serves, and the script exits 0 only when the line its header names is printed.
`search-help-no-patterns` cuts the search patterns from the run's copy of the plugin's `dispatch` command, never from the checkout.

`PLAIN_SESSION_PREBUILT` names a directory holding `dispatch`, `envoy-listener` and `dev-oidc-issuer` built from the same checkout, so the run builds nothing in Go.
`PLAIN_SESSION_EVIDENCE_DIR` keeps `report.json` (every assertion), `driver.log`, the session's transcripts (`scenarios/first/session/`), its RPC frames and tool calls, the first request's system prompt, the search-help output, the plugin listing and the profile.
