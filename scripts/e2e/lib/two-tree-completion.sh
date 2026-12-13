# shellcheck shell=bash

two_tree_resolve() {
  local root=$1 ref=$2 resolved tag=${2#refs/tags/}
  if git -C "$root" check-ref-format "refs/tags/$tag" >/dev/null 2>&1 &&
    { git -C "$root" show-ref --verify --quiet "refs/tags/$tag" ||
      ! git -C "$root" rev-parse --verify --end-of-options "$ref^{commit}" >/dev/null 2>&1; }; then
    git -C "$root" fetch origin "refs/tags/$tag:refs/tags/$tag" >&2 || {
      printf 'FAIL server-ref: cannot fetch selected tag %s; no local-tag fallback\n' "$tag" >&2
      return 2
    }
  fi
  resolved=$(git -C "$root" rev-parse --verify --end-of-options "$ref^{commit}") || {
    printf 'FAIL server-ref: %s does not resolve to a commit; no host started\n' "$ref" >&2
    return 2
  }
  printf '%s\n' "$resolved"
}

two_tree_require_clean() {
  local root=$1 status
  status=$(git -C "$root" status --porcelain=v1 --untracked-files=all) || return 1
  if [ -n "$status" ]; then
    printf 'FAIL dirty-source: %s is not the committed client/driver tree; commit the source before pairing\n%s\n' "$root" "$status" >&2
    return 2
  fi
}

two_tree_expect() {
  local root=$1 role=$2 commit=$3 expected_commit=$4 expected_tree=$5 tree
  if [ -z "$expected_commit" ] || [ -z "$expected_tree" ]; then
    printf 'FAIL tree-identities: independently declare TWO_TREE_EXPECT_%s_COMMIT and TWO_TREE_EXPECT_%s_TREE before this row\n' "${role^^}" "${role^^}" >&2
    return 2
  fi
  tree=$(git -C "$root" rev-parse "$commit^{tree}") || return 1
  if [ "$commit" != "$expected_commit" ] || [ "$tree" != "$expected_tree" ]; then
    printf 'FAIL tree-identities: selected %s commit=%s tree=%s, independently declared commit=%s tree=%s; no build or host started\n' \
      "$role" "$commit" "$tree" "$expected_commit" "$expected_tree" >&2
    return 2
  fi
}

two_tree_build() {
  local root=$1 ref=$2 commit=$3 dest=$4 source=$5 identity=$6 stamp tree contract source_contract revision seed='' main_basis
  mkdir -p "$dest" "$identity"
  stamp=$(cd "$root" && bash scripts/daemon-contract-order.sh --stamp "$commit") || return 1
  tree=$(git -C "$root" rev-parse "$commit^{tree}") || return 1
  main_basis=$(git -C "$root" rev-parse refs/remotes/origin/main) || return 1
  git -C "$root" ls-tree -r --name-only "$commit" packages/daemon/internal/api >"$dest/source-api-paths.txt" || return 1
  if [ "$source" = archive ]; then
    mkdir -p "$dest/source"
    git -C "$root" archive "$commit" | tar -xf - -C "$dest/source" || return 1
    source=$dest/source
    (cd "$source" && bun install --frozen-lockfile) >&2 || return 1
  else
    source=$root
    two_tree_require_clean "$root" || return $?
    revision=$(git -C "$root" rev-parse HEAD)
    [ "$revision" = "$commit" ] || { printf 'FAIL dirty-source: client HEAD moved before build\n' >&2; return 2; }
    printf 'client working copy based on %s; build source %s\n' "$revision" "$source" >&2
  fi
  source_contract=$(bash "$root/scripts/daemon-contract.sh" "$commit") || return 1
  go -C "$source/packages/daemon" build -buildvcs=false \
    -ldflags "-X main.revision=$commit -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$stamp" \
    -o "$dest/legion" ./cmd/legion || return 1
  "$dest/legion" version >"$dest/version.txt" || return 1
  "$dest/legion" version --contracts >"$dest/entries.txt" || return 1
  contract=$(jq -Rrs 'split("\n")[0] | capture("^contract (?<number>[0-9]+)$").number | tonumber' "$dest/entries.txt") || return 1
  if [ "$contract" != "$source_contract" ]; then
    printf 'FAIL tree-identities: %s binary reports contract %s, resolved source requires %s\n' "$ref" "$contract" "$source_contract" >&2
    return 1
  fi
  jq -n --arg commit "$commit" --arg tree "$tree" --arg stamp "$stamp" --arg mainBasis "$main_basis" \
    --argjson contract "$source_contract" --rawfile paths "$dest/source-api-paths.txt" '
    ($stamp | ltrimstr("v1:") | if . == "" then [] else split(",") end) as $ids |
    ($paths | split("\n") | map(capture("/contract_(?<id>[0-9]{14})_(?<slug>[a-z0-9]+(-[a-z0-9]+)*)\\.go$")?)) as $entries |
    if ($entries | length) != ($ids | length) or
      any($ids[]; . as $id | ([$entries[] | select(.id == $id)] | length) != 1)
    then error("source entries do not match the release-order stamp")
    else {commit:$commit,tree:$tree,mainBasis:$mainBasis,stamp:$stamp,contract:$contract,
      commands:["git rev-parse REF^{commit}", "git rev-parse REF^{tree}",
        "scripts/daemon-contract.sh REF", "scripts/daemon-contract-order.sh --stamp REF",
        "git ls-tree -r --name-only REF packages/daemon/internal/api"],
      entries: (["contract \($contract)", "order stamped"] +
        [range(0; $ids|length) as $i | $ids[$i] as $id |
          $entries[] | select(.id == $id) |
          "\($id) \($contract - ($ids|length) + $i + 1) \(.slug)"] | join("\n") + "\n")}
    end' >"$dest/source-contracts.json" || return 1
  if ! jq -rj '.entries' "$dest/source-contracts.json" | cmp -s - "$dest/entries.txt"; then
    printf 'FAIL tree-identities: %s executable contract map differs from its resolved source/stamp\n' "$ref" >&2
    return 1
  fi
  cat "$dest/version.txt" "$dest/entries.txt" >&2
  sha256sum "$dest/legion" "$dest/source-contracts.json" >&2
  if [ "$source" != "$root" ]; then
    mkdir -p "$source/packages/daemon/cmd/two-tree-seed"
    cp "$root/scripts/e2e/lib/two-tree-seed.go.txt" "$source/packages/daemon/cmd/two-tree-seed/main.go"
    seed=$dest/seed
    go -C "$source/packages/daemon" build -buildvcs=false -o "$seed" ./cmd/two-tree-seed || {
      printf 'FAIL release-owned-seed-prerequisite: %s cannot build its native fixture (compiler output above)\n' "$ref" >&2
      return 1
    }
  fi
  cp "$dest/version.txt" "$dest/entries.txt" "$dest/source-api-paths.txt" "$dest/source-contracts.json" "$identity/" || return 1
  jq -n --arg ref "$ref" --arg commit "$commit" --arg tree "$tree" --arg stamp "$stamp" \
    --argjson contract "$contract" --argjson sourceContract "$source_contract" \
    --arg root "$source" --arg legion "$dest/legion" --arg seed "$seed" \
    --arg seedSource "$(sha256sum "$root/scripts/e2e/lib/two-tree-seed.go.txt" | cut -d' ' -f1)" \
    --arg seedDigest "$(if [ -n "$seed" ]; then sha256sum "$seed" | cut -d' ' -f1; fi)" \
    --arg digest "$(sha256sum "$dest/legion" | cut -d' ' -f1)" --rawfile version "$dest/version.txt" \
    --rawfile entries "$dest/entries.txt" --arg sourceEvidence "$identity/source-contracts.json" \
    --arg sourceDigest "$(sha256sum "$dest/source-contracts.json" | cut -d' ' -f1)" \
    '{ref:$ref,commit:$commit,tree:$tree,stamp:$stamp,contract:$contract,sourceContract:$sourceContract,
      root:$root,legion:$legion,seed:$seed,version:$version,entries:$entries,sourceEvidence:$sourceEvidence,
      digests:{legion:$digest,"source-contracts":$sourceDigest,"seed-source":$seedSource,"seed-binary":$seedDigest}}' >"$dest/build.json"
  cp "$dest/build.json" "$identity/build.json" || return 1
}

