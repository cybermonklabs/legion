run heap "$D" docs.test -test.timeout=30m -test.run '^TestTheRoomOfAnEditedDocumentHoldsAboutOneCopy$'
grep -aE 'TREE\||room_tree_heap_test.go:' "$OUT/heap.log" | grep -av storetest | sed 's/^ *//' | cut -c1-330
run alloc "$D" docs.test -test.timeout=10m -test.run '^TestZZKeptAlloc$'
grep -a '^ALLOC' "$OUT/alloc.log"; grep -aE '_test.go:[0-9]+:' "$OUT/alloc.log" | grep -av storetest | cut -c1-300 | sed -n 1,10p
rm -f "$D/zz_kept_alloc_test.go"
fault() { # name file old new package tests
  echo "FAULT $1"; python3 "$K/fault.py" "$2" "$3" "$4" || return
  go -C packages/envoy test -c -tags testhooks -vet=off -o /work/tmp/bin/$5.test ./internal/dispatch/$5 > "$OUT/f.log" 2>&1 || { echo "  does not compile"; tail -5 "$OUT/f.log"; git checkout -q -- packages; return; }
  ( cd "packages/envoy/internal/dispatch/$5" && /work/tmp/bin/$5.test -test.short -test.v -test.timeout=10m -test.run "$6" > "$OUT/f.log" 2>&1 ); rc=$?
  echo "  rc=$rc red: $(grep -aE '^--- FAIL' "$OUT/f.log" | awk '{print $3}' | tr '\n' ' ')"; grep -aE '_test.go:[0-9]+:|^docs: an edit' "$OUT/f.log" | grep -av storetest | sed 's/^ *//' | cut -c1-210 | sed -n 1,3p
  git checkout -q -- packages; }
T='^(TestRenderReuseARandomised|TestThePanicOfACommit|TestAnEditReadsOnly|TestARoomKeepsATree|TestAnOperationWritesInNo|TestASettlementDropsATree|TestABatchAnswersAs)'
fault "no fault" $D/room_tree.go 'const keptTreeAfterEdit = 5 * time.Minute' 'const keptTreeAfterEdit = 300 * time.Second' docs "$T"
fault "a commit in a block keeps its node" $D/replica.go '				r.forgetTree(&old[index])\n' '' docs "$T"
fault "a commit that also moves blocks keeps the node of a changed one" $D/replica.go '				r.forgetTree(&block)\n' '' docs "$T"
fault "a deleted block stays in the weight" $D/replica.go '			r.forgetTree(&old[taken])\n' '' docs "$T"
fault "a failed note keeps the tree" $D/replica.go 'r.blocks, r.tree.weight = appendChildBlocks(nil, view, fragment), 0' '_ = appendChildBlocks(nil, view, fragment)' docs "$T"
fault "an edit reads its whole copy" $D/preloaded_edit.go 'read, err := s.readKeepingTree(loaded.Doc, kept)' '_ = kept\n\tread, err := s.readMarkedTree(loaded.Doc)' docs "$T"
fault "a settlement compares nothing" $D/flush.go '		rendering.checkTree(live, kept, valid.Node())\n' '		_ = kept\n' docs "$T"
fault "an edit writes in a node it did not copy" $P/path_copy.go '		if at.Children[index] == from.Children[index] {' '		if at.Children[index] == from.Children[index] && index%2 == 0 {' docs "$T"
fault "nothing drops a tree that no edit uses" $D/room_idle.go '		s.dropUnusedTree(room, now)\n' '' docs "$T"
fault "a tree goes with the first pass" $D/room_tree.go 'now.Add(-keptTreeAfterEdit)' 'now' docs "$T"
fault "an ended tree stays charged" $D/room_tree.go '	r.tree.used = time.Time{}\n	r.forgetBlocks()\n	r.resident.mu.Lock()\n	defer r.resident.mu.Unlock()\n	r.chargeTreeLocked()\n' '	r.tree.used = time.Time{}\n	r.forgetBlocks()\n' docs "$T"
fault "the first edit leaves the kept answer" $D/room_tree.go '	r.resident.entry = nil\n' '' docs "$T"
fault "a read beside the tree keeps its answer" $D/resident_read.go '			if kept != nil {\n				cache.entry = nil\n			}\n' '' docs "$T"
fault "a read takes no tree" $D/resident_read.go 'if kept = r.documentOfTree(schema); kept != nil {' 'if kept != nil {' docs "$T"
fault "a read takes a tree without its missing blocks" $D/room_tree.go '	if kept.schema != schema || slices.Contains(kept.nodes, nil) {' '	if kept.schema != schema {' docs "$T"
Q='^(TestAReadThatTakes|TestAReadTakesNo|TestANodeShares|TestReadUnsharedTextOwns)'
fault "a node that says less than its block is kept" $P/kept.go ' && reader.inexact.found == found' ' && found >= 0' pmdoc "$Q"
fault "another schema is not looked at" $P/kept.go ' || active.Load() != schema.manifest' '' pmdoc "$Q"
fault "a kept node has words of its own" $P/kept.go '	reader.sharesWords = true\n' '' pmdoc "$Q"
fault "every reader shares the words" $P/read.go '	case !p.shared:\n		text = strings.Clone(text)\n' '' pmdoc "$Q"
