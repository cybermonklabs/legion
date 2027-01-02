#!/usr/bin/env bash
# usage: scripts/e2e/answer-orders/job.sh OUT
#   The body of the cluster Job of the INFRA-204 held orders (scripts/e2e/docs/answer-orders.md). It
#   runs in the worker image, as its user, from a checkout of ACCEPTANCE_HEAD. Settings, from the Job:
#     ACCEPTANCE_HEAD  the commit of this script's branch (the runner d5caf4f3 merged, and these files)
#     MERGE_HEADS      commits merged over it in this order, with spaces between (the Dispatch, engine
#                      port and transfer-evidence heads); empty for MODE route
#     SUCCESSOR_HEAD   PR #22620's commit, for TestMessageTurnRepliesAtTheOrigin; empty for MODE route
#     STOCK_ARCHIVE    a local file: the stock 60b21e0b archive, which the Job fetched by generation
#     MODE             route, release-qualification, stock-interoperability or refusal-control
#     HEADS_NOTE       text kept with the heads, such as "infra-8609/agent-system has moved to 8e4b1666"
#     RUNNER_HEAD, DISPATCH_HEAD, ENGINE_HEAD, TRANSFER_HEAD
#                      the tested heads by name, for heads.json and every trace: the runner, DispatchKey,
#                      the engine writer (OldWriter2's port, or 60b21e0bf664 for the stock pair) and
#                      TransferEvidence2's AnswerTransferEvidence; each must be in the merged tree
#     PHASE            all (the default), build or run. An image with no Go runs PHASE=run: PHASE=build
#                      (go, git, python3, tar, bun) leaves OUT/built.tar.gz, and PHASE=run with BUILT set
#                      to that file skips the builds. Both phases take the same heads and MODE.
#   OUT is a directory; the script leaves OUT/answer-orders.tar.gz (evidence and logs, no tokens)
#   and prints the readers' verdicts. The exit code is that of the readers, or 2 when no case ran.
set -uo pipefail

out=$(mkdir -p "$1" && cd "$1" && pwd)
: "${ACCEPTANCE_HEAD:?}" "${MODE:?}"
work=$(mktemp -d)
run=$work/run
mkdir -p "$work/tmp"
export TMPDIR=$work/tmp
mkdir -p "$run/evidence" "$run/gate" "$run/model"
say() { printf 'answer-orders job %s: %s\n' "$(date -u +%FT%TZ)" "$*"; }
pack() {
  # An allowlist, so that no secret of a copy leaves the pod: the driver's run directory without its
  # tokens, and of each copy (agent-system.ts makes them under TMPDIR) its logs, its legion.yaml and
  # addresses.json. A copy's cluster/ (its kubeconfig and etcd), postgres/, nats/, node/pods/,
  # node/running/, github/ keys and certificates and broker/ state stay behind.
  (cd "$work" && {
    find run \( -name tokens -o -name '*token*' -o -name '*.key' -o -name '*.pem' -o -name '*.sock' \) -prune -o -type f -print
    for copy in tmp/agent-system.*; do
      [[ -d $copy ]] || continue
      find "$copy/logs" "$copy/node/logs" -type f 2>/dev/null
      for file in legion.yaml addresses.json broker/broker.log; do [[ -f $copy/$file ]] && echo "$copy/$file"; done
      find "$copy/github" -maxdepth 1 -type f -name '*.log' 2>/dev/null
    done
  } 2>/dev/null) | tar -czf "$out/answer-orders.tar.gz" -C "$work" -T -
  say "evidence packed: $(du -h "$out/answer-orders.tar.gz" | cut -f1) in $out/answer-orders.tar.gz"
}
trap pack EXIT

say "clone ${ACCEPTANCE_HEAD} and merge: ${MERGE_HEADS:-nothing}"
git clone -q --filter=blob:none --no-checkout https://github.com/cybermonklabs/legion.git "$work/legion"
cd "$work/legion" || exit 2
git fetch -q origin "$ACCEPTANCE_HEAD" ${MERGE_HEADS:-} ${SUCCESSOR_HEAD:-}
git -c advice.detachedHead=false checkout -q "$ACCEPTANCE_HEAD"
git config user.name answer-orders && git config user.email answer-orders@example.invalid
for head in ${MERGE_HEADS:-}; do
  git merge -q --no-edit "$head" || { say "merge of $head failed"; git diff --name-only --diff-filter=U; exit 2; }