two_tree_prepare() {
  local root=$1 server_ref=$2 old_ref=$3 backend=$4 evidence=$5 run server_commit client_commit old_commit entry
  local -a fetch
  two_tree_require_clean "$root" || return $?
  case ${TWO_TREE_CONTROL:-} in
    ''|server-is-client) ;;
    *) printf 'FAIL tree-identities: unknown TWO_TREE_CONTROL\n' >&2; return 2 ;;
  esac
  run=$(mktemp -d "${TMPDIR:-/tmp}/legion-two-tree.XXXXXXXX") || return 1
  mkdir -p "$evidence"
  evidence=$(realpath -e -- "$evidence") || return 1
  client_commit=$(git -C "$root" rev-parse HEAD) || return 1
  two_tree_expect "$root" client "$client_commit" "${TWO_TREE_EXPECT_CLIENT_COMMIT:-}" "${TWO_TREE_EXPECT_CLIENT_TREE:-}" || return $?
  server_ref=${server_ref:-$client_commit}
  server_commit=$(two_tree_resolve "$root" "$server_ref") || return $?
  two_tree_expect "$root" server "$server_commit" "${TWO_TREE_EXPECT_SERVER_COMMIT:-}" "${TWO_TREE_EXPECT_SERVER_TREE:-}" || return $?
  old_commit=''
  if [ -n "$old_ref" ]; then
    old_commit=$(two_tree_resolve "$root" "$old_ref") || return $?
    two_tree_expect "$root" old "$old_commit" "${TWO_TREE_EXPECT_OLD_COMMIT:-}" "${TWO_TREE_EXPECT_OLD_TREE:-}" || return $?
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
      return 1
    fi
  done
  two_tree_build "$root" "$server_ref" "$server_commit" "$run/server" archive "$evidence/build-identities/server" >&2 || return 1
  two_tree_build "$root" HEAD "$client_commit" "$run/client" working "$evidence/build-identities/client" >&2 || return 1
  if [ -n "$old_commit" ]; then
    two_tree_build "$root" "$old_ref" "$old_commit" "$run/old" archive "$evidence/build-identities/old" >&2 || return 1
  else
    printf 'null\n' >"$run/old.json"
  fi
  two_tree_require_clean "$root" || return $?
  [ "$(git -C "$root" rev-parse HEAD)" = "$client_commit" ] || { printf 'FAIL dirty-source: client HEAD moved during builds\n' >&2; return 2; }
  local row="server-ref:$server_ref:$backend" old_json=$run/old.json
  if [ -n "$old_commit" ]; then
    row="plugins-ref:$old_ref:$backend"
    old_json=$run/old/build.json
  fi
  jq -n --slurpfile server "$run/server/build.json" --slurpfile client "$run/client/build.json" \
    --slurpfile old "$old_json" --arg row "$row" --arg backend "$backend" \
    --arg receipts "${LATE_COMPLETION_RECEIPTS:-$evidence/receipts.jsonl}" \
    --arg expectedServerCommit "$TWO_TREE_EXPECT_SERVER_COMMIT" --arg expectedServerTree "$TWO_TREE_EXPECT_SERVER_TREE" \
    --arg expectedClientCommit "$TWO_TREE_EXPECT_CLIENT_COMMIT" --arg expectedClientTree "$TWO_TREE_EXPECT_CLIENT_TREE" \
    --arg expectedOldCommit "${TWO_TREE_EXPECT_OLD_COMMIT:-}" --arg expectedOldTree "${TWO_TREE_EXPECT_OLD_TREE:-}" \
    --arg treeControl "${TWO_TREE_CONTROL:-}" --arg rollbackControl "${COMPLETION_ROLLBACK_CONTROL:-}" \
    '{server:$server[0],client:$client[0],old:$old[0],row:$row,backend:$backend,
      expectedServerCommit:$expectedServerCommit,expectedServerTree:$expectedServerTree,
      expectedClientCommit:$expectedClientCommit,expectedClientTree:$expectedClientTree,
      expectedOldCommit:$expectedOldCommit,expectedOldTree:$expectedOldTree,receipts:$receipts,
      controls:{twoTree:$treeControl,rollback:$rollbackControl}}
      | if env.TWO_TREE_CONTROL == "server-is-client" then .server = .client else . end' \
    >"$evidence/two-tree-input.json" || return 1
  printf '%s\n' "$evidence/two-tree-input.json"
}
