# shellcheck shell=bash

two_tree_resolve() {
  local root=$1 ref=$2 resolved
  if git -C "$root" check-ref-format "refs/tags/$ref" >/dev/null 2>&1; then
    git -C "$root" fetch origin "refs/tags/$ref:refs/tags/$ref" >&2 || true
  fi
  resolved=$(git -C "$root" rev-parse --verify --end-of-options "$ref^{commit}") || {
    printf 'FAIL server-ref: %s does not resolve to a commit; no host started\n' "$ref" >&2
    return 2
  }
  printf '%s\n' "$resolved"
}

two_tree_build() {
  local root=$1 ref=$2 commit=$3 dest=$4 source=$5 stamp tree contract revision seed=''
  mkdir -p "$dest"
  stamp=$(cd "$root" && bash scripts/daemon-contract-order.sh --stamp "$commit") || return 1
  tree=$(git -C "$root" rev-parse "$commit^{tree}") || return 1
  if [ "$source" = archive ]; then
    mkdir -p "$dest/source"
    git -C "$root" archive "$commit" | tar -xf - -C "$dest/source" || return 1
    source=$dest/source
    (cd "$source" && bun install --frozen-lockfile) >&2 || return 1
  else
    source=$root
    revision=$(git -C "$root" rev-parse HEAD)
    printf 'client working copy based on %s; build source %s\n' "$revision" "$source" >&2
  fi
  contract=$(bash "$source/scripts/daemon-contract.sh") || return 1
  go -C "$source/packages/daemon" build -buildvcs=false \
    -ldflags "-X main.revision=$commit -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$stamp" \
    -o "$dest/legion" ./cmd/legion || return 1
  "$dest/legion" version >&2
  "$dest/legion" version --contracts >"$dest/entries.txt" || return 1
  sha256sum "$dest/legion" >&2
  if [ "$source" != "$root" ]; then
    mkdir -p "$source/packages/daemon/cmd/two-tree-seed"
    cp "$root/scripts/e2e/lib/two-tree-seed.go.txt" "$source/packages/daemon/cmd/two-tree-seed/main.go"
    seed=$dest/seed
    go -C "$source/packages/daemon" build -buildvcs=false -o "$seed" ./cmd/two-tree-seed || {
      printf 'FAIL release-owned-seed-prerequisite: %s cannot build its native fixture (compiler output above)\n' "$ref" >&2
      return 1
    }
  fi
  jq -n --arg ref "$ref" --arg commit "$commit" --arg tree "$tree" --arg stamp "$stamp" \
    --argjson contract "$contract" --arg root "$source" --arg legion "$dest/legion" --arg seed "$seed" \
    --arg seedSource "$(sha256sum "$root/scripts/e2e/lib/two-tree-seed.go.txt" | cut -d' ' -f1)" \
    --arg seedDigest "$(if [ -n "$seed" ]; then sha256sum "$seed" | cut -d' ' -f1; fi)" \
    --arg digest "$(sha256sum "$dest/legion" | cut -d' ' -f1)" --rawfile entries "$dest/entries.txt" \
    '{ref:$ref,commit:$commit,tree:$tree,stamp:$stamp,contract:$contract,root:$root,legion:$legion,seed:$seed,
      entries:$entries,digests:{legion:$digest,"seed-source":$seedSource,"seed-binary":$seedDigest}}' >"$dest/build.json"
}

two_tree_prepare() {
  local root=$1 server_ref=$2 old_ref=$3 backend=$4 evidence=$5 run server_commit client_commit old_commit entry
  local -a fetch
  run=$(mktemp -d "${TMPDIR:-/tmp}/legion-two-tree.XXXXXXXX") || return 1
  mkdir -p "$evidence"
  client_commit=$(git -C "$root" rev-parse HEAD) || return 1
  server_ref=${server_ref:-$client_commit}
  server_commit=$(two_tree_resolve "$root" "$server_ref") || return $?
  old_commit=''
  if [ -n "$old_ref" ]; then
    old_commit=$(two_tree_resolve "$root" "$old_ref") || return $?
  fi
  fetch=(git -C "$root" fetch --filter=blob:none --no-tags)
  if [ "$(git -C "$root" rev-parse --is-shallow-repository)" = true ]; then
    fetch+=(--unshallow)
  fi
  "${fetch[@]}" origin refs/heads/main:refs/remotes/origin/main >&2 || return 1
  git -C "$root" rev-parse refs/remotes/origin/main >"$evidence/main-basis.txt" || return 1
  git -C "$root" ls-tree -r --name-only "$server_commit" packages/daemon/internal/api >"$evidence/server-api-paths.txt" || return 1
  printf 'Selected server %s (%s) holds these completion entries:\n' "$server_ref" "$server_commit" >&2
  grep 'contract_' "$evidence/server-api-paths.txt" >&2 || true
  for entry in 20261203053525_defect-calls 20261208050656_unread-merger-completion; do
    if grep -Fq "contract_$entry.go" "$evidence/server-api-paths.txt"; then
      git -C "$root" show "$server_commit:packages/daemon/internal/api/contract_$entry.go" >&2 || return 1
    else
      printf 'PAIRING FAILURE: %s lacks %s\n' "$server_ref" "$entry" >&2
    fi
  done
  two_tree_build "$root" "$server_ref" "$server_commit" "$run/server" archive >&2 || return 1
  two_tree_build "$root" HEAD "$client_commit" "$run/client" working >&2 || return 1
  if [ -n "$old_commit" ]; then
    two_tree_build "$root" "$old_ref" "$old_commit" "$run/old" archive >&2 || return 1
  else
    printf 'null\n' >"$run/old.json"
  fi
  local row="server-ref:$server_ref:$backend" old_json=$run/old.json
  if [ -n "$old_commit" ]; then
    row="plugins-ref:$old_ref:$backend"
    old_json=$run/old/build.json
  fi
  jq -n --slurpfile server "$run/server/build.json" --slurpfile client "$run/client/build.json" \
    --slurpfile old "$old_json" --arg row "$row" --arg backend "$backend" \
    --arg receipts "${LATE_COMPLETION_RECEIPTS:-$evidence/receipts.jsonl}" \
    --arg expectedServerTree "${TWO_TREE_EXPECT_SERVER_TREE:-$(git -C "$root" rev-parse "$server_commit^{tree}")}" \
    --arg expectedClientTree "${TWO_TREE_EXPECT_CLIENT_TREE:-$(git -C "$root" rev-parse "$client_commit^{tree}")}" \
    '{server:$server[0],client:$client[0],old:$old[0],row:$row,backend:$backend,
      expectedServerTree:$expectedServerTree,expectedClientTree:$expectedClientTree,receipts:$receipts}
      | if env.TWO_TREE_CONTROL == "server-is-client" then .server = .client else . end' \
    >"$evidence/two-tree-input.json" || return 1
  printf '%s\n' "$evidence/two-tree-input.json"
}
