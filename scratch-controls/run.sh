#!/bin/bash
root=$PWD
while IFS=$'\t' read -r arm run; do
  { echo '{"Replace":{'; sep=; while read -r path file; do printf '%s"%s":"%s"' "$sep" "$root/$path" "$root/$file"; sep=,; done < "scratch-controls/$arm/map"; echo '}}'; } > "/tmp/$arm.json"
  echo "=== arm $arm"
  (cd packages/daemon && go test -race -count=1 -v -timeout=30m -overlay "/tmp/$arm.json" -run "$run" ./internal/daemon) > "/tmp/$arm.log" 2>&1
  echo "=== exit $? $arm: $(grep -cE '^ *--- PASS' "/tmp/$arm.log") pass, $(grep -cE '^ *--- FAIL' "/tmp/$arm.log") fail"
  grep -E '^ *--- FAIL|^panic|\.go:[0-9]+:[0-9]+: |_test\.go:[0-9]+: |^(ok|FAIL)' "/tmp/$arm.log" | cut -c1-420
done < scratch-controls/arms
