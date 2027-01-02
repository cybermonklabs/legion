ROOT=$PWD; T="$TMPDIR"; export GOWORK=off GOFLAGS=-p=6; C=./internal/dispatch/doctext/compare
show() { echo "=== $1 $2"; grep -av '^2027/\|^testdb\|^storetest\|cloned from\|go: downloading' "$3" | cut -c1-"${4:-900}" | head -c "${5:-20000}"; echo; }
cd $ROOT; /work/bin/rt-npm-cache bun install --frozen-lockfile > $T/install 2>&1; s=$?; tail -3 $T/install > $T/i; show INSTALL $s $T/i
cd $ROOT/packages/envoy
go test -tags testhooks $C -run 'TestTheEditorChangesTheAnswer|TestBothCopiesAgreeWhat|TestAnotherAnswer' -v > $T/forms 2>&1; show FORMS $? $T/forms 1200 20000
go vet -tags testhooks $C > $T/vet 2>&1; s=$?; grep -v 'go: downloading' $T/vet > $T/v; show VET $s $T/v
echo "=== RED 0"
C=internal/dispatch/doctext/compare
red() { # name file from to run
  mkdir -p $T/m; cp $C/$2 $T/m/x.go; F="$3" R="$4" perl -0pi -e 's/\Q$ENV{F}\E/$ENV{R}/' $T/m/x.go
  cmp -s $C/$2 $T/m/x.go && { echo "=== $1: NO CHANGE"; return; }
  printf '{"Replace":{"%s":"%s"}}' "$PWD/$C/$2" "$T/m/x.go" > $T/m/o.json
  go test -tags testhooks -vet=off -overlay $T/m/o.json ./$C/${6:-stored} -run "$5" > $T/m/log 2>&1; code=$?; grep -q -a 'build failed\|setup failed\|no tests to run' $T/m/log && code="NOT RUN"; echo "=== $1: exit $code"; grep -a '^--- FAIL\|^    [a-z_]*test.go\|build failed\|\.go:[0-9]*:[0-9]*:' $T/m/log | cut -c1-260 | head -4
}
red "no form for a line under a table" code.go $'return inEditor && indented(at.line)' $'return false && inEditor && indented(at.line)' TestTheEditorChangesTheAnswer .
red "no form for a line of = under a definition" code.go $'return !inEditor && indented(at.line)' $'return false && !inEditor && indented(at.line)' TestTheEditorChangesTheAnswer .
red "no form for an unknown block" code.go $'return slices.ContainsFunc(at.above, opensNoTypedBlock)' $'return false' TestTheEditorChangesTheAnswer .
red "no form for a lone carriage return" code.go $'return strings.Contains(strings.ReplaceAll(at.paragraph, "\\r\\n", "\\n"), "\\r")' $'return false' TestTheEditorChangesTheAnswer .
red "an existing project counts as other words" code.go $'return !inEditor && at.inFrontMatter && at.project' $'return false' TestTheEditorChangesTheAnswer .
red "words like a reference count as a code span" code.go $'return !inEditor && at.inFrontMatter && referenceWords.MatchString(at.line[at.column:])' $'return false' TestTheEditorChangesTheAnswer .
red "no form for a code span in front matter" code.go $'return !inEditor && at.inFrontMatter\n' $'return false\n' TestTheEditorChangesTheAnswer .
red "no form for a backtick in an address" code.go $'return at.linkHoldsBacktick || backtickOutsideWords.MatchString(at.paragraph)' $'return false' TestTheEditorChangesTheAnswer .
red "no form for a backtick in a table" code.go $'return strings.Contains(at.paragraph, "`") && slices' $'return false && slices' TestTheEditorChangesTheAnswer .
