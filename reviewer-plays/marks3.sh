cd /legion/scratch/tmp/reviewer; export TMPDIR=$PWD/t
python3 -I t/zz-marks3.py person && cd n3/head/packages/envoy-client && timeout 200 bun test --timeout 30000 ./src/host/zz-marks.test.ts -t "ZZM" 2>&1 | grep -E '^ZZM|^\(fail|rror|^ *[0-9]+ (pass|fail)' | cut -c1-460; rm -f src/host/zz-marks.test.ts
