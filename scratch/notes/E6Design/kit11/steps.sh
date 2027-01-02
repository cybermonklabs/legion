run tree "$D" docs.test -test.timeout=5m -test.run '^(TestThePanicOfACommit|TestAnEditReadsOnly|TestARoomKeepsItsTree|TestAReadAnswersABlock|TestAnOperationWritesInNo|TestASettlementDropsATree|TestAnEditReadsTheDocumentsTree|TestBlockPathAnswers|TestThePathOfABlock|TestAskedText|TestABrowserOr)'
grep -aE '_test.go:[0-9]+:' "$OUT/tree.log" | grep -av storetest | cut -c1-300 | sed -n 1,40p
run index "$P" pmdoc.test -test.timeout=10m -test.run '^(TestBlockPath|TestTableRows|TestTheZero|TestZero|TestAZero|TestValidDocument)'
grep -aE '_test.go:[0-9]+:' "$OUT/index.log" | cut -c1-300 | sed -n 1,20p
run heap "$D" docs.test -test.timeout=30m -test.run '^TestTheRoomOfAnEditedDocumentHoldsAboutOneCopy$'
grep -aE 'TREE\||room_tree_heap_test.go:' "$OUT/heap.log" | grep -av storetest | sed 's/^ *//' | cut -c1-330
run alloc "$D" docs.test -test.timeout=10m -test.run '^TestZZKeptAlloc$'
grep -a '^ALLOC' "$OUT/alloc.log"; grep -aE '_test.go:[0-9]+:' "$OUT/alloc.log" | grep -av storetest | cut -c1-300 | sed -n 1,10p
rm -f "$D"/zz_*_test.go
fault() { # name file old new package tests
  echo "FAULT $1"; python3 "$K/fault.py" "$2" "$3" "$4" || return
  go -C packages/envoy test -c -tags testhooks -vet=off -o /work/tmp/bin/$5.test ./internal/dispatch/$5 > "$OUT/f.log" 2>&1 || { echo "  does not compile"; tail -5 "$OUT/f.log"; git checkout -q -- packages; return; }
  ( cd "packages/envoy/internal/dispatch/$5" && /work/tmp/bin/$5.test -test.short -test.v -test.timeout=10m -test.run "$6" > "$OUT/f.log" 2>&1 ); rc=$?
  echo "  rc=$rc red: $(grep -aE '^--- FAIL' "$OUT/f.log" | awk '{print $3}' | tr '\n' ' ')"; grep -aE '_test.go:[0-9]+:|^docs: an edit' "$OUT/f.log" | grep -av storetest | sed 's/^ *//' | cut -c1-210 | sed -n 1,3p
  git checkout -q -- packages; }
