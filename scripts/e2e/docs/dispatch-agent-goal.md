# dispatch-agent-goal.ts

The driver opens the Agents live view on a disposable Dispatch stack and types each command in its composer.
The proof uses a real browser, Dispatch, the Envoy listener, and separate Oh My Pi remote procedure call (RPC) sessions for the supported and unsupported releases.
The stack comes from [`envoy-session-delivery.sh --serve --conversation-fixtures`](envoy-session-delivery.md#envoy-session-deliverysh).
A loopback Anthropic stand-in records the goal prompts, holds a foreground turn until the steering queue can be read, and supplies a summary if the runtime chooses model-based compaction.
The fixture sessions use a synthetic key and call the loopback provider only.

## Run it off-box

Use the supported `legion-remote-test.sh` service with the pushed proof commit as `GOAL_HEAD`.
The `--ref` supplies the pinned browser image and PostgreSQL. `--omp` supplies the verified old Oh My Pi executable (`18.18.6-sami.20261221-233719`).
Both runs build Dispatch, the web app and the plugins from `--second-ref`, with the browser action and fixture shared between the runs.
The candidate checks the published archive against the worker's pinned digest and opens a second Oh My Pi session with the old executable.

Set `LEGION_REMOTE_TEST` to the runner path and `LEGION_REMOTE_OWNER` and `LEGION_REMOTE_PROJECT` to the submitting owner and project.
The pod runs the shell as an unprivileged user, so the setup extracts the two Ubuntu Noble packages it needs for the delivery rig's held-socket proxies into its own temporary directory.

```bash
setup=$(cat <<'SH'
set -euo pipefail
cd "${RT_SECOND_ROOT:?}"
/work/bin/rt-npm-cache bun install --frozen-lockfile
proxy_dir=$(mktemp -d "$TMPDIR/goal-proxy.XXXXXXXX")
socat_url=https://archive.ubuntu.com/ubuntu/pool/main/s/socat/socat_1.8.0.0-4ubuntu0.1_amd64.deb
wrap_url=https://archive.ubuntu.com/ubuntu/pool/main/t/tcp-wrappers/libwrap0_7.6.q-33_amd64.deb
curl -qfsSL --max-time 60 "$socat_url" -o "$proxy_dir/socat.deb"
curl -qfsSL --max-time 60 "$wrap_url" -o "$proxy_dir/libwrap.deb"
printf '%s  %s\n' \
  46e854289b6b1c97e28be5d9293bea61e8633d00d6a65d9513f019c7232696fe "$proxy_dir/socat.deb" \
  36118b862539868408ee056411d6e470068d14c46e5296b29bfb744770f5d2ce "$proxy_dir/libwrap.deb" |
  sha256sum --check --strict
mkdir -p "$proxy_dir/bin"
dpkg-deb -x "$proxy_dir/socat.deb" "$proxy_dir"
dpkg-deb -x "$proxy_dir/libwrap.deb" "$proxy_dir"
printf '#!/bin/sh\nLD_LIBRARY_PATH="%s" exec "%s" "$@"\n' \
  "$proxy_dir/lib/x86_64-linux-gnu:$proxy_dir/usr/lib/x86_64-linux-gnu" \
  "$proxy_dir/usr/bin/socat" >"$proxy_dir/bin/socat"
chmod 0755 "$proxy_dir/bin/socat"
export PATH="$proxy_dir/bin:$PATH"
SH
)
runner_options=(
  --ref 539dc7c4275714b454af013d5e26e426908efcf6
  --second-ref "${GOAL_HEAD:?}"
  --owner "${LEGION_REMOTE_OWNER:?}" --project "${LEGION_REMOTE_PROJECT:?}" --namespace builds
  --class build-nosandbox --cpus 7 --mem 8Gi --work-disk 32Gi --deadline 1800
  --omp --browser --artifacts /work/goal-proof
)
"${LEGION_REMOTE_TEST:?}" "${runner_options[@]}" --out goal-red.log --sh "$setup"$'\n''
  bun scripts/e2e/dispatch-agent-goal.ts --baseline --evidence /work/goal-proof
'
```

Run the baseline first.
The run expects exit 1 and three recorded cases, including the composer showing `/goal runs only in the session's own terminal; nothing was sent.` after the owner submits an objective.
The original command has a `refused` receipt, a new read from the host still reports no goal and the model saw no such prompt.
The `/model` control uses the same browser, session and route and must succeed.
A runner failure or a driver exit 2 supplies no control result.

With the fixed release available and pinned in `GOAL_HEAD`, run the second Job using the `setup` and `runner_options` defined above.

```bash
"${LEGION_REMOTE_TEST:?}" "${runner_options[@]}" --out goal-green.log --sh "$setup"$'\n''
  omp_dir=$(mktemp -d "$TMPDIR/goal-omp.XXXXXXXX")
  omp_pin=$(cat .omp-pin)
  [[ $omp_pin =~ ^github:[a-zA-Z0-9._-]+/oh-my-pi@[a-zA-Z0-9._-]+$ ]]
  repository=${omp_pin#github:}
  repository=${repository%@*}
  tag=v${omp_pin##*@}
  sha=$(sed -n "s/^ARG OMP_SHA256=//p" packages/daemon/docker/worker.Dockerfile)
  [[ $sha =~ ^[0-9a-f]{64}$ ]]
  curl -qfsSL --max-time 120 "https://github.com/$repository/releases/download/$tag/omp-$tag-linux-x64.tar.gz" -o "$omp_dir/omp.tar.gz"
  printf "%s  %s\n" "$sha" "$omp_dir/omp.tar.gz" | sha256sum --check --strict
  tar -xzf "$omp_dir/omp.tar.gz" -C "$omp_dir" --strip-components=1 --no-same-owner
  bun scripts/e2e/dispatch-agent-goal.ts --omp "$omp_dir/bin/omp" \
    --unsupported-omp "${LEGION_TEST_OMP:?}" --evidence /work/goal-proof
'
```

The candidate expects ten passing cases and exit 0.
The report covers empty status, creation and its first model turn, status with an active goal, refusal to replace it with a bare objective, explicit replacement, busy steering, a restricted caller, `/model`, `/compact`, and the old runtime's explicit refusal.
The driver reads goals with the same session's structured RPC `goal get`.
It checks `/compact` through the visible command receipt and the resulting compaction entry in that session's journal, whether the runtime compacts locally or calls the model.
For busy steering, the driver counts the submitted objective separately from generated goal context and checks that the journal has one matching user turn with the Dispatch message ID.
The unsupported case sends to the old runtime's composer and matches the visible refusal to that request. It checks that the old goal remains empty, the provider receives no requests, and the supported session's active goal stays the same.
It seeds the person/session associations and the restricted reader in the stack's own database.
The restriction case replays the owner's successful `/goal set` request with another identity and a fresh idempotency key.
This checks the direct-send route's existing restricted-member policy.

A run that opens the browser returns `report.json`, `browser.zip` and `stack.log` under its evidence directory.
The report includes both executable hashes when the paired case runs, the selected release pin, the completed cases, and the loopback model requests.
On exit 2, use the failed assertion and case count to distinguish a coverage failure from a setup failure.
