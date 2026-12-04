# internal/dispatchstack test data

## The listening lines the launcher parses

Each file is the whole output of one process the launcher reads a port from, captured in an issue
pod on 2026-12-04 from the real binary or script, byte for byte. Nothing is scrubbed: no capture
holds a secret, and each port is left as the kernel chose it at capture time. The table below and
`captures` in `launcher_test.go` name that port, which `TestTheLauncherParsesEachChildsListeningLine`
reads back with the launcher's parser, and which the stand-in (`standin/`) replaces with its own
port when it plays the process (`TestTheProxysReportedPortReachesTheManifest`).

| File | Parser | Port | Capture command |
| --- | --- | --- | --- |
| `dev-oidc-issuer-listening.txt` | `parseIssuerListening` | 50434 | from `packages/envoy`: `go build -o "$d/" ./cmd/dev-oidc-issuer`, then `"$d/dev-oidc-issuer" --sign-in-as alice@example.com --code-flow c="$d/secret"=http://127.0.0.1/cb 2>&1` (the same program as `go run ./cmd/dev-oidc-issuer …`), stopped by its pid after the line `issuer listening` |
| `cipherd-listening.json` | `parseBrokerListening` | 21967 | from `packages/envoy`: `go build -o "$d/" ./cmd/cipherd`, a scratch database made with `createdb -h 127.0.0.1 -p 5433 -U legion_test e2e_cap_<time>`, then `"$d/cipherd" 2>&1` with the environment `e2e/run-broker.sh broker` gave it (`BROKER_DATABASE_URL` the scratch database, `BROKER_LISTEN_ADDR=127.0.0.1:0`, `BROKER_SECRETS_STORE=memory`, the issuer above as `BROKER_K8S_OIDC_ISSUER` and `BROKER_SIGNIN_ISSUER`), stopped by its pid after the line `"message":"broker listening"`; the database was dropped with `dropdb` after |
| `round-robin-proxy-listening.txt` | `parseRoundRobinListening` | 64684 | from `packages/dispatch`: `env -u DISPATCH_E2E_PORT DISPATCH_E2E_PORT_A=18001 DISPATCH_E2E_PORT_B=18002 bun e2e/round-robin-proxy.ts 2>&1`, stopped by its pid after its first line |
| `plain-http-proxy-listening.txt` | `parsePlainHTTPListening` | 40254 | from `packages/dispatch`: `env -u PLAIN_HTTP_PORT DISPATCH_E2E_PORT=18001 bun e2e/plain-http-proxy.ts 2>&1`, stopped by its pid after its first line |

Each proxy's own port variable is left unset, since `e2e/harness-ports.ts` binds port 0 only for an
unset variable; the upstream ports are any ports, which a proxy reads at its start and connects to
only on a request.

A capture is taken again when its process changes the line it prints: the parser's test then fails
on the old capture, naming the file.

## Other files

- `switches.json`: the corpus `settings.go`'s parse and the TypeScript switch modules of
  `packages/dispatch/e2e` are both held to (`TestSwitchesParseAsTheCorpusSays`).
- `standin/`: the stand-in the launcher's tests start in place of Dispatch, the dev OIDC issuer,
  cipherd and bun, by the name it is linked under (its package comment).