T='^(TestRenderReuseARandomised|TestThePanicOfACommit|TestAnEditReadsOnly|TestARoomKeepsItsTree|TestAReadAnswersABlock|TestAnEditReadsTheDocumentsTree|TestAnOperationWritesInNo|TestASettlementDropsATree|TestABatchAnswersAs)'
fault "no fault" $D/room_tree.go 'const keptTreeAfterUse = 5 * time.Minute' 'const keptTreeAfterUse = 300 * time.Second' docs "$T"
fault "a commit in a block keeps its node" $D/replica.go '				r.forgetTree(&old[index])\n' '' docs "$T"
fault "a commit that also moves blocks keeps the node of a changed one" $D/replica.go '				r.forgetTree(&block)\n' '' docs "$T"
fault "a deleted block stays in the weight" $D/replica.go '			r.forgetTree(&old[taken])\n' '' docs "$T"
fault "a failed note keeps the tree" $D/replica.go 'r.blocks, r.tree.weight = appendChildBlocks(nil, view, fragment), 0' '_ = appendChildBlocks(nil, view, fragment)' docs "$T"
fault "an edit reads its whole copy" $D/preloaded_edit.go 'read, err := s.readKeepingTree(loaded.Doc, kept)' '_ = kept\n\tread, err := s.readMarkedTree(loaded.Doc)' docs "$T"
fault "a settlement compares nothing" $D/flush.go '		rendering.checkTree(live, kept, valid.Node())\n' '		_ = kept\n' docs "$T"
fault "an edit writes in a node it did not copy" $P/path_copy.go '		if at.Children[index] == from.Children[index] {' '		if at.Children[index] == from.Children[index] && index%2 == 0 {' docs "$T"
fault "nothing drops a tree that no edit uses" $D/room_idle.go '		s.dropUnusedTree(room, now)\n' '' docs "$T"
fault "a tree goes with the first pass" $D/room_tree.go 'now.Add(-keptTreeAfterUse)' 'now' docs "$T"
fault "the tree is not kept" $D/room_tree.go '	r.tree.used = r.clock.Now()\n	r.readMissingBlocks()\n' '	r.tree.used = r.clock.Now()\n	r.forgetBlocks()\n	r.readMissingBlocks()\n' docs "$T"
fault "an ended tree stays charged" $D/room_tree.go '	r.resident.entry, r.resident.flight = nil, nil\n	r.chargeTreeLocked()\n' '	r.resident.entry, r.resident.flight = nil, nil\n' docs "$T"
fault "the kept answer outlives the tree" $D/room_tree.go '	r.resident.entry, r.resident.flight = nil, nil\n' '' docs "$T"
fault "a repeated read does not renew the tree" $D/resident_read.go '		r.renewTree()\n' '' docs "$T"
fault "a text of the stored version does not renew the tree" $D/render_stamp.go '	rendering.renewTree()\n' '' docs "$T"
fault "a text of the stored version begins a tree" $D/render_stamp.go '	rendering.renewTree()\n' '	live.View(func(*crdt.ApplyView) { rendering.keptTree() })\n' docs "$T"
fault "a read begins no tree" $D/resident_read.go 'if snapshot = r.documentOfTree(schema); snapshot == nil {' 'if snapshot == nil {' docs "$T"
fault "a read takes a tree without the block that it cannot keep" $D/room_tree.go 'slices.Contains(kept.nodes, nil)' 'slices.Contains(kept.nodes[:0], nil)' docs "$T"
Q='^(TestAReadThatTakes|TestAReadTakesNo|TestANodeShares|TestReadUnsharedTextOwns)'
fault "a node that says less than its block is kept" $P/kept.go ' && reader.inexact.found == found' ' && found >= 0' pmdoc "$Q"
fault "another schema is not looked at" $P/kept.go ' || active.Load() != schema.manifest' '' pmdoc "$Q"
fault "a kept node has words of its own" $P/kept.go '	reader.sharesWords = true\n' '' pmdoc "$Q"
fault "every reader shares the words" $P/read.go '	case !p.shared:\n		text = strings.Clone(text)\n' '' pmdoc "$Q"
I='^(TestBlockPath|TestTableRows)'
fault "the index finds the last of two blocks of one id" $P/block_index.go 'cmp.Compare(a.place, b.place)' 'cmp.Compare(b.place, a.place)' pmdoc "$I"
fault "the index takes the first block of one hash" $P/block_index.go '		if node.ID() != blockID {' '		if node == nil {' pmdoc "$I"
fault "every cell stands under the header of its own number" $P/block_index.go '; bent {' '; bent && false {' pmdoc "$I"
fault "the index counts no inline node" $P/block_index.go 'child: int32(child)}' 'child: int32(child & 1)}' pmdoc "$I"
B='^(TestThePathOfABlock|TestBlockPathAnswers)'
fault "a path walks the tree" $D/document_reads.go 'read.index.PathOf(read.tree, blockID)' 'pmdoc.BlockPathOf(read.tree, blockID)' docs "$B"
fault "an answer has no index" $D/resident_read.go '	read.index = index
' '	_ = index
' docs "$B"
