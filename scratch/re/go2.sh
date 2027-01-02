export LEGION_REMOTE_TEST_MIRROR=$TMPDIR/re/mirror.git; cd $TMPDIR/re; name=$1; s=$2; shift 2
G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git"
args=(); for l in "$@"; do args+=(--bazel "$l"); done
timeout 3500 "$LEGION_REMOTE_TEST" --ref "$s" --out "$TMPDIR/re/$name.log" --tail 5 --title "INFRA-8402 the editor's reading" "${args[@]}" > "$TMPDIR/re/$name.run" 2>&1; echo "exit $?"
sed 's/\x1b\[[0-9;]*m//g' $name.log > $name.txt; tail -3 $name.run | cut -c1-300; grep -n "^FAIL: \|^--- FAIL\|^    --- FAIL\|_test.go:[0-9]*:[0-9]*: \|error: " $name.txt | sed 's/ (see.*//' | sort -u -k2 | cut -c1-260 | head -60; grep "^//.*\(PASSED\|FAILED\|TIMEOUT\)" $name.txt | cut -c1-200
