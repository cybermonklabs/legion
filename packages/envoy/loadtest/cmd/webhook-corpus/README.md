# The webhook load corpus (`loadtest/cmd/webhook-corpus`)

`webhook-corpus` makes signed GitHub and Slack deliveries for webhook replay tests.
It writes 10,000 deliveries at a mix file's shares and body sizes, plus 291 supplemental `check_run` bodies.
The supplemental bodies include two minute templates and the failing-CI-lane phase's 604,604,194 bytes.
Inputs are scrubbed recorded GitHub examples, Slack's published callback, eight schema-checked GitHub derivations and a Slack mention derived from that callback.
The `mix` subcommand builds a mix file from a Prometheus traffic read.
The `scan` subcommand runs the scan the generator runs on its inputs on one JSON body; `scripts/scrub-github-fixture` runs it on each body it would write.

Run each from `packages/envoy`, where their defaults point. The generator and `mix` exit 0 when
they wrote what they say, 1 on a refusal or a failure, having written no manifest or mix file,
and 2 on a usage error; `scan` exits as Scan one body, below, says.

## Make a corpus

```bash
go run ./loadtest/cmd/webhook-corpus -mix loadtest/cmd/webhook-corpus/mix/provisional-2026-12-07.json -seed 1 -out "$(mktemp -d)/corpus"
```

| Flag | Default | What it sets |
| --- | --- | --- |
| `-mix` | required | The mix file. |
| `-seed` | required | The seed of the deliveries' order, their delivery ids and the padding's words. |
| `-out` | required | The corpus's directory, new or empty. |
| `-payloads` | `scripts/fixtures/github/recorded` | The scrubbed recorded GitHub payloads, `<event>-<action>.json` (`<event>.json` for the action `none`, such as `push.json`), each from octokit/webhooks' payload examples at `aa80c24a3f55354465b8b1438d33dd5602956d0d`, scrubbed by `scripts/scrub-github-fixture`. |
| `-slack` | `scripts/fixtures/slack` | Slack's published callback, `event_callback.json`, the source of each Slack kind (`slackBodies` in `slack.go`): `message` uses it as published, and `mention` is derived from it in the corpus (The generated Slack mention, below). |
| `-schemas` | `loadtest/cmd/webhook-corpus/schemas` | octokit/webhooks' JSON schemas at that commit that the derived payloads are checked against. |

The same mix file, payloads, schemas and seed give the same bytes: two runs into two directories leave `diff -r` empty.
The run prints the manifest's sha256 on its last line.
The committed provisional mix produces 10,301 files: 10,291 bodies, eight derived payloads, the index and the manifest.

## Scan one body

```bash
go run ./loadtest/cmd/webhook-corpus scan <body.json>
```

`webhook-corpus scan [<body.json> | -]` reads one JSON body from the file, or from standard input with no argument or `-`, and takes no flag.
It runs the same scan the generator runs on each payload it reads and prints each finding on standard output, one a line, as `<field>: <what>`: the field is a jq path, as the generator's refusals name it, with no file name in front, as in `.comment.body: a host other than example.invalid (mycompany.de)`.
It exits 0 when it found nothing, having printed nothing, 1 when it found something, and 2 on a usage error, a file it cannot read or a body that is not one JSON value.
`scripts/scrub-github-fixture` runs it on each body it would write and refuses what it finds, so one rule refuses a host in both programs.

## The mix builder

```bash
go run ./loadtest/cmd/webhook-corpus mix -read <read.json> -reading '<the query, its source and when>' -out <mix.json>
```

All three flags are required and have no default:

| Flag | What it sets |
| --- | --- |
| `-read` | The Prometheus HTTP API response file. |
| `-reading` | The query's source, span and evaluation time, recorded in the mix. |
| `-out` | The new mix file, which must not exist. |

### Capturing a session read

