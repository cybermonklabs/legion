export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${LEGION_TEST_PG_DSN:-}}"
S=/work/out/sbs; mkdir -p $S /work/out/a; base64 -d <<'B64' | tar -xz -C $S
@TAR@
B64
H=$PWD; B=$RT_SECOND_ROOT; M=packages/envoy/internal/dispatch/app/modules.go
echo "EV base $(git -C $B rev-parse HEAD) head $(git -C $H rev-parse HEAD) db ${DISPATCH_TEST_DATABASE_URL:+given}"
git -C $B status --short | head -3 | sed 's/^/EV base dirty /'; git -C $H status --short | head -3 | sed 's/^/EV head dirty /'
git worktree add -q --detach $S/huma HEAD; echo "EV worktree $?"
cd $S/huma && python3 -I $S/unserve.py $M @ROUTES@ && { [ ! -f $S/@SUBJECT@-huma.py ] || python3 -I $S/@SUBJECT@-huma.py; } && git diff --stat | sed 's/^/EV /'
git -c user.name=x -c user.email=x@x -c core.hooksPath=/dev/null commit -qam "Huma reads the routes itself"; echo "EV huma $(git rev-parse HEAD)"
cd $H/packages/envoy && go build -o $S/sbs ./cmd/dispatch-side-by-side; echo "EV build $?"
cd $S
for run in served huma; do
  side=$H; [ $run = huma ] && side=$S/huma
  only=(); subject=@SUBJECT@; narrow=@NARROW@; if [ $run = huma ] && [ -f $S/$subject-huma.json ]; then subject=$subject-huma; narrow=1; fi
  if [ -n "$narrow" ]; then while read -r route; do only+=(--route "$route"); done < <(python3 -I -c 'import json,sys; print(*json.load(open(sys.argv[1]))["routes"],sep="\n")' $S/$subject.json); fi
  echo "EV $run sends ${only[*]:-every route}"
  ./sbs --base $B --head $side --out $S/out-$run --subject $S/$subject.json --steps $S/@SUBJECT@_side_by_side_test.go "${only[@]}" > /work/out/a/$run.txt 2>&1; echo "EV $run exit $?"
  tail -40 /work/out/a/$run.txt | cut -c1-700 | sed "s/^/EV $run /"
  for l in $(grep -l 'FATAL\|panic\|^FAIL\|--- FAIL' $S/out-$run/world-*/*.log 2>/dev/null | head -4); do echo "EV $run $l"; grep -v 'level=' $l | grep -A6 'FATAL\|panic\|--- FAIL' | head -12 | cut -c1-400 | sed "s/^/EV $run   /"; done
  mkdir -p /work/out/a/$run; cp $S/out-$run/report.* $S/out-$run/differing.jsonl /work/out/a/$run/ 2>/dev/null
done
echo "EV done"
