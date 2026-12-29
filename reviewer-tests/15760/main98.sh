set -u
W=/legion/workspaces/cybermonklabs/legion/infra-8612; r=/legion/scratch/tmp/rev15760/run/packages/daemon; o=/legion/scratch/tmp/rev15760c; B=e8740a8be868; P=packages/daemon/internal/claudebridge
t=$(mktemp -d); git -C $W archive $B $P | tar -x -C $t
d=$r/internal/claudebridgemain; rm -rf $d; mkdir -p $d; cp -r $t/$P/testdata $d/; cp $t/$P/*_test.go $d/
for f in $r/internal/claudebridge/*.go; do case $f in *_test.go) ;; *) cp $f $d/;; esac; done
echo "main's test files: $(ls $d/*_test.go | wc -l), tests: $(grep -hE '^func Test' $d/*_test.go | wc -l)"
cd $r; export GOFLAGS=-p=2 GOMEMLIMIT=2GiB GOMAXPROCS=3
timeout 400 go test -c -o $o/main98.test ./internal/claudebridgemain 2>&1 | tail -12
cd $d && timeout 400 $o/main98.test -test.v > $o/main98.log 2>&1; echo "exit $?"; echo "passed $(grep -cE '^--- PASS' $o/main98.log), failed $(grep -cE '^--- FAIL' $o/main98.log), skipped $(grep -cE '^--- SKIP' $o/main98.log)"; grep -E '^ *--- FAIL' $o/main98.log | head
