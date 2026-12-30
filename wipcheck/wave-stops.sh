#!/usr/bin/env bash
# wave-stops.sh HEAD DISK CLASS MORE (PLAN SESSIONS REPS LENGTHS PLACE)...: waves with a standstill made on purpose, or watched for one.
# The plan "native" takes its values of commit_delay as LENGTHS, and off or half as PLACE (the waves with a new access list). DISK is local, network or any.
# The plan "kinds" is "native" with a third kind of wave, whose lists are over. The plan "known" has waves of known sessions alone and no old path. MORE names the further sides as NAME=COMMIT or NAME=COMMIT:PATCH, with commas between them, or is -;
# with a side named native, joined or repaired the tree's own commit is no side.
# The plan "answers" has the store of Dispatch's answer about one person, a full member, stand still from the question on, then asks about the same person as held, then signs in alone.
# The plan "answers-known" is "answers" with waves of known sessions.
# The plans "fresh-legacy" and "fresh-native" have waves of new sessions alone, whose people's answers run out within the wave; "fresh-legacy" offers the old path alone.
# A plan with "-turned" at its end sets the sides of MORE up in the reverse order.
# The plan "alone" makes SESSIONS single sign-ins on each side in turn, new and then known.
# The plan "singles" is the tester's: single sign-ins on each side in turn, then at once with each stall of LENGTHS. "singles-legacy" offers the old path alone.
set -uo pipefail
export GOMAXPROCS=8 LEGION_FOLLOWER_RUN_CLASS=$3 LEGION_FOLLOWER_RUN_CPUS=16 LEGION_FOLLOWER_RUN_MEMORY=40Gi LEGION_FOLLOWER_RUN_POSTGRES_CPUS=8 LEGION_FOLLOWER_RUN_POSTGRES_MEMORY=4Gi LEGION_FOLLOWER_RUN_POSTGRES_DISK=24Gi
E=/work/follower-evidence; mkdir -p "$E"; head=$1 disk=$2 sides=$4; [ "$sides" != - ] || sides=; shift 4
echo "STOPS_TREE $(git diff --name-only "$head" HEAD -- . ':!wipcheck' | tr '\n' ' ')"
df -h /work | sed 's/^/STOPS_DISK /'; grep ' /work ' /proc/mounts | cut -c1-200 | sed 's/^/STOPS_DISK /'
here=network; grep -q '^/dev/md[0-9]* /work ' /proc/mounts && here=local; echo "STOPS_HERE $here $(ls /sys/block | tr '\n' ' ')"; [ "$disk" = any ] || [ "$disk" = $here ] || { echo STOPS_WRONG_DISK; exit 75; }
case ",$sides" in *,native=*|*,joined=*|*,repaired=*) export LEGION_FOLLOWER_HEAD=off ;; esac
rc=0
while [ $# -ge 5 ]; do
  n=$1-$2; more=${sides//,/ }
  case $1 in *-turned) more=$(tr ' ' '\n' <<<"$more" | tac | tr '\n' ' '); more=${more% }; set -- "${1%-turned}" "${@:2}" ;; esac
  [ "$1" = stops ] && [ -z "$more" ] && more='c65258bb=65258bb2fefa40652fbdaddb3faa5b8662d0a88c cd7c39ff=d7c39fffa4a9ccdb801acebe5a50991aca0e7e2f'
  lengths=$4 place=$5; unset LEGION_FOLLOWER_COMMIT_DELAYS LEGION_FOLLOWER_APPLY LEGION_FOLLOWER_PEOPLE LEGION_FOLLOWER_KIND LEGION_FOLLOWER_PHASES LEGION_FOLLOWER_OLD_PATH LEGION_FOLLOWER_STORED_REPS LEGION_FOLLOWER_STALL_MS LEGION_FOLLOWER_NATIVE; plan=$1
  if [ "$1" = stops ] && [ -n "$sides" ]; then export LEGION_FOLLOWER_PEOPLE=40 LEGION_FOLLOWER_KIND=full LEGION_FOLLOWER_STORED_REPS=$3; fi
  if [ "$1" = answers ] || [ "$1" = answers-known ] || [ "$1" = alone ]; then export LEGION_FOLLOWER_KIND=full; fi
  if [ "$1" = answers-known ]; then plan=answers; export LEGION_FOLLOWER_PHASES=stored; fi
  if [ "$1" = native ] || [ "$1" = kinds ] || [ "$1" = known ]; then plan=native lengths=0 place=1000; export LEGION_FOLLOWER_COMMIT_DELAYS=$4 LEGION_FOLLOWER_APPLY=$5 LEGION_FOLLOWER_PEOPLE=40 LEGION_FOLLOWER_KIND=full; case $1 in kinds) export LEGION_FOLLOWER_PHASES=first,stored,over ;; known) export LEGION_FOLLOWER_PHASES=stored LEGION_FOLLOWER_OLD_PATH=off ;; esac; fi
  case $1 in fresh-*) plan=fresh; export LEGION_FOLLOWER_PEOPLE=40 LEGION_FOLLOWER_KIND=full; [ "$1" = fresh-native ] || export LEGION_FOLLOWER_NATIVE=off ;; esac
  case $1 in singles*) plan=singles lengths=0; [ "$1" = singles ] || export LEGION_FOLLOWER_NATIVE=off; export LEGION_FOLLOWER_STALL_MS=$4 LEGION_FOLLOWER_PEOPLE=40 LEGION_FOLLOWER_KIND=full LEGION_FOLLOWER_OLD_PATH=off ;; esac
  mkdir -p "$E/$n"; (until [ -f "$E/$n/events.jsonl" ]; do sleep 2; done; exec tail -n +1 -f "$E/$n/events.jsonl") > >(sed -u 's/^/STOPS_EVENT /') & events=$!
  LEGION_FOLLOWER_PLAN=$plan LEGION_FOLLOWER_REPS=$3 LEGION_FOLLOWER_LENGTHS=$lengths LEGION_FOLLOWER_MIDDLE_MS=$place LEGION_FOLLOWER_MORE=$more \
    bash scripts/e2e/login-dispatch-follower.sh --case wave --baseline 411d3e33feb49c622ec6e179eda24139238fcd2c --sessions "$2" --rounds 1 --evidence-dir "$E/$n" >"$E/$n.log" 2>&1
  grep -aE '^(--- (PASS|FAIL):|FAIL|panic:|login-dispatch-follower:)|^[^ ]*\.go:[0-9]+:[0-9]+:|^    zz_follower_(stops|measure)_test\.go:[0-9]+: [^>]' "$E/$n.log" | cut -c1-900
  sleep 2; kill "$events" 2>/dev/null
  grep -q '^--- PASS: TestFollowerLoad' "$E/$n.log"; r=$?; echo "STOPS_${n}_EXIT $r"; [ "$r" = 0 ] || rc=1
  gzip -f "$E/$n.log" "$E/$n/driver.log"; shift 5
done
exit $rc
