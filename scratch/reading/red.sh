ROOT=$PWD; T="$TMPDIR"; export GOWORK=off GOFLAGS=-p=6; cd packages/envoy
C=internal/dispatch/doctext/compare
red() { # name file from to run
  mkdir -p $T/m; cp $C/$2 $T/m/x.go; F="$3" R="$4" perl -0pi -e 's/\Q$ENV{F}\E/$ENV{R}/' $T/m/x.go
  cmp -s $C/$2 $T/m/x.go && { echo "=== $1: NO CHANGE"; return; }
  printf '{"Replace":{"%s":"%s"}}' "$PWD/$C/$2" "$T/m/x.go" > $T/m/o.json
  go test -vet=off -overlay $T/m/o.json ./$C/... -run "$5" > $T/m/log 2>&1; echo "=== $1: exit $?"; grep -a '^--- FAIL\|^    [a-z_]*test.go\|build failed\|\.go:[0-9]*:[0-9]*:' $T/m/log | cut -c1-260 | head -6
}
red "another list of blocks is not counted" stored/stored.go 'found.Different++' 'found.Different += 0' 'TestTheReportOfADatabase|TestAnotherList|TestARunThat'
red "the control passes always" stored/stored.go 'if err != nil || !differs {' 'if false {' 'TestTheReportOfADatabase|TestAnotherList|TestARunThat'
red "an unusable text counts as compared" stored/stored.go 'usable := list.Indexed && other[index].Indexed' 'usable := true' 'TestTheReportOfADatabase|TestAnotherList|TestARunThat'
red "the approved version is not read" stored/stored.go "r.state = 'approved'" "r.state = 'none'" 'TestTheReportOfADatabase|TestAnotherList|TestARunThat'
red "the report holds a text" stored/stored.go 'found.RefusedByBoth[compare.RefusalKind(read[0].Refused)]++' 'found.RefusedByBoth[body]++' 'TestTheReportOfADatabase|TestAnotherList|TestARunThat'
red "the same text counts twice" report.go 'if r.seen[sum] {' 'if false {' 'TestTheReport|TestAnEmoji'
red "the report holds the words of a fault" report.go 'r.Faults[string(fault.Kind)]++' 'r.Faults[fault.Detail]++' 'TestTheReport|TestAnEmoji'
red "eleven slow writes" report.go 'slowestWrites = 10' 'slowestWrites = 11' 'TestTheReport|TestAnEmoji'
red "no emoji at the end of a mark" report.go 'return marks != [3]bool{} && last > maxOneUnit' 'return false' 'TestTheReport|TestAnEmoji'