The committed captured read comes from a fresh session listener built from commit `da67df11d1d53b299ca696c978749a0efdb5b539`, the listener whose webhook series this builder reads.
A builds Job runs the procedure below: the listener, its NATS server and a Prometheus server run in one pod and talk over loopback, so it needs no user namespace and no cluster service.
It needs Go 1.27.5, `git`, `curl` and `python3` on the `PATH`, and a checkout of this repository at the head under test in `$SRC`; `W` names an empty work directory (a new one by default).
It leaves the listener, NATS and Prometheus running, so a check can post to them after the read.
It prints each one's process id as it starts it (`nats_pid=`, `listener_pid=` and `prometheus_pid=`) and keeps it in `NATS_PID`, `LISTENER_PID` and `PROMETHEUS_PID`; end them by those process ids, or with the pod.

The replay is the mixed deliveries of a bootstrap test mix: the provisional mix's GitHub pairs scaled to 90% of the deliveries, Slack `message` at 5% and the generated Slack `mention` at 5%.
It exercises every class the listener counts; it is no production reading, and it changes no share of the committed provisional mix.
The listener starts fresh, so its cumulative counters are the replay's exact totals, and the query reads them without `increase()`.
<!-- capture-procedure:start -->

```bash
set -euo pipefail
LISTENER_SHA=da67df11d1d53b299ca696c978749a0efdb5b539
W=${W:-$(mktemp -d)}
cd "$W"

# Prometheus 3.16.0, checked against the release's sha256sums.txt.
curl -fsSL -o prom.tgz https://github.com/prometheus/prometheus/releases/download/v3.16.0/prometheus-3.16.0.linux-amd64.tar.gz
echo '68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34  prom.tgz' | sha256sum -c -
tar -xzf prom.tgz

# The listener and its NATS server, built from the listener commit. fetch_base_commit fetches it
# one commit deep into a shallow checkout, and with its history into a whole one, which a depth
# would make shallow for every worktree of its clone.
. "$SRC/scripts/e2e/lib/merge-base.sh"
fetch_base_commit "$SRC" "$LISTENER_SHA"
git -C "$SRC" worktree add -q "$W/listener-src" "$LISTENER_SHA"
(cd "$W/listener-src/packages/envoy" &&
  stamp=() &&
  { [ ! -x scripts/nats-server-stamp.sh ] || mapfile -t stamp < <(scripts/nats-server-stamp.sh); } &&
  go build -o "$W/listener" ./cmd/listener &&
  go build "${stamp[@]}" -o "$W/natsd" ./internal/testnats/cmd/natsd)

# The bootstrap mix and its corpus, from the head under test.
python3 - "$SRC/packages/envoy/loadtest/cmd/webhook-corpus/mix/provisional-2026-12-07.json" "$W/bootstrap-mix.json" <<'PY'
import hashlib, json, sys
raw = open(sys.argv[1], 'rb').read()
mix = json.loads(raw)
github = sum(p['share'] for p in mix['pairs'] if p['route'] == 'github')
for pair in mix['pairs']:
    pair['share'] = pair['share'] / github * 0.9 if pair['route'] == 'github' else 0.05
mix['pairs'].append({'route': 'slack', 'event': 'mention', 'action': 'none', 'share': 0.05})
mix['reading'] = 'Bootstrap test mix for a session capture: 90% GitHub, 5% Slack message, 5% generated Slack mention; no production reading'
mix['about'] = ['Made from the provisional mix with sha256 ' + hashlib.sha256(raw).hexdigest() + '; the provisional mix itself is unchanged.']
open(sys.argv[2], 'w').write(json.dumps(mix, indent=2) + '\n')
PY
(cd "$SRC/packages/envoy" && go run ./loadtest/cmd/webhook-corpus -mix "$W/bootstrap-mix.json" -seed 1 -out "$W/corpus")
SECRET=$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["test_secret"])' "$W/corpus/manifest.json")

# NATS with JetStream on a port of its own, then the listener on 127.0.0.1:9020.
"$W/natsd" -p -1 -store_dir "$W/nats-store" >"$W/nats.log" 2>&1 &
NATS_PID=$!
printf 'nats_pid=%s\n' "$NATS_PID"
for _ in $(seq 120); do grep -q 'Server is ready' "$W/nats.log" && break; sleep 0.5; done
NATS_ADDR=$(sed -n 's/.*Listening for client connections on \([^ ]*:[0-9][0-9]*\)$/\1/p' "$W/nats.log" | head -n1)
PORT=9020 ENVOY_LISTEN_HOST=127.0.0.1 ENVOY_MACHINE_ID=webhook-corpus-capture NATS_URLS="nats://$NATS_ADDR" \
  ENVOY_WEBHOOKS=github,slack ENVOY_GITHUB_WEBHOOK_SECRET="$SECRET" ENVOY_SLACK_SIGNING_SECRET="$SECRET" \
  ENVOY_VERDICT_APP_ID=2 "$W/listener" >"$W/listener.log" 2>&1 &
LISTENER_PID=$!
printf 'listener_pid=%s\n' "$LISTENER_PID"
for _ in $(seq 240); do
  grep -q 'webhooks open' "$W/listener.log" && curl -fsS http://127.0.0.1:9020/healthz | grep -q '"status":"healthy"' && break
  sleep 0.5
done

# Prometheus scraping the listener each second.
cat >"$W/prom.yml" <<'YAML'
global:
  scrape_interval: 1s
  scrape_timeout: 1s
scrape_configs:
  - job_name: envoy-listener
    static_configs:
      - targets: ['127.0.0.1:9020']
YAML
"$W/prometheus-3.16.0.linux-amd64/prometheus" --config.file="$W/prom.yml" --storage.tsdb.path="$W/prom-data" \
  --web.listen-address=127.0.0.1:9090 >"$W/prometheus.log" 2>&1 &
PROMETHEUS_PID=$!
printf 'prometheus_pid=%s\n' "$PROMETHEUS_PID"
for _ in $(seq 120); do curl -fsS http://127.0.0.1:9090/-/ready >/dev/null 2>&1 && break; sleep 0.5; done

# The signed replay: each mixed delivery with the headers its index line holds, and each Slack
# delivery signed again at send time, since a Slack signature holds its timestamp.
{ python3 - "$W/corpus" <<'PY'
import collections, hashlib, hmac, json, pathlib, sys, time, urllib.request
corpus = pathlib.Path(sys.argv[1])
secret = json.loads((corpus / 'manifest.json').read_text())['test_secret'].encode()
answers = collections.Counter()
for line in (corpus / 'deliveries.jsonl').read_text().splitlines():
    d = json.loads(line)
    if d.get('large'):
        continue
    body = (corpus / d['body']).read_bytes()
    headers = dict(d['headers'])
    if d['route'] == 'slack':
        ts = str(int(time.time()))
        headers['X-Slack-Request-Timestamp'] = ts
        headers['X-Slack-Signature'] = 'v0=' + hmac.new(secret, b'v0:' + ts.encode() + b':' + body, hashlib.sha256).hexdigest()
    request = urllib.request.Request('http://127.0.0.1:9020/webhook/' + d['route'], data=body, headers=headers, method='POST')
    with urllib.request.urlopen(request, timeout=120) as answer:
        answers[(d['route'], d['event'], answer.status)] += 1
for key, n in sorted(answers.items()):
    print(*key, n)
print('replayed', sum(answers.values()))
PY
} | tee "$W/replay.txt"

# The scrape-completion check: both the counter and histogram have all 10,000 deliveries.
# Keep this query's precise evaluation time; flooring the wall clock could select an older scrape.
T=
for _ in $(seq 60); do
  state=$(curl -fsS --get http://127.0.0.1:9090/api/v1/query \
    --data-urlencode 'query=sum(envoy_webhook_deliveries_total) + sum(envoy_webhook_body_bytes_count)' |
    python3 -c 'import json, sys; r = json.load(sys.stdin)["data"]["result"]; print(int(float(r[0]["value"][1])), r[0]["value"][0]) if r else print(0, 0)')
  read -r n evaluated <<<"$state"
  if [ "$n" -eq 20000 ]; then T=$evaluated; break; fi
  sleep 1
done
[ -n "$T" ]
printf 'evaluation_time=%s\n' "$T"

# The read at that same fixed evaluation time.
curl -fsS --get http://127.0.0.1:9090/api/v1/query --data-urlencode "time=$T" \
  --data-urlencode 'query=sum by (route, event, action, hook) (envoy_webhook_deliveries_total) or sum by (route, le) (envoy_webhook_body_bytes_bucket)' \
  >"$W/read.json"
sha256sum "$W/read.json"
go version
"$W/prometheus-3.16.0.linux-amd64/prometheus" --version
```

