# abr-finish-join.sh <generator log> <keep ref> <branch> <vet name>: the trial join with the generated API files,
# pushed and vetted over all of packages/envoy in five tag sets.
LOG=${1:?}; K=${2:?}; BR=${3:?}; V=${4:?}
I=/legion/scratch/tmp/impl-9354; N=$I/n15; C=/legion/scratch/tmp/clones/presence-write
A=ad80f7ea6f0d5074413c323e41d231b48ad56b10; B=01b571750cfa68a1c7348f647dbc9087fefed694
grep -aqE '^RESULT generator exit 0' "$LOG" && grep -aqE '^RESULT openapi check exit 0' "$LOG" && grep -aqE '^RESULT build exit 0' "$LOG" || { echo "the generator job is not clean"; exit 1; }
sed -n '/^BEGIN-DIFF/,/^END-DIFF/p' "$LOG" | grep -v -- '-DIFF' | tr -d '\n' | base64 -d | gzip -d > "$N/abr-trial.schemas.diff" || exit 1
wc "$N/abr-trial.schemas.diff"; grep -E '^diff --git' "$N/abr-trial.schemas.diff"
TREE=$(git -C $C rev-parse "refs/keep/absence-trial1^{tree}")
bash $N/abr-join-commit.sh $A $B "$TREE" $N/abr-trial.msg "$K" $N/abr-trial $N/abr-trial.gone $N/abr-trial.schemas.diff > $N/abr-finish.out 2>&1 || { tail -5 $N/abr-finish.out; exit 1; }
grep -E '^commit' $N/abr-finish.out; H=$(git -C $C rev-parse "$K")
git -C $C diff --stat refs/keep/absence-trial1 "$H" | cat
git -C $C push --force-with-lease origin "$H:refs/heads/$BR"; echo "push $?"
S='cd packages/envoy; go version; r=0; for t in testhooks testhooks,multiprocess testhooks,twobuild,upkeepbuild testhooks,natslive ""; do go vet ${t:+-tags $t} ./... > /tmp/v 2>&1; e=$?; echo "VET tags ${t:-none} exit $e"; grep -vE "^#|^go: downloading|build constraints exclude all" /tmp/v | head -60; [ $e = 0 ] || r=1; done; go run -tags testhooks ./cmd/dispatch openapi --check; e=$?; echo "OPENAPI check exit $e"; [ $e = 0 ] || r=1; exit $r'
"$LEGION_REMOTE_TEST" --ref "$H" --sh "$S" --cpus 16 --mem 48Gi --title "INFRA-9354 vet $V over all of packages/envoy" --out $I/runs/$V.log > $I/runs/$V.out 2>&1; echo "$V exit $?"
grep -aE 'VET |OPENAPI|\.go:[0-9]+:[0-9]+|^vet:' $I/runs/$V.log | cut -c1-260 | head -80; grep -aoE 'run 202[0-9][0-9TZ]+-[0-9a-f]{12}-[0-9a-f]+' $I/runs/$V.out | sort -u | head -1; tail -2 $I/runs/$V.out | cut -c1-300
echo "trial join $H"
