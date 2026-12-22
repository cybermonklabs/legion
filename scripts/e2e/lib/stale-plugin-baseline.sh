# shellcheck shell=bash disable=SC2034 # head_sha, old_sha, stamp and old_stamp are the caller's outputs
# Sourced by the stale-plugin proof, its controls and the no-install proof. No fetch, build or
# process lifecycle here.
# stale_plugin_baseline ROOT [OLD_REV] sets head_sha, old_sha, stamp and old_stamp on success.
# An explicit OLD_REV is resolved exactly, its tree must not hold the repair yet, and HEAD's history
# must hold it. Otherwise keep a distinct, supported, lower-contract merge base only when it
# precedes the repair on main's history held by HEAD; fall back to the first parent of that
# history's stale-plugin-drain introduction. See docs/lib/stale-plugin-baseline.md.

# The daemon API contract entry the repair adds, matched by its slug, so a merge that gives it a
# new id needs no change here and selects the same old side: a tree that holds one already has the
# repair. A Git :(glob) `*` stops at `/` and bash's does not; both match the same files because
# ls-tree lists only api's direct children.
stale_plugin_drain_glob='packages/daemon/internal/api/contract_[0-9]*_stale-plugin-drain.go'

stale_plugin_baseline_error() {
  printf 'stale-plugin baseline: %s\n' "$*" >&2
  return 1
}

# stale_plugin_drain_entries ROOT REV prints each stale-plugin-drain contract entry of REV's tree,
# one path a line.
stale_plugin_drain_entries() {
  local listing path
  listing=$(git -C "$1" ls-tree --name-only "$2" -- "${stale_plugin_drain_glob%/*}/") || return 1
  while IFS= read -r path; do
    # shellcheck disable=SC2053 # the glob is the pattern
    if [[ "$path" == $stale_plugin_drain_glob ]]; then
      printf '%s\n' "$path"
    fi
  done <<<"$listing"
}

# stale_plugin_one_drain_entry ROOT HEAD refuses, naming what it found, unless HEAD's tree, the
# fixed side's, holds exactly one stale-plugin-drain contract entry: with none HEAD has no repair
# to prove, and two are a new id whose merge kept the old entry, which counts the repair twice in
# HEAD's contract.
stale_plugin_one_drain_entry() {
  local entries
  entries=$(stale_plugin_drain_entries "$1" "$2") || {
    stale_plugin_baseline_error "cannot list the daemon API contract entries of HEAD $2"
    return 1
  }
  [ -n "$entries" ] || {
    stale_plugin_baseline_error "HEAD $2 holds no stale-plugin-drain contract entry ($stale_plugin_drain_glob)"
    return 1
  }
  [[ "$entries" != *$'\n'* ]] || {
    stale_plugin_baseline_error "HEAD $2 holds more than one stale-plugin-drain contract entry: ${entries//$'\n'/, }"
    return 1
  }
}

# stale_plugin_before_repair ROOT REV refuses REV, naming why, when its tree already holds a
# stale-plugin-drain contract entry: the unfixed arm and the old plugin client both stand for code
# from before the repair.
stale_plugin_before_repair() {
  local repair_held
  repair_held=$(stale_plugin_drain_entries "$1" "$2") || {
    stale_plugin_baseline_error "cannot read whether the old side $2 holds a stale-plugin-drain contract entry"
    return 1
  }
  [ -z "$repair_held" ] || {
    stale_plugin_baseline_error "the old side $2 already holds the stale-plugin-drain contract entry ${repair_held//$'\n'/, }: name a commit from before the repair"
    return 1
  }
}

# stale_plugin_ancestor ROOT REV refuses REV, naming why, unless HEAD's history holds it: the fixed
# side's boot migrates the old side's store as an upgrade does, so an old side HEAD did not grow
# from would give it a store that HEAD's history never made.
stale_plugin_ancestor() {
  local status=0
  git -C "$1" merge-base --is-ancestor "$2" HEAD || status=$?
  case "$status" in
    0) ;;
    1)
      stale_plugin_baseline_error "the old side $2 is not an ancestor of HEAD: name a commit of HEAD's history"
      return 1
      ;;
    *)
      stale_plugin_baseline_error "cannot read whether the old side $2 is an ancestor of HEAD"
      return 1
      ;;
  esac
}

