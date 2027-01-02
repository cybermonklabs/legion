State at 09:55Z, 2 January 2027
- Not run yet: the index of a block's path (pmdoc/block_index.go) and its tests; the changed charge test (docs/room_limit_heap_test.go, chargeCoversOpenDocuments); the order of the uses in TestARoomKeepsItsTreeFiveMinutesAfterTheLastUse.
- Runs to read: kit11.log (tests, index, heap, allocations, faults) and ci-2.log (both packages as CI runs them), in /legion/scratch/tmp/arch-7430/kept-tree.
- After them: fill PATH in pull-request.md, the heap table with the index, bash squash.sh <green head>, push the clean branch, run both packages on it.