<!-- capture-procedure:end -->

The committed `session-capture.json` is the raw answer formatted by the repository's Biome, which changes whitespace alone.
After `bun install` at the repository root, run this in the capture's shell:

```bash
cd "$SRC/packages/envoy"
cp "$W/read.json" loadtest/cmd/webhook-corpus/testdata/prometheus/session-capture.json
bunx biome format --write loadtest/cmd/webhook-corpus/testdata/prometheus/session-capture.json
```

## Staging and reading a corpus

Each corpus version a run uses is staged under the build bucket's `in/`, `<version>` naming the
mix, the seed and the commit whose generator wrote it (`provisional-2026-12-07-seed-1-15edc0b6`).
Generate into `<parent>/corpus`: the recursive copy retains the `corpus` directory name under `<version>/`.
Staging copies with `--if-generation-match=0`, so it never replaces a version another run uses.

```bash
gcloud storage cp -r --if-generation-match=0 <parent>/corpus gs://<build-io bucket>/in/envoy-intake-corpus/<version>/
gcloud storage objects describe gs://<build-io bucket>/in/envoy-intake-corpus/<version>/corpus/manifest.json --format='value(generation)'
```

| Version | Mix | Manifest sha256 | Generation of `manifest.json` |
| --- | --- | --- | --- |
| `provisional-2026-12-07-seed-1-15edc0b6` | `mix/provisional-2026-12-07.json` | `5490fe40accac26b48ea7bf43961667ff87ad40fe6c467c2b6d4c608609d5b99` | `1797005297292808` |
| `session-capture-2026-12-11-seed-1-15edc0b6` | `captured-mix.json`, built from `testdata/prometheus/session-capture.json` as below | `45a8a5ea93a409f90cf4b97189f8227672460f29c0d08206c5ee918828ecbcc5` | `1797005520730509` |

