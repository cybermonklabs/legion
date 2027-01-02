# shellcheck shell=bash

# shellcheck source-path=SCRIPTDIR source=target-go.sh
. "$(dirname "${BASH_SOURCE[0]}")/target-go.sh"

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

two_tree_seed_prepare() {
  local root=$1 commit=$2 source=$3 dest=$4 contract=$5 native engine base adapter form seed_dir digest base_digest adapter_digest form_digest
  [[ $contract =~ ^[0-9]+$ ]] || {
    printf 'FAIL release-owned-seed-prerequisite: scripts/daemon-contract.sh gives no daemon API contract for %s, so no native seed source is selected\n' "$commit" >&2
    return 1
  }
  case $commit in
    25d7dea2329b50ed76327e6f6cc55067480f025e) native=279 ;;
    dc18a1fed31ce742f13c0a7c8ab02159dbe68ea2|1917c68c619e8ead89046ff83011df4e392d5810) native=287 ;;
    0101acdfdd582af9e4ff787b145b7335effe893a) native=295 ;;
    73ef500901ef80b19ee88ad03fed922b9a44f586|10b9e59372efb2f0f9a84ff3870aaa2b1c8aa346|\
      60db419008bc0c1b48a32e94538e2b0062a7474c|9d1aabcf25c5a5a043e67941ccbccdbbfd6d53fb|\
      4803fa099a4d9cf439f8814daa4d8f76bdf4ff65) native=308 ;;
    5f38fc74b966fd82f7a4f125c4661574a24e112e) native=318 ;;
    fca92741bccbcdcfc2028e90bc0b89a4b1fe72bf) native=322 ;;
    *)
      native=324
      [ "$contract" -lt 358 ] || native=358 ;;
  esac
  engine=279
  [ "$contract" -lt 371 ] || engine=371
  [ "$contract" -lt 386 ] || engine=386
  base=scripts/e2e/lib/two-tree-seed.go.txt
  adapter=scripts/e2e/lib/two-tree-seed-native-$native.go.txt
  form=scripts/e2e/lib/two-tree-seed-engine-$engine.go.txt
  seed_dir=$source/packages/daemon/cmd/two-tree-seed
  mkdir -p "$seed_dir" "$dest" || return 1
  target_go_materialize "$source" \
    "$root/$base" "$seed_dir/main.go" \
    "$root/$adapter" "$seed_dir/native.go" \
    "$root/$form" "$seed_dir/engine.go" || return 1
  base_digest=$(sha256sum "$seed_dir/main.go" | cut -d' ' -f1) || return 1
  adapter_digest=$(sha256sum "$seed_dir/native.go" | cut -d' ' -f1) || return 1
  form_digest=$(sha256sum "$seed_dir/engine.go" | cut -d' ' -f1) || return 1
  digest=$(cat "$seed_dir/main.go" "$seed_dir/native.go" "$seed_dir/engine.go" | sha256sum | cut -d' ' -f1) || return 1
  jq -n --arg sourceSha256 "$digest" --arg base "$base" --arg baseDigest "$base_digest" \
    --arg adapter "$adapter" --arg adapterDigest "$adapter_digest" \
    --arg form "$form" --arg formDigest "$form_digest" \
    --arg baseFile "$seed_dir/main.go" --arg adapterFile "$seed_dir/native.go" --arg formFile "$seed_dir/engine.go" \
    '{sourceSha256:$sourceSha256,templates:[{path:$base,file:$baseFile,sha256:$baseDigest},{path:$adapter,file:$adapterFile,sha256:$adapterDigest},{path:$form,file:$formFile,sha256:$formDigest}]}' \
    >"$dest/seed-sources.json" || return 1
  printf 'Selected native seed commit=%s source-sha256=%s\n' "$commit" "$digest" >&2
  cat "$dest/seed-sources.json" >&2
  printf '%s\n' "$digest"
}

two_tree_compile() {
  local commit=$1 stamp=$2 source=$3 dest=$4 api_package app_package
  api_package=$(go -C "$source/packages/daemon" list -f '{{.ImportPath}}' ./internal/api) || return 1
  go -C "$source/packages/daemon" build -buildvcs=false \
    -ldflags "-X main.revision=$commit${stamp:+ -X $api_package.contractOrder=$stamp}" \
    -o "$dest/legion" ./cmd/legion || return 1
  if [ -d "$source/packages/daemon/cmd/legiond" ]; then
    app_package=$(go -C "$source/packages/daemon" list -f '{{.ImportPath}}' ./internal/app) || return 1
    go -C "$source/packages/daemon" build -buildvcs=false \
      -ldflags "-X $app_package.revision=$commit${stamp:+ -X $api_package.contractOrder=$stamp}" \
      -o "$dest/legiond" ./cmd/legiond || return 1
  fi
}

