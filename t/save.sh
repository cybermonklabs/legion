#!/usr/bin/env bash
# usage: save.sh   pushes the test drivers and scripts to scratch/INFRA-10507-tester-7, and the evidence to the issue
set -uo pipefail
D=/legion/scratch/tmp/fd-tester7; cd "$D"
cat > README.md <<'R'
Test drivers of INFRA-10507's tester (task floor-drops, #20221). Not for merge.
t/scratch.sh and t/push.sh make a scratch commit of a head with the two-build tests; t/gated.sh launches them; t/read.sh reads a run.
j/ holds the same for the join with the train's group, with the restore case.
rf/push.sh and rf/launch.sh do the same for the proof that runs a released key fill step by step.
runs.txt names each cluster run. results.md holds the results at the present head. The whole evidence is the file tester-7-tests-scripts-evidence.tar.gz on the issue in Dispatch.
R
{ echo '# Results of tester-7 for #20221 at 33b362e84d and d6c56eef3a'; sed -n '/^### 33b362e84d: ci and store_test/,$p' evidence/evidence.md; } > results.md
export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_INDEX_FILE=$D/w/save.index; rm -f "$GIT_INDEX_FILE"; git read-tree --empty
for f in README.md runs.txt results.md t/*.go t/*.sh t/*.py w/driver.go rf/*.go rf/*.txt rf/*.sh j/*.go j/*.sh j/*.py w/window1[56].sh w/zz_tester_window_test.go; do [ -f "$f" ] || continue; m=100644; [[ $f == *.sh ]] && m=100755; git update-index --add --cacheinfo "$m,$(git hash-object -w "$f"),$f"; done
tree=$(git write-tree); last=$(cat w/saved 2>/dev/null)
if [ -n "$last" ] && [ "$(git rev-parse "$last^{tree}")" = "$tree" ]; then echo "nothing new for the branch: $last"; else
  c=$(git commit-tree "$tree" -m "test(dispatch): test drivers of INFRA-10507's tester, not for merge")
  for i in $(seq 1 60); do [ "$(awk '/MemAvailable/{print $2}' /proc/meminfo)" -gt 1500000 ] && break; sleep 10; done
  timeout 600 git push -f origin "$c:refs/heads/scratch/INFRA-10507-tester-7" 2>&1 | tail -2
  [ "$(git ls-remote origin refs/heads/scratch/INFRA-10507-tester-7 | cut -f1)" = "$c" ] && { echo "$c" > w/saved; echo "saved $c"; } || echo "NOT SAVED"
fi
unset GIT_DIR GIT_INDEX_FILE
mkdir -p evidence/tests evidence/scripts/rf evidence/join evidence/record/join; cp j/*.go j/*.sh j/*.py evidence/join/; cp w/rec-join/*.txt evidence/record/join/; cp t/*.go w/driver.go w/zz_tester_window_test.go rf/*.go evidence/tests/; cp t/*.py t/*.sh w/window15.sh w/window16.sh runs.txt evidence/scripts/; cp rf/*.sh rf/*.txt evidence/scripts/rf/
sum=$(find evidence -type f -exec sha256sum {} + | sort | sha256sum)
if [ "$sum" != "$(cat w/evsum 2>/dev/null)" ]; then
  tar -czf w/tester-7-tests-scripts-evidence.tar.gz evidence &&
    dispatch artifact --issue INFRA-10507 --name tester-7-tests-scripts-evidence.tar.gz --path w/tester-7-tests-scripts-evidence.tar.gz --force 2>&1 | grep -iE 'version|error|refus' | head -3 && echo "$sum" > w/evsum
fi
