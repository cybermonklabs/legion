cd /legion/scratch/tmp/reviewer; export TMPDIR=$PWD/t
P=n4/head/packages
run() { (cd $P/$2 && timeout 400 bun test --timeout 60000 ./$3 ${4:+-t "$4"}) > t/n5-$1.out 2>&1; echo "== $1"; grep -hE '^\(fail\)|^ *[0-9]+ (pass|fail)|rror: Cannot|^ZZ' t/n5-$1.out | cut -c1-260; }
run zz envoy-client src/host/zz-again.test.ts ZZAGAIN
run saved envoy-client src/host/saved-follows.test.ts
run host envoy-client src/host/session-mail-host.test.ts
run removals envoy-client src/host/removals.test.ts
run native claude-envoy tests/claude-native-mail.test.ts
run two claude-envoy tests/harness-two-processes.test.ts
echo N5 DONE
