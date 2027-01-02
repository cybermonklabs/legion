#!/bin/bash
# usage: drive.sh <legion binary> <label>
BIN=$1; echo "######## $2"
R=$(mktemp -d); export HOME=$R/home XDG_STATE_HOME=$R/state; mkdir -p $HOME $XDG_STATE_HOME/legion $R/sd $R/sd2
REG=$XDG_STATE_HOME/legion/legions.json
for n in DEMO OTHER; do cat > $R/$n.yaml <<Y
project: $n
state_dir: $R/sd
bind: 127.0.0.1
port: 1
postgres_dsn: postgres://legion@127.0.0.1:1/legion
Y
done
printf '#!/bin/sh\necho "STUB LEGIOND STARTED: $*"\n' > "$(dirname "$BIN")/legiond"; chmod +x "$(dirname "$BIN")/legiond"
boot=$(cat /proc/sys/kernel/random/boot_id); echo "boot_id=$boot uid=$(id -u)"
kstart(){ sed 's/.*) //' /proc/$1/stat | cut -d' ' -f20; }
sleep 600 & LIVE=$!; sleep 600 & LIVE2=$!
ST=2026-12-01T00:00:00Z
entry(){ echo "{\"team\":\"$1\",\"configPath\":\"$R/$1.yaml\",\"pid\":$2,\"port\":1,\"bind\":\"127.0.0.1\",\"stateDir\":\"$3\",\"startedAt\":\"$ST\"}"; }
idfile(){ echo "$1/.legion-identity-$(printf %s "$2" | sha256sum | cut -d' ' -f1).json"; }
run(){ echo "--- $*"; out=$("$BIN" "$@" 2>&1); c=$?; echo "$out" | tail -4; echo "exit=$c live=$(kill -0 $LIVE 2>/dev/null && echo yes || echo no) teams=$(jq -c '[.[]|"\(.team):\(.pid)"]' $REG)"; }
both(){ run status DEMO; run restart DEMO; run stop --config $R/DEMO.yaml; }
echo "== 1 live pid, no identity file; a second project's entry beside it"
reset(){ echo "[$1]" > $REG; }
reset "$(entry DEMO $LIVE $R/sd),$(entry OTHER $LIVE2 $R/sd2)"; both
run legions
for d in '{broken' '{}' '{"team":"DEMO","pid":'$LIVE',"startedAt":"'$ST'","processStart":"","control":"/x"}' '{"team":"DEMO","pid":1,"startedAt":"'$ST'","processStart":"a","control":"/x"}'; do
 echo "== 2 live pid, damaged identity: $d"; echo "$d" > "$(idfile $R/sd DEMO)"; reset "$(entry DEMO $LIVE $R/sd)"; both; done
rm -f "$(idfile $R/sd DEMO)"
echo "== 3 dead pid, no identity"; sleep 0 & D=$!; wait $D; reset "$(entry DEMO $D $R/sd),$(entry OTHER $LIVE2 $R/sd2)"; run status DEMO; run stop --config $R/DEMO.yaml
for p in 0 -1; do echo "== 4 pid $p"; reset "$(entry DEMO $p $R/sd)"; run status DEMO; run stop --config $R/DEMO.yaml; done
echo "== 5 identity names another start (pid reused)"; echo '{"team":"DEMO","pid":'$LIVE',"startedAt":"'$ST'","processStart":"1","control":"/x","revision":"r"}' > "$(idfile $R/sd DEMO)"; reset "$(entry DEMO $LIVE $R/sd)"; run status DEMO; run stop --config $R/DEMO.yaml
echo "== 5b a valid identity of a live process"; echo '{"team":"DEMO","pid":'$LIVE',"startedAt":"'$ST'","processStart":"linux:'$boot:$(kstart $LIVE)'","control":"'$R'/none.sock","revision":"r"}' > "$(idfile $R/sd DEMO)"; reset "$(entry DEMO $LIVE $R/sd)"; both
echo "== 5c a live process of another user (pid 1), no identity"; rm -f "$(idfile $R/sd DEMO)"; reset "$(entry DEMO 1 $R/sd)"; both
echo "== 5d a live pid whose state directory is gone"; reset "$(entry DEMO $LIVE $R/no-such-dir)"; both
echo "== 6 not registered"; reset ""; run status DEMO; run stop --config $R/DEMO.yaml
echo "== 7 a live process whose name is legion, no identity"; cp $(command -v sleep) $R/legion; $R/legion 600 & LIVE=$!; sleep 0.5; rm -f "$(idfile $R/sd DEMO)"; reset "$(entry DEMO $LIVE $R/sd)"; both
kill $LIVE2; pkill -P $$ sleep; kill $LIVE; rm -rf "$R"