two_tree_identity() {
  local ref=$1 commit=$2 tree=$3 stamp=$4 main_basis=$5 source_contract=$6 legion=$7 dest=$8 contract
  "$legion" version >"$dest/version.txt" || return 1
  if [ -z "$stamp" ]; then
    : >"$dest/entries.txt"
    jq -n --arg commit "$commit" --arg tree "$tree" --argjson contract "$source_contract" \
      '{commit:$commit,tree:$tree,contract:$contract,entries:"",
        commands:["git rev-parse REF^{commit}", "git rev-parse REF^{tree}", "scripts/daemon-contract.sh in REF"]}' \
      >"$dest/source-contracts.json" || return 1
    cat "$dest/version.txt" >&2
    sha256sum "$legion" "$dest/source-contracts.json" >&2
    return 0
  fi
  "$legion" version --contracts >"$dest/entries.txt" || return 1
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
        "scripts/daemon-contract.sh in REF", "scripts/daemon-contract-order.sh --stamp REF",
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
  sha256sum "$legion" "$dest/source-contracts.json" >&2
}

two_tree_seed_build() {
  local ref=$1 source=$2 seed=$3
  go -C "$source/packages/daemon" build -buildvcs=false -o "$seed" ./cmd/two-tree-seed || {
    printf 'FAIL release-owned-seed-prerequisite: %s cannot build its native fixture (compiler output above)\n' "$ref" >&2
    return 1
  }
  sha256sum "$seed" >&2
}

two_tree_record() {
  local ref=$1 commit=$2 tree=$3 stamp=$4 root=$5 legion=$6 seed=$7 seed_source=$8 files=$9 identity=${10} plugins=${11:-} contract legiond
  mkdir -p "$identity"
  contract=$(jq -er .contract "$files/source-contracts.json") || return 1
  legiond=$(dirname "$legion")/legiond
  cp "$files/version.txt" "$files/entries.txt" "$files/source-api-paths.txt" "$files/source-contracts.json" "$files/seed-sources.json" "$identity/" || return 1
  jq -n --arg ref "$ref" --arg commit "$commit" --arg tree "$tree" --arg stamp "$stamp" \
    --argjson contract "$contract" --argjson sourceContract "$(jq '.contract' "$files/source-contracts.json")" \
    --arg root "$root" --arg legion "$legion" --arg seed "$seed" --arg files "$files" \
    --arg seedSource "$seed_source" --slurpfile seedSources "$files/seed-sources.json" \
    --arg seedDigest "$(if [ -n "$seed" ]; then sha256sum "$seed" | cut -d' ' -f1; fi)" \
    --arg digest "$(sha256sum "$legion" | cut -d' ' -f1)" --rawfile version "$files/version.txt" \
    --arg daemonDigest "$(if [ -f "$legiond" ]; then sha256sum "$legiond" | cut -d' ' -f1; fi)" \
    --rawfile entries "$files/entries.txt" --arg sourceEvidence "$identity/source-contracts.json" \
    --arg sourceDigest "$(sha256sum "$files/source-contracts.json" | cut -d' ' -f1)" --arg plugins "$plugins" \
    '($seedSources[0] | if . == null then . else .templates |= map(.file |= if startswith("/") then . else "\($files)/\(.)" end) end) as $selected |
    {ref:$ref,commit:$commit,tree:$tree,stamp:$stamp,contract:$contract,sourceContract:$sourceContract,
      root:$root,legion:$legion,seed:$seed,seedSources:$selected,version:$version,entries:$entries,sourceEvidence:$sourceEvidence,
      digests:({legion:$digest,"source-contracts":$sourceDigest,"seed-source":$seedSource,"seed-binary":$seedDigest}
        + (if $daemonDigest == "" then {} else {legiond:$daemonDigest} end))}
      + (if $plugins == "" then {} else {plugins:$plugins} end)' >"$identity/build.json"
}