The captured version's mix comes from the committed session capture, with this reading text and file name, which the manifest records:

```bash
go run ./loadtest/cmd/webhook-corpus mix -read loadtest/cmd/webhook-corpus/testdata/prometheus/session-capture.json \
  -reading 'the session capture testdata/prometheus/session-capture.json from builds Job infra8775-capture-precise-dfq6b' \
  -out <parent>/captured-mix.json
go run ./loadtest/cmd/webhook-corpus -mix <parent>/captured-mix.json -seed 1 -out <parent>/corpus
```

A build Job reads it with its build account, which reads `in/`.
It checks every file before replay because any build account may replace an object under `in/`.
It copies `<version>/corpus`, checks `corpus/manifest.json` against the sha256 in the table above, and then checks each file against the manifest.

```bash
mkdir -p download
gcloud storage cp -r gs://<build-io bucket>/in/envoy-intake-corpus/<version>/corpus download/
echo "<the row's manifest sha256>  download/corpus/manifest.json" | sha256sum -c --quiet -
(cd download/corpus && jq -r '.files[] | "\(.sha256)  \(.path)"' manifest.json | sha256sum -c --quiet -)
```

The staged corpus contains scrubbed GitHub examples, Slack's published callback, schema-checked test-value derivations, any Slack mention derived from the callback with test values, and padding.
It holds no secret or private text.

## Tests

Run one named test at a time from `packages/envoy`:

```bash
GOMAXPROCS=2 go test -tags testhooks -count=1 -p=1 -parallel=1 -run '^TestTheGeneratorRefusesARealHost$' ./loadtest/cmd/webhook-corpus
```

No test writes a corpus.
