cd packages/envoy; T="$TMPDIR"; export GOWORK=off GOFLAGS=-p=8; D=./internal/dispatch/docs
go mod download > /dev/null 2>&1
red() { # name file from to run package
  mkdir -p $T/m; cp $D/$2 $T/m/x.go; F="$3" R="$4" perl -0pi -e 's/\Q$ENV{F}\E/$ENV{R}/' $T/m/x.go
  cmp -s $D/$2 $T/m/x.go && { echo "=== $1: NO CHANGE"; return; }
  printf '{"Replace":{"%s":"%s"}}' "$PWD/$D/$2" "$T/m/x.go" > $T/m/o.json
  go test -tags testhooks -vet=off -overlay $T/m/o.json $D${6:-} -run "$5" > $T/m/log 2>&1; code=$?
  grep -q -a 'build failed\|setup failed\|no tests to run' $T/m/log && code="NOT RUN"
  echo "=== $1: exit $code"; grep -a '^ *--- F\|\.go:[0-9]*:[0-9]*:' $T/m/log | cut -c1-170 | head -4
}
A=/roomtext
B='TestASavedText|TestAStretch|TestEachTextMade'
red "a saved text keeps no stretch apart" roomtext/saved.go 'same := t.same && t.Document.Schema == schema' 'same := t.same && t.Document.Schema != schema' "$B" $A
red "a text older than the document keeps its stretches" roomtext/saved.go 'same := t.same && t.Document.Schema == schema' 'same := t.Document.Schema == schema' "$B" $A
red "blank lines count as paragraphs" roomtext/saved.go 'if !entry.blank {' 'if entry.blank || !entry.blank {' "$B" $A
red "the next step forgets the stretches" roomtext/step.go 'if made.apart = s.apart(); len(made.apart) > 0 {' 'if len(s.apart()) < 0 {' "$B" $A
red "a saved text stays" roomtext/room.go 'return held.saved' 'return text.saved' "$B" $A
red "an older text replaces a newer one" roomtext/room.go 'return text.Position > held.Position' 'return text.Position < held.Position' TestARoomHoldsTheNewestText $A
red "another id changes nothing" roomtext/step.go 'if len(s.renamed) == 0 {' 'if len(s.renamed) >= 0 {' 'TestEachState|TestANested' $A
red "a block has its attributes left out" roomtext/blocks.go 'frame.Children = nil' 'frame = pmdoc.Node{Type: block.Type}' 'TestEachState|TestEachStep|TestWhatChanges' $A
red "the last writer stays" roomtext/step.go 'if made.Whole || len(s.edits) > 0 {' 'if made.Whole {' 'TestAChangeKeeps|TestEachState' $A
S='TestASettlementWithoutAnAnswerStoresNothing'
red "a settlement goes on without a text" settlement_read.go 'errors.Is(st.textErr, doctext.ErrNoAnswer) {' 'errors.Is(st.textErr, doctext.ErrNoAnswer) && st.textErr == nil {' "$S"
red "no answer counts as a failure" settlement_follow_up.go '!replaced && !errors.Is(err, doctext.ErrNoAnswer)' '!replaced && (err != nil || errors.Is(err, doctext.ErrNoAnswer))' "$S"
red "a limit does not wait" settlement.go 'case errors.Is(err, doctext.ErrLimit):' 'case err == nil && errors.Is(err, doctext.ErrLimit):' TestALimitThatPasses
red "a rebuild refuses a text without an answer" rebuild_source.go 'case errors.Is(err, ErrServiceUnavailable) ||' 'case err == nil && errors.Is(err, ErrServiceUnavailable) || err == nil &&' TestARebuildTells
O='TestOpeningAnUnedited|TestALoadOfAnOlder|TestADocumentWithChangesAfter|TestTurningTheSwitch'
red "a cold load has no saved text" room_text.go 'case errors.Is(err, pgx.ErrNoRows) ||' 'case err == nil || errors.Is(err, pgx.ErrNoRows) ||' "$O"
red "the Go copy serves an older text" room_text.go 's.codec != doctext.Go(), doctext.EditorWriter)' 's.codec != nil, doctext.EditorWriter)' "$O"
red "a saved text always fits" room_text.go 'saved.same = err == nil && now == token' 'saved.same = err == nil && now != ""' "$O"
red "two spellings are two texts" version_reads.go 'return doctext.SameDocument(ctx, codec,' 'return false && codec == nil, nil; return doctext.SameDocument(ctx, codec,' 'TestTurningTheSwitch|TestATextInBoth'
red "a commit always changes the content" replica.go 'contentChanged = !known || !roomtext.SameContent(scratch.was, scratch.now)' 'contentChanged = !known || roomtext.SameContent(scratch.was, scratch.now) || true' TestACommitSays
red "a shared read ends with its first reader" resident_read.go 'go r.buildResidentRead(flight,' 'r.serving = ctx; go r.buildResidentRead(flight,' TestAReaderWhoLeaves
red "a close writes the whole document" close_prepare.go 'if at, err = s.textBeside(ctx, op.tx, op.write.artifactID, stamp.read); err != nil {' 'if at = (textPoint{room: s.withoutRoom(op.write.artifactID)}); err != nil {' TestTheCloseOfAnIssueWrites
red "a change writes the whole document" room_text.go 'roomtext.Behind(r.text.Newest(), shown)' 'roomtext.Behind(nil, shown)' TestAPagesChange
echo "=== RED 0"