# stale_plugin_migrations ROOT REV DIR takes REV's store migrations directory into DIR, which it
# makes: by name, the migration files a daemon built from REV applies at its boot. A version names
# when its migration was written, not when it merged, so a newer tree can hold one numbered below
# REV's newest that REV's tree lacks; the files are the only record of what REV's store holds.
stale_plugin_migrations() {
  local migrations_tree=packages/daemon/internal/store/migrations
  git -C "$1" rev-parse --verify --quiet "$2:$migrations_tree" >/dev/null || {
    stale_plugin_baseline_error "the tree of $2 holds no store migration"
    return 1
  }
  { mkdir -p "$3" && git -C "$1" archive "$2:$migrations_tree" | tar -x -C "$3"; } || {
    stale_plugin_baseline_error "cannot take the store migrations of $2 into $3"
    return 1
  }
  compgen -G "$3/*.up.sql" >/dev/null || {
    stale_plugin_baseline_error "the tree of $2 holds no store migration"
    return 1
  }
}

# Read the same numeric projection as plugin packing, not the stamp's list of entry ids.
stale_plugin_baseline_contract() {
  local baseline_number
  baseline_number=$(bash "$1/scripts/daemon-contract.sh" "$2") || {
    stale_plugin_baseline_error "cannot read the numeric contract of $2"
    return 1
  }
  [[ "$baseline_number" =~ ^[0-9]+$ ]] || {
    stale_plugin_baseline_error "the numeric contract of $2 is not an integer: '$baseline_number'"
    return 1
  }
  printf '%s\n' "$baseline_number"
}

