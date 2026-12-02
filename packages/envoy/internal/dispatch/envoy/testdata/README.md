# Listener responses for Dispatch client tests

These JSON bodies are the bytes a real listener returned, not answers written for a fake server, so a test of Dispatch's listener client can decode what the listener writes. `listenerwire`'s `TestTheListenerFixturesDecodeIntoTheWireTypes` decodes each into its wire type. The capture checks each HTTP status itself; the bodies carry none.

| File | What the listener answered |
| --- | --- |
| `sessions-by-ids.json` | Only sessions A and B; registered session C is not requested. |
| `interests-by-subject.json` | A and B each get only their topic that matches `notifications.dispatch.issue.T-1.marker`. C has no match. |
| `interest-of-session-by-subject.json` | Only A's row, with only its matching topic. |
| `publish-kept-for.json` | `202`: Dispatch's verified principal publishes to a vacant role, and `kept_until` is about three hours after capture. |
| `publish-kept-for-refused.json` | `403`: the same request with only the listener's shared token names `keep_for` in `expected`. |

The capture starts NATS, a development OIDC issuer and the listener on loopback ports chosen by the kernel. It registers `ses_fixture_a` with `notifications.dispatch.issue.T-1.>` and an unrelated team topic, `ses_fixture_b` with `notifications.dispatch.issue.*.marker`, and `ses_fixture_c` with only an unrelated team topic. B uses `*` in the issue-key position because `T` is too short to be a Dispatch project key.
Before capturing the filtered reads, the script checks that A's unfiltered interest row includes its unrelated team topic.

## Recreate the fixtures

From `packages/envoy`, with Bash, `curl` (7.76 or later for `--fail-with-body`), `jq`, Bun and a writable `TMPDIR`, build the three binaries, run the capture, and format the bodies with the repository's Biome, which the `lint` job holds every JSON file to:

```bash
binaries=$(mktemp -d "$TMPDIR/envoy-fixture-binaries.XXXXXX")
go build -o "$binaries/listener" ./cmd/listener
go build -o "$binaries/natsd" ./internal/testnats/cmd/natsd
go build -o "$binaries/dev-oidc-issuer" ./cmd/dev-oidc-issuer
bash internal/dispatch/envoy/testdata/capture.sh --binaries "$binaries" --out internal/dispatch/envoy/testdata
rm -rf -- "$binaries"
bunx --package @biomejs/biome@2.5.15 biome format --write internal/dispatch/envoy/testdata/*.json
```

Omit `--out` to write beside the script, or name another output directory. New captures get new event IDs and times. The script copies the response bodies to the output directory only after all five checks pass, and exits non-zero naming the first check that failed. Biome changes only the whitespace between the listener's tokens, so each body decodes to the same values the listener answered.

## HTTP commands used by `capture.sh`

The script sets `listener_url` from the listener's log; `shared_token` and `dispatch_token` are created afresh for that run, and each request reads its bearer from a header file in `work`, its private temporary directory (`shared.header` and `dispatch.header`, each one `Authorization: Bearer <token>` line written with the shell's `printf`), so no token is in a command line. The remaining values used below are:

```bash
A=ses_fixture_a
B=ses_fixture_b
subject=notifications.dispatch.issue.T-1.marker
publish='{"topic":"notifications.role.fixture-vacant","message":"For the next fixture role holder","source":"dispatch","idempotency_key":"fixture-keep","keep_for":"3h"}'
```

```bash
curl -q -fsS --noproxy '*' --max-time 10 -H @"$work/shared.header" \
  "$listener_url/v1/sessions?ids=$A,$B" -o "$work/sessions-by-ids.json" || fail 'capture sessions-by-ids.json'

curl -q -fsS --noproxy '*' --max-time 10 -H @"$work/shared.header" \
  "$listener_url/v1/interests/?subject=$subject" -o "$work/interests-by-subject.json" || fail 'capture interests-by-subject.json'

curl -q -fsS --noproxy '*' --max-time 10 -H @"$work/shared.header" \
  "$listener_url/v1/interests/$A?subject=$subject" -o "$work/interest-of-session-by-subject.json" || fail 'capture interest-of-session-by-subject.json'

kept=$(curl -q -fsS --noproxy '*' --max-time 10 -H @"$work/dispatch.header" -H 'Content-Type: application/json' \
  --data "$publish" "$listener_url/v1/messages/publish" -o "$work/publish-kept-for.json" -w '%{http_code}') || fail "publish-kept-for.json: expected 202, got $kept"

# --fail-with-body preserves the expected HTTP error's JSON, unlike -f.
refused=$(curl -q -sS --fail-with-body --noproxy '*' --max-time 10 -H @"$work/shared.header" -H 'Content-Type: application/json' \
  --data "$publish" "$listener_url/v1/messages/publish" -o "$work/publish-kept-for-refused.json" -w '%{http_code}') \
  || [[ $? == 22 ]] || fail 'capture publish-kept-for-refused.json'
```