done
tree=$(git rev-parse HEAD)
for head in ${RUNNER_HEAD:-} ${DISPATCH_HEAD:-} ${TRANSFER_HEAD:-}; do
  git merge-base --is-ancestor "$head" "$tree" || { say "the tree $tree does not hold the named head $head"; exit 2; }
done
jq -n --arg tree "$tree" --arg acceptance "$ACCEPTANCE_HEAD" --arg merged "${MERGE_HEADS:-}" \
  --arg successor "${SUCCESSOR_HEAD:-}" --arg note "${HEADS_NOTE:-}" --arg mode "$MODE" \
  --arg runner "${RUNNER_HEAD:-}" --arg dispatch "${DISPATCH_HEAD:-}" --arg engine "${ENGINE_HEAD:-}" \
  --arg transfer "${TRANSFER_HEAD:-}" \
  '{mode:$mode, tree:$tree, acceptance:$acceptance, merged:($merged|split(" ")|map(select(.!=""))),
    runner:$runner, dispatch:$dispatch, engine:$engine, transfer_evidence:$transfer, successor:$successor, note:$note}' \
  >"$run/heads.json"
say "tree $tree"

dir=$work/built
bun install --frozen-lockfile >"$run/bun-install.log" 2>&1 || { say "bun install failed"; exit 2; }
if [[ ${PHASE:-all} == run ]]; then
  [[ -f ${BUILT:-} ]] || { say "PHASE=run needs BUILT, the built.tar.gz that PHASE=build left"; exit 2; }
  mkdir -p "$dir" && tar -xzf "$BUILT" -C "$dir"
  say "built copy unpacked from $BUILT (commit $(cat "$dir/commit"))"
else
  bash scripts/e2e/agent-system-build.sh "$dir" >"$run/agent-system-build.log" 2>&1 || { say "agent-system-build.sh failed"; tail -n 40 "$run/agent-system-build.log"; exit 2; }
  args=(--mode "$MODE")
  [[ -n ${SUCCESSOR_HEAD:-} ]] && args+=(--successor-head "$SUCCESSOR_HEAD")
  [[ -n ${STOCK_ARCHIVE:-} ]] && args+=(--stock-archive "$STOCK_ARCHIVE")
  bash scripts/e2e/answer-orders/build.sh "$dir" "${args[@]}" >"$run/answer-orders-build.log" 2>&1 || { say "build.sh failed"; tail -n 40 "$run/answer-orders-build.log"; exit 2; }
  if [[ ${PHASE:-all} == build ]]; then
    tar -czf "$out/built.tar.gz" -C "$dir" .
    say "built copy packed: $(du -h "$out/built.tar.gz" | cut -f1) in $out/built.tar.gz; run PHASE=run with BUILT set to it"
    exit 0
  fi
fi
cp "$dir/answer-orders-manifest.json" "$run/"
for kept in plugins.json stock-members.txt; do if [[ -f $dir/$kept ]]; then cp "$dir/$kept" "$run/"; fi; done

copy() { # MATRIX BINARIES EVIDENCE [driver options]
  local matrix=$1 binaries=$2 evidence=$3 settings=()
  shift 3
  printf 'DISPATCH_ANSWER_GATE_DIR=%s\n' "$run/gate" >"$run/dispatch.env"
  [[ $matrix == stock-interoperability ]] && printf 'DISPATCH_ANSWER_FIXTURE=%s\n' "$run/gate/fixture.json" >>"$run/dispatch.env"
  case $matrix in
    route) [[ -n ${ROUTE_SETTINGS:-} ]] && settings=(--settings "$ROUTE_SETTINGS") ;;
    *) settings=(--settings scripts/e2e/answer-orders/legion-settings.yaml) ;;
  esac
  local successor=()
  [[ -n ${SUCCESSOR_HEAD:-} ]] && successor=(--successor "$dir/successor/driver.test")
  say "copy: matrix $matrix, binaries $binaries, evidence $evidence"
  MODEL_GATEWAY_URL=http://127.0.0.1:18080 MODEL_TOKEN_COMMAND='echo scripted-model' \
    bun scripts/e2e/agent-system.ts --binaries "$binaries" --program omp "${settings[@]}" --dispatch-env "$run/dispatch.env" \
    -- bun scripts/e2e/answer-orders.ts --matrix "$matrix" --evidence "$evidence" --gate "$run/gate" \
    --model-control "$run/model" --heads "$run/heads.json" --manifest "$run/answer-orders-manifest.json" \
    "${successor[@]}" "$@" 2>&1 | tee "$run/copy-$(basename "$evidence").log"
  return "${PIPESTATUS[0]}"
}