stale_plugin_baseline() {
  if [ "$#" -lt 1 ] || [ "$#" -gt 2 ] || [ -z "$1" ]; then
    stale_plugin_baseline_error 'usage: stale_plugin_baseline ROOT [OLD_REV]'
    return 1
  fi
  if [ "$#" -eq 2 ] && [ -z "$2" ]; then
    stale_plugin_baseline_error 'OLD_REV must not be empty'
    return 1
  fi
  local baseline_root=$1 baseline_head baseline_old baseline_head_contract baseline_old_contract
  local baseline_main baseline_merge baseline_line baseline_held='' baseline_commit baseline_status
  local baseline_added baseline_intro baseline_before='' baseline_stamp baseline_old_stamp baseline_shallow
  baseline_head=$(git -C "$baseline_root" rev-parse --verify --end-of-options 'HEAD^{commit}') || {
    stale_plugin_baseline_error 'HEAD names no commit of this repository'
    return 1
  }
  baseline_shallow=$(git -C "$baseline_root" rev-parse --is-shallow-repository) || {
    stale_plugin_baseline_error 'cannot read whether this repository is shallow'
    return 1
  }
  if [ "$baseline_shallow" != false ]; then
    stale_plugin_baseline_error 'history is shallow; fetch the complete history of HEAD and main before selecting the old side'
    return 1
  fi
  baseline_head_contract=$(stale_plugin_baseline_contract "$baseline_root" "$baseline_head") || return 1
  stale_plugin_one_drain_entry "$baseline_root" "$baseline_head" || return 1
  if [ "$#" -eq 2 ]; then
    baseline_old=$(git -C "$baseline_root" rev-parse --verify --end-of-options "$2^{commit}" 2>/dev/null) || {
      stale_plugin_baseline_error "--old-commit '$2' names no commit of this repository"
      return 1
    }
    [ "$baseline_old" != "$baseline_head" ] || {
      stale_plugin_baseline_error "the old side $baseline_old is HEAD itself: name an older commit with --old-commit"
      return 1
    }
    stale_plugin_before_repair "$baseline_root" "$baseline_old" || return 1
    baseline_old_contract=$(stale_plugin_baseline_contract "$baseline_root" "$baseline_old") || return 1
  else
    baseline_main=$(git -C "$baseline_root" rev-parse --verify --end-of-options 'refs/remotes/origin/main^{commit}') || {
      stale_plugin_baseline_error 'origin/main names no commit; fetch the history of HEAD and main'
      return 1
    }
    baseline_merge=$(git -C "$baseline_root" merge-base "$baseline_head" "$baseline_main") || {
      stale_plugin_baseline_error 'HEAD and origin/main have no merge base, or Git could not read it'
      return 1
    }
    baseline_old_contract=$(stale_plugin_baseline_contract "$baseline_root" "$baseline_merge") || return 1
    # As daemon-contract-order.sh does, find the newest main first-parent commit HEAD holds.
    # Main may already be ahead of this PR: its newer repair is not a boundary HEAD holds.
    baseline_line=$(git -C "$baseline_root" rev-list --first-parent "$baseline_main") || {
      stale_plugin_baseline_error 'cannot read main first-parent history'
      return 1
    }
    for baseline_commit in $baseline_line; do
      if git -C "$baseline_root" merge-base --is-ancestor "$baseline_commit" "$baseline_head"; then
        baseline_held=$baseline_commit
        break
      else
        baseline_status=$?
        [ "$baseline_status" -eq 1 ] || {
          stale_plugin_baseline_error "cannot read whether HEAD holds main commit $baseline_commit"
          return 1
        }
      fi
    done
    [ -n "$baseline_held" ] || {
      stale_plugin_baseline_error "HEAD holds no commit of main's first-parent history"
      return 1
    }
    # A two-parent merge introduces the entry against MAIN's parent, not the branch's entry parent,
    # which may already contain the implementation. Later unrelated entries do not move this boundary.
    baseline_added=$(git -C "$baseline_root" log --first-parent --diff-merges=first-parent \
      --diff-filter=A --reverse --format=%H "$baseline_held" -- ":(glob)$stale_plugin_drain_glob") || {
      stale_plugin_baseline_error "cannot read the first-parent introduction of a stale-plugin-drain contract entry"
      return 1
    }
    baseline_intro=${baseline_added%%$'\n'*}
    if [ -n "$baseline_intro" ]; then
      baseline_before=$(git -C "$baseline_root" rev-parse --verify "$baseline_intro^1" 2>/dev/null) || {
        stale_plugin_baseline_error "the first-parent introduction $baseline_intro has no first parent for a pre-repair baseline"
        return 1
      }
    fi
    baseline_old=''
    if [ "$baseline_merge" != "$baseline_head" ] &&
      [ "$baseline_old_contract" -ge 48 ] && [ "$baseline_old_contract" -lt "$baseline_head_contract" ]; then
      if git -C "$baseline_root" merge-base --is-ancestor "$baseline_merge" "${baseline_before:-$baseline_held}"; then
        baseline_old=$baseline_merge
      else
        baseline_status=$?
        [ "$baseline_status" -eq 1 ] || {
          stale_plugin_baseline_error "cannot check whether merge base $baseline_merge is pre-repair"
          return 1
        }
      fi
    fi
    if [ -z "$baseline_old" ]; then
      [ -n "$baseline_before" ] || {
        stale_plugin_baseline_error "no pre-repair baseline: the merge base is not a distinct supported lower-contract pre-repair commit, and main's history held by HEAD has no introduction of a stale-plugin-drain contract entry"
        return 1
      }
      baseline_old=$baseline_before
      baseline_old_contract=$(stale_plugin_baseline_contract "$baseline_root" "$baseline_old") || return 1
    fi
    [ "$baseline_old_contract" -lt "$baseline_head_contract" ] || {
      stale_plugin_baseline_error "baseline $baseline_old contract $baseline_old_contract is not below HEAD's contract $baseline_head_contract"
      return 1
    }
  fi
  [ "$baseline_old_contract" -ge 48 ] || {
    stale_plugin_baseline_error "the old side speaks contract $baseline_old_contract, below 48, the contract the activity route arrived at"
    return 1
  }
  [ "$baseline_old_contract" != "$baseline_head_contract" ] || {
    stale_plugin_baseline_error "both sides speak contract $baseline_old_contract, so no claim of the old side is stale"
    return 1
  }
  # Both stamps must be readable before either caller builds a daemon, driver or plugin.
  baseline_stamp=$(cd "$baseline_root" && bash scripts/daemon-contract-order.sh --stamp "$baseline_head") || {
    stale_plugin_baseline_error "cannot read the contract stamp of HEAD $baseline_head"
    return 1
  }
  baseline_old_stamp=$(cd "$baseline_root" && bash scripts/daemon-contract-order.sh --stamp "$baseline_old") || {
    stale_plugin_baseline_error "cannot read the contract stamp of the old side $baseline_old"
    return 1
  }
  [ "$#" -ne 2 ] || stale_plugin_ancestor "$baseline_root" "$baseline_old" || return 1
  head_sha=$baseline_head old_sha=$baseline_old stamp=$baseline_stamp old_stamp=$baseline_old_stamp
}
