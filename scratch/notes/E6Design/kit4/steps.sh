run tree "$D" docs.test -test.timeout=5m -test.run '^(TestThePanicOfACommit|TestAnEditReadsOnly|TestARoomKeepsATree|TestAnOperationWritesInNo|TestASettlementDropsATree)'
grep -aE '_test.go:[0-9]+:' "$OUT/tree.log" | grep -av storetest | cut -c1-300 | sed -n 1,40p
run heap "$D" docs.test -test.timeout=30m -test.run '^TestTheRoomOfAnEditedDocumentHoldsAboutOneCopy$'
grep -aE 'TREE\||room_tree_heap_test.go:' "$OUT/heap.log" | grep -av storetest | sed 's/^ *//' | cut -c1-330
run alloc "$D" docs.test -test.timeout=10m -test.run '^TestZZKeptAlloc$'
grep -a '^ALLOC' "$OUT/alloc.log"; grep -aE '_test.go:[0-9]+:' "$OUT/alloc.log" | grep -av storetest | cut -c1-300 | sed -n 1,10p
mkdir -p "$OUT/prof"
GODEBUG=memprofilerate=1 ZZ_PROF=$OUT/prof run prof "$D" docs.test -test.timeout=30m -test.run '^TestTheRoomOfAnEditedDocumentHoldsAboutOneCopy$/^(1_MiB_of_prose|1_MB_in_paragraphs_of_550_bytes)$'
ls "$OUT/prof"
for doc in 1_MiB_of_prose 1_MB_in_paragraphs_of_550_bytes; do
  for when in after_a_page_s_edit after_an_agent_s_edit; do
    echo "PROF $doc $when against only read"
    go tool pprof -sample_index=inuse_space -top -nodecount=14 -diff_base "$OUT/prof/${doc}_only_read.pb.gz" "$OUT/prof/${doc}_${when}.pb.gz" 2>/dev/null | cut -c1-200
    go tool pprof -sample_index=inuse_space -traces -nodecount=14 -diff_base "$OUT/prof/${doc}_only_read.pb.gz" "$OUT/prof/${doc}_${when}.pb.gz" > "$OUT/prof/${doc}_${when}.traces" 2>/dev/null
  done
  echo "PROF $doc only read"
  go tool pprof -sample_index=inuse_space -top -nodecount=20 "$OUT/prof/${doc}_only_read.pb.gz" 2>/dev/null | cut -c1-200
done