bun scripts/e2e/answer-orders/model-front.ts --listen 127.0.0.1:18080 --control "$run/model" \
  --steps scripts/e2e/answer-orders/quiet-steps.json --log "$run/model/requests.jsonl" \
  --reply-tool "${ENGINE_REPLY_TOOL:-dispatch_reply,reply}" >"$run/model/front.log" 2>&1 &
front=$!

code=2
case $MODE in
  route)
    # Two legs. The built pair proves the Job, the driver, Dispatch, its database and the stand-in
    # whatever the stock pair does; the stock pair then shows whether stock legiond starts in the copy.
    # build.sh installed the stock plugins over DIR/legion and kept the built ones in DIR/built/plugins.
    pair=$work/built-pair
    cp -al "$dir" "$pair" && rm "$pair/legion/bin/legion" "$pair/legion/bin/legiond" &&
      cp -p "$dir/built/legion" "$dir/built/legiond" "$pair/legion/bin/" || { say "the built pair could not be laid out"; exit 2; }
    for plugin in "$dir"/built/plugins/*/; do
      name=$(basename "$plugin")
      rm -rf "${pair:?}/legion/$name" && cp -R "$plugin" "$pair/legion/$name" || { say "the built plugin $name could not be restored"; exit 2; }
    done
    copy route "$pair" "$run/evidence/route-built-pair" --synthetic
    built_code=$?
    ROUTE_SETTINGS=scripts/e2e/answer-orders/stock-route-settings.yaml copy route "$dir" "$run/evidence/route-stock-pair" --synthetic
    stock_code=$?
    # The stock loader's own verdict on the legion.yaml that each copy wrote for its daemon. The
    # loader wants a database name; the copies' databases are gone by now, so the name is the copy's
    # own if addresses.json kept it, else one that reaches nothing.
    for config in "$TMPDIR"/agent-system.*/legion.yaml; do
      [[ -f $config ]] || continue
      copy_dir=$(dirname "$config")
      dsn=$(jq -r '.postgres.databases.legion // empty' "$copy_dir/addresses.json" 2>/dev/null)
      report=$run/stock-config-check-$(basename "$copy_dir").log
      say "stock config check of $config"
      LEGION_POSTGRES_DSN=${dsn:-postgres://answer-orders@127.0.0.1:1/legion} \
        "$dir/stock/legion" config check --config "$config" >"$report" 2>&1
      echo "exit $?" >>"$report"
      cp "$config" "$run/legion-$(basename "$copy_dir").yaml"
    done
    say "route legs: built pair exit $built_code, stock pair exit $stock_code"
    code=$((built_code != 0 ? built_code : stock_code)) ;;
  release-qualification)
    # Duplicate detection first: the controls build, with bypass-answer-key before any clean cell.
    controls=$work/built-controls
    cp -al "$dir" "$controls" && rm "$controls/bin/dispatch" && cp -p "$dir/controls/dispatch" "$controls/bin/dispatch"
    copy release-qualification "$controls" "$run/evidence/release-qualification/controls" --controls all
    python3 -I scripts/e2e/answer-orders/verify_controls.py "$run/evidence/release-qualification/controls" | tee "$run/verify-controls.txt"
    copy release-qualification "$dir" "$run/evidence/release-qualification/clean" --cells all
    python3 -I scripts/e2e/answer-orders/verify_orders.py "$run/evidence/release-qualification/clean" --matrix release-qualification | tee "$run/verify-orders.txt"
    code=${PIPESTATUS[0]} ;;
  stock-interoperability)
    copy stock-interoperability "$dir" "$run/evidence/stock-interoperability" --cells all
    python3 -I scripts/e2e/answer-orders/verify_orders.py "$run/evidence/stock-interoperability" --matrix stock-interoperability | tee "$run/verify-orders.txt"
    code=${PIPESTATUS[0]} ;;
  refusal-control)
    copy refusal-control "$dir" "$run/evidence/refusal-control" --controls stock-release-gate
    python3 -I scripts/e2e/answer-orders/verify_controls.py "$run/evidence/refusal-control" --control stock-release-gate | tee "$run/verify-controls.txt"
    code=${PIPESTATUS[0]} ;;
esac
kill "$front" 2>/dev/null
exit "$code"
