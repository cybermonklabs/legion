ROOT=$PWD; T="$TMPDIR"; export GOWORK=off GOFLAGS=-p=6; C=./internal/dispatch/doctext/compare
show() { echo "=== $1 $2"; grep -av '^2027/\|^testdb\|^storetest\|cloned from\|go: downloading' "$3" | cut -c1-"${4:-900}" | head -c "${5:-20000}"; echo; }
cd $ROOT; /work/bin/rt-npm-cache bun install --frozen-lockfile > $T/install 2>&1; s=$?; tail -3 $T/install > $T/i; show INSTALL $s $T/i
cd $ROOT/packages/envoy
go test -tags testhooks -vet=off -run '^$' $C/... ./internal/dispatch/doctext/... ./internal/dispatch/pmdoc ./cmd/dispatch > $T/built 2>&1; s=$?; grep -v '^ok\|no test files\|go: downloading' $T/built > $T/b; show BUILT $s $T/b; [ $s = 0 ] || exit 1
go test -tags testhooks $C/... -skip 'TestBothCopiesAgreeOnGeneratedDocuments|TestControlTexts|TestComparedFiles' > $T/own 2>&1; show OWN $? $T/own 1200 40000
go vet -tags testhooks $C/... > $T/vet 2>&1; s=$?; grep -v 'go: downloading' $T/vet > $T/v; show VET $s $T/v
echo "=== RED 0"
C=internal/dispatch/doctext/compare
red() { # name file from to run
  mkdir -p $T/m; cp $C/$2 $T/m/x.go; F="$3" R="$4" perl -0pi -e 's/\Q$ENV{F}\E/$ENV{R}/' $T/m/x.go
  cmp -s $C/$2 $T/m/x.go && { echo "=== $1: NO CHANGE"; return; }
  printf '{"Replace":{"%s":"%s"}}' "$PWD/$C/$2" "$T/m/x.go" > $T/m/o.json
  go test -tags testhooks -vet=off -overlay $T/m/o.json ./$C/${6:-stored} -run "$5" > $T/m/log 2>&1; code=$?; grep -q -a 'build failed\|setup failed\|no tests to run' $T/m/log && code="NOT RUN"; echo "=== $1: exit $code"; grep -a '^--- FAIL\|^    [a-z_]*test.go\|build failed\|\.go:[0-9]*:[0-9]*:' $T/m/log | cut -c1-260 | head -4
}
red "the same text counts twice" report.go 'if r.seen[sum] {' 'if false {' 'TestTheReport|TestAnEmoji' .
red "the report holds the words of a fault" report.go 'r.Faults[string(fault.Kind)]++' 'r.Faults[fault.Detail]++' 'TestTheReport|TestAnEmoji' .
red "eleven slow writes" report.go 'slowestWrites = 10' 'slowestWrites = 11' 'TestTheReport|TestAnEmoji' .
red "no emoji at the end of a mark" report.go 'return marks != [3]bool{} && last > maxOneUnit' 'return false' 'TestTheReport|TestAnEmoji' .
red "a text past the limit counts as one without an answer" report.go 'if errors.Is(err, doctext.ErrLimit) {' 'if false && errors.Is(err, doctext.ErrLimit) {' 'TestTheReport' .
red "the report leaves out the forms of code" report.go 'countEach(r.CodeForms, found.CodeForms)' '' 'TestTheReport' .
red "the report leaves out the forms of places" report.go 'countEach(r.PlaceForms, found.PlaceForms)' '' 'TestTheReport' .
red "a text like another is not counted" report.go 'r.SameAsAnother++' '' 'TestTheReport' .
