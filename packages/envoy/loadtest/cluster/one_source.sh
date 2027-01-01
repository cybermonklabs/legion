# shellcheck shell=bash

cmd_one_source_lists() {
  local file="" dir=$CLUSTER_ROOT/one-source-lists flag carried='{}'
  while (($# > 0)); do
    case $1 in
      --)
        shift
        break
        ;;
      --*)
        (($# >= 2)) || die "one-source-lists: $1 needs a file"
        [ -f "$2" ] || die "one-source-lists: $1 '$2' is not a file"
        flag=${1#--}
        [ "$flag" != cluster-file ] || file=$2
        carried=$(jq -c --arg flag "{file:$flag}" --arg path "$2" '. + {($flag): $path}' <<<"$carried") ||
          die "one-source-lists: the names of the files could not be read"
        shift 2
        ;;
      *) die "one-source-lists: '$1' is neither a file with its flag nor behind the --, where loadgen's own flags stand" ;;
    esac
  done
  [ -n "$file" ] || die "one-source-lists: --cluster-file FILE is required: how loadgen one-source-lists starts, moves and stops the run's servers and sends its load"
  mkdir -p -m 0700 -- "$dir" || die "one-source-lists: $dir could not be made"
  jq --argjson carried "$carried" 'walk(if type == "string" then reduce ($carried | to_entries[]) as $f (.; split($f.key) | join($f.value)) else . end)' "$file" >"$dir/cluster.json" ||
    die "one-source-lists: --cluster-file is not JSON"
  ! grep -qF '{file:' "$dir/cluster.json" ||
    die "one-source-lists: --cluster-file names a file that no flag gives: $(grep -oE '\{file:[a-z-]+\}' "$dir/cluster.json" | sort -u | tr '\n' ' ')"
  export LOADTEST_LOG_RUN=${LOADTEST_LOG_RUN:-}
  "${LOADTEST_CLUSTER_LOADGEN:-$INCLUSTER_LOADGEN}" one-source-lists -cluster-file "$dir/cluster.json" -dir "$dir" "$@"
}
