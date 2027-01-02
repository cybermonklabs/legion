ROOT=$PWD; T="$TMPDIR"; export GOWORK=off GOFLAGS=-p=6; C=./internal/dispatch/doctext/compare
show() { echo "=== $1 $2"; grep -av '^2027/\|^testdb\|^storetest\|cloned from\|go: downloading' "$3" | cut -c1-"${4:-900}" | head -c "${5:-20000}"; echo; }
cd $ROOT; /work/bin/rt-npm-cache bun install --frozen-lockfile > $T/install 2>&1; s=$?; tail -3 $T/install > $T/i; show INSTALL $s $T/i
cd $ROOT/packages/envoy
go test -tags testhooks -vet=off -run '^$' $C/... ./internal/dispatch/doctext/... ./internal/dispatch/pmdoc ./cmd/dispatch > $T/built 2>&1; s=$?; grep -v '^ok\|no test files\|go: downloading' $T/built > $T/b; show BUILT $s $T/b; [ $s = 0 ] || exit 1
go vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch > $T/vet 2>&1; s=$?; grep -v 'go: downloading' $T/vet > $T/v; show VET $s $T/v
go test -tags testhooks $C/... -skip 'TestBothCopiesAgreeOnGeneratedDocuments|TestControlTexts|TestComparedFiles' > $T/own 2>&1; show OWN $? $T/own 1200 40000
go test $C -run TestControlTexts -v > $T/control 2>&1; show CONTROL $? $T/control 2000
go test -tags testhooks ./cmd/dispatch -run 'TestABuildWithoutTheEditorsCodeComparesNothing|TestAFlagThatItRefuses|TestTheCommandComparesADatabaseThroughALoginThatOnlyReads|Subcommand' > $T/cmd 2>&1; show COMMAND $? $T/cmd 1500
COMPARED_TEXTS=100 timeout 600 go test -vet=off -timeout 10m $C -run TestBothCopiesAgreeOnGeneratedDocuments -v > $T/g1 2>&1; show HUNDRED $? $T/g1 4000 60000
COMPARED_PROJECTS="$KEYS" COMPARED_FILES=$ROOT timeout 1500 go test -vet=off -timeout 25m $C -run TestComparedFiles -v > $T/files 2>&1; show FILES $? $T/files 3000 200000
cd $ROOT/packages/proof-editor; bun run typecheck > $T/types 2>&1; s=$?; grep 'error TS' $T/types > $T/ty; show TYPES $s $T/ty
cd $ROOT/packages/envoy/internal/dispatch/pmdoc/gen; timeout 900 bun gen.ts > $T/gen 2>&1; show GEN $? $T/gen
cd $ROOT/packages/envoy; go test ./internal/dispatch/doctext -run TestTheGoCopyAnswersAsTheFixturesSay -update > $T/upd 2>&1; show UPDATE $? $T/upd
cd $ROOT; git diff --stat | cut -c1-200; git diff --binary | gzip -9 | base64 -w 120 > $T/p; show PATCH "$(wc -c < $T/p)" $T/p 130 900000; echo "=== PATCHEND 0"
cd $ROOT/packages/envoy
go test -tags testhooks ./internal/dispatch/doctext/... ./internal/dispatch/pmdoc/... ./internal/dispatch/text/... ./internal/dispatch/docupload/... ./internal/dispatch/itemblocks/... -skip 'TestBothCopiesAgreeOnGeneratedDocuments|TestControlTexts' > $T/test 2>&1; s=$?; grep -v '^ok\|no test files' $T/test > $T/te; show TEST $s $T/te 700 60000
echo "=== RED 0"
C=internal/dispatch/doctext/compare
red() { # name file from to run
  mkdir -p $T/m; cp $C/$2 $T/m/x.go; F="$3" R="$4" perl -0pi -e 's/\Q$ENV{F}\E/$ENV{R}/' $T/m/x.go
  cmp -s $C/$2 $T/m/x.go && { echo "=== $1: NO CHANGE"; return; }
  printf '{"Replace":{"%s":"%s"}}' "$PWD/$C/$2" "$T/m/x.go" > $T/m/o.json
  go test -tags testhooks -vet=off -overlay $T/m/o.json ./$C/${6:-stored} -run "$5" > $T/m/log 2>&1; code=$?; grep -q -a 'build failed\|setup failed\|no tests to run' $T/m/log && code="NOT RUN"; echo "=== $1: exit $code"; grep -a '^--- FAIL\|^    [a-z_]*test.go\|build failed\|\.go:[0-9]*:[0-9]*:' $T/m/log | cut -c1-260 | head -4
}
S='TestTheReportOfADatabase|TestAnotherList|TestARunThat'
red "another list of blocks is not counted" stored/small.go 'found.Different++' 'found.Different += 0' "$S"
red "the control passes always" stored/stored.go 'if err != nil || seen != (control{true, true, true}) {' 'if false {' "$S"
red "the control plants nothing" stored/stored.go 'pieces[index].Markdown += "\nplanted\n"' '_ = index' "$S"
red "the control takes one copy" stored/stored.go 'found.TwoCopies = r.Documents.Pmdoc.Writer() != r.Documents.Editor.Writer()' 'found.TwoCopies = true' "$S"
red "too few small texts pass" stored/stored.go 'if compared < r.Options.SmallTexts ||' 'if' "$S"
red "an unusable text counts as compared" stored/small.go 'usable := server.Indexed && editor.Indexed' 'usable := true' "$S"
red "the approved version is not read" stored/documents.go "r.state = 'approved'" "r.state = 'none'" "$S"
red "the report holds a text" stored/small.go 'found.RefusedByBoth[compare.RefusalKind(read[0].Refused)]++' 'found.RefusedByBoth[body]++' "$S"
Q=TestEveryTextInWhichOneCopyFindsAnotherQuestionIsCounted
red "differences between versions are not searched" stored/documents.go 'markdown = added' 'markdown = added[:0]' $Q
red "a lone carriage return is no form" stored/questions.go 'o.asks && o.loneReturn }' 'false }' $Q
red "the options and the answer are not searched" stored/small.go "'strict \$.**'" "'strict \$.none'" $Q
red "another question does not fail the run" stored/questions.go 'return count.Different > 0 || count.WithoutAnswer > 0' 'return false' $Q
L=TestTheLoginMustSeeEachRowOfTheTablesThatTheReportReads
red "a limited login is taken" stored/stored.go 'if len(held) > 0 {' 'if false {' $L
red "a table that it reads is not named" stored/stored.go '"artifact_reviews",' '' $L
P='TestAStoppedRun|TestAPageThat|TestTheRunRests'
red "the transaction stays open" ../../pagedread/pagedread.go 'defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()' '' "$P"
red "no rest" ../../pagedread/pagedread.go 'return r.Clock.Sleep(ctx, rest)' 'return nil' "$P"
red "a cancelled page ends the run" ../../pagedread/pagedread.go 'cancelled.Code != pgerrcode.SerializationFailure ||' 'cancelled.Code == pgerrcode.SerializationFailure ||' "$P"
red "rows of a cancelled page count twice" stored/documents.go 'opened, rowCount, byteCount = nil, map[string]newestVersion{}, map[string]openings{}, 0, 0' 'opened, rowCount, byteCount = nil, map[string]newestVersion{}, map[string]openings{}, rowCount, byteCount' "$P"
red "it never stops for a slow database" ../../pagedread/pagedread.go 'return now >= shortestPaced &&' 'return false &&' "$P"
red "the last text is read again after a stop" stored/stored.go 'item.Place <= last.Place' 'item.Place < last.Place' "$P"
red "the same text counts twice" report.go 'if r.seen[sum] {' 'if false {' 'TestTheReport|TestAnEmoji' .
red "the report holds the words of a fault" report.go 'r.Faults[string(fault.Kind)]++' 'r.Faults[fault.Detail]++' 'TestTheReport|TestAnEmoji' .
LB='TestTheReportCountsTheLargeParagraphs|TestALargeParagraphMayHave'
red "no large paragraph is known" large.go 'before[index].text == paragraph.text' 'false' "$LB" .
red "small paragraphs count as large" large.go 'return &SizedParagraphs{}' 'return &l[0]' "$LB" .
red "the spelling holds for small paragraphs" large.go 'len(paragraph.text) < s.From ||' '' "$LB" .
red "the spelling holds for any other form" large.go '|| s.Form(counterpart) != s.Form(paragraph.text)' '' "$LB" .
red "no address in the spelling" large.go "found[0] == '<'" 'false' "$LB" .
red "large paragraphs of every version count" stored/documents.go 'version.latest = version.Number == latest[version.Document].number' 'version.latest = true' "$S"
red "eleven slow writes" report.go 'slowestWrites = 10' 'slowestWrites = 11' 'TestTheReport|TestAnEmoji' .
red "no emoji at the end of a mark" report.go 'return marks != [3]bool{} && last > maxOneUnit' 'return false' 'TestTheReport|TestAnEmoji' .
red "the usage prints the password" ../../../../cmd/dispatch/editor_compare.go '"database-url", "",' '"database-url", databaseURL,' TestAFlagThatItRefusesPrintsNoPassword ../../../../cmd/dispatch
red "a line that ends in two signs is the form of a lone return" code.go 'strings.ReplaceAll(at.paragraph, "\r\n", "\n")' 'at.paragraph' TestAnotherAnswerAboutCodeIsNoNamedForm .
J='TestTheJudge|TestAnEntry|TestALargeParagraph'
red "no address is written twice" spellings.go 'address == words || address == "mailto:"+words' 'address == "none"' "$J" .
red "a mail address is never written twice" spellings.go '|| address == "mailto:"+words' '' "$J" .
F=TestTheServersCopyMayEndABlockElsewhereOnlyInTheNamedForms
red "any early end is a form" places.go 'return holdsNoWords(line) || definition.MatchString(line)' 'return true' $F .
red "a link definition is no form" places.go '|| definition.MatchString(line)' '' $F .
red "any late end is a form" places.go 'allLines(markdown[editor.To:server.To], holdsNoWords)' 'true' $F .
red "an early end in any block is a form" places.go 'slices.Contains([]string{"blockquote", "bullet_list", "ordered_list", "list_item"}, server.Type) &&' 'true &&' $F .
red "another start is a form" places.go 'form < 0 || !samePlace(block, withItsEnd)' 'form < 0' $F .
red "a text past the limit counts as one without an answer" report.go 'if errors.Is(err, doctext.ErrLimit) {' 'if false {' 'TestTheReport' .
red "a text past the limit fails no run" stored/stored.go 'if limited > 0 {' 'if false {' TestARunThatComparedTooLittleFails
red "the report leaves out the forms of code" report.go 'countEach(r.CodeForms, found.CodeForms)' '' 'TestTheReport' .
red "the report leaves out the forms of places" report.go 'countEach(r.PlaceForms, found.PlaceForms)' '' 'TestTheReport' .
red "a text like another is not counted" report.go 'r.SameAsAnother++' '' 'TestTheReport' .
red "a form of a place does not fail the run" stored/stored.go 'if len(r.documents.PlaceForms) > 0 {' 'if false {' TestAnEndThatOnlyOneCopyGivesFailsTheRun
red "a picture counts as a document that is read" stored/documents.go 'r.texts.FilesWithoutMarkdown++' 'r.texts.StoredWhole++' "$S"