two_tree_build() {
  local root=$1 ref=$2 commit=$3 dest=$4 source=$5 identity=$6 stamp tree source_contract revision seed='' seed_source='' main_basis
  mkdir -p "$dest" "$identity"
  stamp=''
  if git -C "$root" cat-file -e "$commit:scripts/daemon-contract-order.sh" 2>/dev/null; then
    git -C "$root" show "$commit:scripts/daemon-contract-order.sh" >"$dest/daemon-contract-order.sh" || return 1
    stamp=$(cd "$root" && bash "$dest/daemon-contract-order.sh" --stamp "$commit") || return 1
  fi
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
  source_contract=$(bash "$source/scripts/daemon-contract.sh") || return 1
  two_tree_compile "$commit" "$stamp" "$source" "$dest" || return 1
  two_tree_identity "$ref" "$commit" "$tree" "$stamp" "$main_basis" "$source_contract" "$dest/legion" "$dest" || return 1
  printf 'null\n' >"$dest/seed-sources.json" || return 1
  if [ "$source" != "$root" ]; then
    seed_source=$(two_tree_seed_prepare "$root" "$commit" "$source" "$dest" "$source_contract") || return 1
    seed=$dest/seed
    two_tree_seed_build "$ref" "$source" "$seed" || return 1
  fi
  two_tree_record "$ref" "$commit" "$tree" "$stamp" "$source" "$dest/legion" "$seed" "$seed_source" "$dest" "$identity" || return 1
  cp "$identity/build.json" "$dest/build.json" || return 1
}

two_tree_input() {
  local server=$1 client=$2 old=$3 row=$4 backend=$5 via_support=$6 evidence=$7
  jq -n --slurpfile server "$server" --slurpfile client "$client" \
    --slurpfile old "$old" --arg row "$row" --arg backend "$backend" --argjson viaSupport "$via_support" \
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
      | if $viaSupport then .viaSupport = true else . end
      | if env.TWO_TREE_CONTROL == "server-is-client" then .server = .client else . end' \
    >"$evidence/two-tree-input.json"
}

two_tree_prepare() {
  local root=$1 server_ref=$2 old_ref=$3 backend=$4 evidence=$5 via_support=${6:-false} run server_commit client_commit old_commit entry
  local -a fetch
  case $via_support in
    false) ;;
    true)
      if [ -z "$old_ref" ] || [ "$server_ref" != legion-v27.6.0 ]; then
        printf 'FAIL via-support: requires --plugins-ref OLD and --server-ref legion-v27.6.0\n' >&2
        return 2
      fi ;;
    *) printf 'FAIL via-support: expected a boolean mode\n' >&2; return 2 ;;
  esac
  two_tree_require_clean "$root" || return $?
  case ${TWO_TREE_CONTROL:-} in
    ''|server-is-client) ;;
    *) printf 'FAIL tree-identities: unknown TWO_TREE_CONTROL\n' >&2; return 2 ;;
  esac
  run=$(mktemp -d "${TMPDIR:-/tmp}/legion-two-tree.XXXXXXXX") || return 1
  local target_go_dir=$run/target-go
  mkdir -p "$evidence"
  evidence=$(realpath -e -- "$evidence") || return 1
  client_commit=$(git -C "$root" rev-parse HEAD) || return 1
  two_tree_expect "$root" client "$client_commit" "${TWO_TREE_EXPECT_CLIENT_COMMIT:-}" "${TWO_TREE_EXPECT_CLIENT_TREE:-}" || return $?
  server_ref=${server_ref:-$client_commit}
  server_commit=$(two_tree_resolve "$root" "$server_ref") || return $?
  two_tree_expect "$root" server "$server_commit" "${TWO_TREE_EXPECT_SERVER_COMMIT:-}" "${TWO_TREE_EXPECT_SERVER_TREE:-}" || return $?
  if [ "$via_support" = true ] && [ "$server_commit" != 6cece6d2631cdcae657df24b08c873a9acc6e08d ]; then
    printf 'FAIL via-support: legion-v27.6.0 must resolve to canonical support commit 6cece6d2631cdcae657df24b08c873a9acc6e08d\n' >&2
    return 2
  fi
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
  two_tree_input "$run/server/build.json" "$run/client/build.json" "$old_json" "$row" "$backend" "$via_support" "$evidence" || return 1
  printf '%s\n' "$evidence/two-tree-input.json"
}
