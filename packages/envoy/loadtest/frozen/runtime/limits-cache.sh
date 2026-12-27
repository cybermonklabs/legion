#!/usr/bin/env bash

frozen_limits_scripts_prepare() {
  local frozen=$1 commit=$2 repo=$3 cache checkout scripts tmp line bucket='' assignments=0 upload_buckets=0 listing mode type blob path actual
  : "${COPY_BUCKET:?runtime/limits-cache.sh: COPY_BUCKET must name the pinned archive bucket}"
  export COPY_BUCKET
  [[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo "limits-cache: LIMITS_SCRIPTS '$commit' is no full commit id" >&2; return 1; }
  [ -n "${FROZEN_LIMITS_CACHE:-}" ] || { echo 'limits-cache: FROZEN_LIMITS_CACHE must name a cache directory outside the frozen checkout' >&2; return 1; }
  case $FROZEN_LIMITS_CACHE in
    /*) ;;
    *) echo "limits-cache: FROZEN_LIMITS_CACHE '$FROZEN_LIMITS_CACHE' must be an absolute path" >&2; return 1 ;;
  esac
  checkout=$(cd -- "$frozen" && pwd -P) || return 1
  checkout=$(env -u GIT_DIR -u GIT_WORK_TREE -u GIT_COMMON_DIR git -C "$checkout" rev-parse --show-toplevel 2> /dev/null) ||
    { echo 'limits-cache: cannot establish the owning checkout from Git' >&2; return 1; }
  checkout=$(cd -- "$checkout" && pwd -P) || return 1
  cache=$(realpath -m -- "$FROZEN_LIMITS_CACHE") || return 1
  case $cache in
    "$checkout" | "$checkout"/*)
      echo "limits-cache: FROZEN_LIMITS_CACHE '$cache' must be outside the frozen checkout '$checkout'" >&2
      return 1
      ;;
  esac
  mkdir -p "$cache" || return 1
  scripts=$cache/$commit
  if [ ! -d "$scripts" ]; then
    tmp=$(mktemp -d "$cache/.staging-$commit.XXXXXX") || return 1
    if ! git --git-dir="$repo" archive "$commit" packages/envoy/loadtest/limits-job | tar -x -C "$tmp" ||
      ! (cd "$tmp" && find packages/envoy/loadtest/limits-job -type f | LC_ALL=C sort | xargs -r sha256sum > .source-files.sha256) ||
      [ ! -s "$tmp/.source-files.sha256" ]; then
      rm -rf "$tmp"
      return 1
    fi
    if ! mv -T "$tmp" "$scripts" 2> /dev/null; then
      rm -rf "$tmp"
    fi
  fi
  listing=$(find -P "$scripts" -type l -print -quit) || return 1
  [ -z "$listing" ] || { echo 'limits-cache: staged sources must not contain symbolic links' >&2; return 1; }
  [ -f "$scripts/.source-files.sha256" ] || { echo "limits-cache: $scripts lacks its source digest manifest" >&2; return 1; }
  (cd "$scripts" && sha256sum -c --quiet .source-files.sha256) || { echo "limits-cache: $scripts changed after staging" >&2; return 1; }
  [ "$(git --git-dir="$repo" rev-parse --verify "$commit^{commit}")" = "$commit" ] ||
    { echo 'limits-cache: LIMITS_SCRIPTS does not resolve to its pinned commit' >&2; return 1; }
  listing=$(git --git-dir="$repo" ls-tree -r "$commit" packages/envoy/loadtest/limits-job) || return 1
  [ -n "$listing" ] || { echo 'limits-cache: LIMITS_SCRIPTS holds no limits-job sources' >&2; return 1; }
  while IFS=$'\t' read -r line path; do
    read -r mode type blob <<< "$line"
    [ "$type" = blob ] && [ -f "$scripts/$path" ] ||
      { echo 'limits-cache: pinned archive source is missing or is not a blob' >&2; return 1; }
    actual=$(git --git-dir="$repo" hash-object --no-filters "$scripts/$path") || return 1
    [ "$actual" = "$blob" ] ||
      { echo 'limits-cache: archived file differs from its LIMITS_SCRIPTS blob' >&2; return 1; }
  done <<< "$listing"
  while IFS= read -r line; do
    if [[ $line =~ ^BUCKET=([a-z0-9][a-z0-9.-]+)$ ]]; then
      bucket=${BASH_REMATCH[1]}
      assignments=$((assignments + 1))
    fi
  done < "$scripts/packages/envoy/loadtest/limits-job/lib.sh"
  [ "$assignments" = 1 ] && [ "$COPY_BUCKET" = "$bucket" ] ||
    { echo 'limits-cache: COPY_BUCKET does not match the pinned limits-job/lib.sh bucket' >&2; return 1; }
  while IFS= read -r line; do
    if [[ $line =~ https://storage\.googleapis\.com/upload/storage/v1/b/([a-z0-9][a-z0-9.-]+)/o\? ]]; then
      upload_buckets=$((upload_buckets + 1))
      [ "$COPY_BUCKET" = "${BASH_REMATCH[1]}" ] ||
        { echo 'limits-cache: COPY_BUCKET does not match the pinned limits-job/stage.sh bucket' >&2; return 1; }
    fi
  done < "$scripts/packages/envoy/loadtest/limits-job/stage.sh"
  [ "$upload_buckets" = 1 ] ||
    { echo 'limits-cache: COPY_BUCKET has no unique pinned upload URL in limits-job/stage.sh' >&2; return 1; }
  frozen_limits_scripts_dir=$scripts
}

# frozen_limits_job_settings JOB: the two settings of c-v1-same's reads as the rendered Job holds them.
# make-part.sh takes them from the environment, and one at an older LIMITS_SCRIPTS takes neither, so
# the params alone do not say what the Job runs with.
frozen_limits_job_settings() {
  jq -r '[.spec.template.spec.containers[].env[]? | {(.name): .value}] | add // {} |
    "V1SAME_PARALLEL=\(.V1SAME_PARALLEL // "unset") V1SAME_LARGEST_MAX=\(.V1SAME_LARGEST_MAX // "unset")"' "$1"
}
