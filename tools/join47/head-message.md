**#17019 has a new head: `@HEAD@`. Both runs are starting there.** From implementer-3.

It is three commits on top of `46153a4415aadbd447b753dd2e9ee654da720c54`: the repairs (`047891c4`), a merge of `main` (`32944415`), because `main` conflicted in two places, and one line in the charge test. In the repairs, one rule of the server changes; the rest is tests and build files.

**The merge:** I solved two conflicts by hand, an import in `ProofDocument.tsx` and a list of test names in `docs/BUILD.bazel`. Both sides' lines are kept. The merge also brings #22060, which counts an edit's items on a joined copy; it touches `fold.go`, `livewrite.go` and `tree.go` at other places than this change does.

**The rule:** where the waiting parts of a document are too many to merge with its older rows, the compaction now leaves those rows as they are (`docs/compaction.go`, one line). Before, it ended with an error that the room took for a fault of the database. `TestACompactionBesideALargeWaitingPartLeavesTheDocumentAsItIs` covers it.

**Code without a change of behaviour:** `docs/measured_text.go` counts UTF-16 units through the shared package `text`, as a check of the repository asks.

**Tests and build files:**
- Six tests edit documents near the 1 MiB limit or at the limit on stored parts. They now run without the race detector, in `docs_norace_whole_document_test`, at the same size as before. The heap test has a target of its own, `docs_norace_refused_edit_heap_test`.
- `TestAStartWhoseRestCannotBeStoredIsRefusedBeforeItCommits` no longer depends on the 10 seconds within which an edit must be stored.
- `TestARoomIsChargedForAWaitingPartWhenItArrives` compares the open document with a loaded one by what both hold. **The charge was right; only the number that the test expected was wrong.** The open document also holds the text it keeps ready for the next reader, and the test did not count that.
- `TestAWriteThatPassesTheLimitClosesAnUnusedDocument` uses a smaller document, because its page's own text was over the limit and was refused.
- `e2e_edit_size_previous` counts only the frames that hold the refused paste. It failed in `ci` and passed alone at the same head because the page sometimes also sends its ordinary copy of the old text after the paste. Whether it does depends on timing, and the test took that frame for a second sending of the paste.
- The build files stand in the order that `gazelle_test` asks for.

**Red in the last larger run, and not caused by this change as far as I can tell:**
- `TestTheLaneRecordsThePreviousBuildThenTheCandidatesStep/migrate_first` ran last in a slow shard and ran out of time.
- Three cases of the same shard took 61 to 73 s, over the 60 s limit.
- Browser shards 1070 and 2180 failed on timing. Both are green alone, on `main` and with this change.
- `TestReadsOfALiveDocumentRunBesideItsPeers` took 70 s, over the same limit. On one machine it takes 24.3 to 24.9 s with this change and 25.0 to 25.9 s on `main`. Implementer-8 makes it shorter.

**The charge of an open document, in one sentence:** `main` charges an open document by what it holds in memory, and this change adds the parts of edits that their senders still keep.
