# VARIANT=ids: for a main that lacks INFRA-10471, where the agents' list still answers for ids=. MSG=<file>: another message.
# abr-rejoin.sh <first parent> <base> <merged tree> <dir> <keep ref>: the join of the absence change with <base>,
# resolved afresh by abr-trial-resolve.py and abr-trial-texts.py, with the schema patch of the earlier generator run.
A=${1:?}; B=${2:?}; TREE=${3:?}; D=${4:?}; K=${5:?}
N=/legion/scratch/tmp/impl-9354/n15; C=/legion/scratch/tmp/clones/presence-write; E=packages/envoy/internal/dispatch
[ -e "$D" ] && { echo "$D exists"; exit 1; }
for f in packages/envoy-client/src/__tests__/dispatch-execute.test.ts packages/envoy/cmd/dispatch/startup_message_bus.go \
  $E/api/access/agents.go $E/api/access/v2_misc.go "$E/api/access/route_api_v2_agents+get.go" \
  $E/api/apitest/testserver/direct_directory.go $E/api/apitest/testserver/native_sessions.go \
  $E/envoy/direct.go $E/envoy/direct_test.go $E/envoy/role_holders.go \
  packages/envoy/ARCHITECTURE.md packages/envoy/.changes/unreleased/INFRA-9354-native-absence-Added-20270101-190000.yaml; do
  case ${VARIANT:-}:$f in ids:*/api/access/*|ids:*/dispatch-execute.test.ts) continue;; esac
  mkdir -p "$D/$(dirname "$f")"; git -C $C show "$TREE:$f" > "$D/$f" || exit 1
done
GONE=$N/abr-trial.gone; PATCH=$N/abr-trial.schemas.diff; [ -z "${VARIANT:-}" ] || { GONE=/dev/null; PATCH=; }
L=$E/api/tests/legion/agents_list_test.go; mkdir -p "$D/$(dirname $L)"; git -C $C show "$B:$L" > "$D/$L.theirs" || exit 1
python3 -I $N/abr-trial-resolve.py "$D" ${VARIANT:-} && python3 -I $N/abr-trial-texts.py "$D" ${VARIANT:-} || exit 1
find "$D" -name '*.go' -print0 | xargs -0 /usr/local/bin/gofmt -l
bash $N/abr-join-commit.sh "$A" "$B" "$TREE" "${MSG:-$N/abr-trial.msg}" "$K" "$D" $GONE "$PATCH"
