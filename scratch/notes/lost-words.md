# Words that an edit removed: what is built, and what is proven

Do not merge `scratch/`. Everything else on this branch is for the pull request.

## Where it is

- Server: `packages/envoy/internal/dispatch/docs/unseen_letters.go`, called from `livewrite.go` and `room_catch_up.go`, filled in `replica.go`.
- Page: `packages/proof-editor/src/lost-words.ts` (which letters are lost), `lost-words-store.ts` (the entries in `localStorage`), `put-back.ts`.
- Notice: `packages/dispatch/web/src/features/doc/LostWords.tsx`, drawn after `UnsavedInput` in `ProofDocument.tsx`.
- Browser tests: `packages/dispatch/e2e/lost-words.e2e.ts` (one process), `lost-words.multiprocess.e2e.ts` (two processes), `lost-words-checks.ts` (what both do).

## Decisions

- The server sends an edit's own update first only where its record would name letters that the edit had not seen, and only where the open document takes the whole update. Else it sends one frame.
- One Info line counts each loss, in the process of the letter's page: `dispatch: an edit removed letters that it had not seen`, with `room`, `letters` and `letters_of_absent_pages`. It holds no text.
- An entry names the letters that it holds. A later load shows none of them again, and a later loss in the same block is an entry of its own.
- Put back is one Undo step: after the paragraph's own block, else after the block above it, else before the block below it, else at the end.
- A screen reader hears the first line once. It hears no second loss while the notice stands.

## Limits

- Nothing is shown where the server sends only its own record, which names every letter: a deletion by another page on the same process, and an update that the open document holds back in part.
- A page that moves between processes inside the gap can count twice in the log line. Letters that reach the server after the publish are not counted there.

## Found beside it, not repaired

A page that loads again with several unsent edits can go on saying that some are not confirmed, although each was.
`drop` in `packages/proof-editor/src/pending-edits.ts` forgets its count before its write, so a read between two drops keeps the older count until the next connect.
Seen in the unit test, which has an IndexedDB of its own: 7 edits confirmed at once, and the count stays at 6. Not tried in a browser.

## Results, each on a build machine

- At b9ddcc1a19d, run `20270102T091053Z-b9ddcc1a19d1-a995` (`scratch/lost-words-trial/final.sh`): biome and the web types are clean. Browser test with one process: 3 of 3. With two processes: 4 of 4. Web unit tests: 25078 pass, 1 fails.
- The one that fails is `spec-decided-by.test.ts`, "a statement informed by two decisions names the second by its words within 32 characters". It fails when it runs alone too, and the branch changes no file of `issue-page`. It was not run at the base commit.
- At d860ec8d943, run `20270102T082807Z-d860ec8d943d-a9f2` (`browser3.sh`): the whole editor unit suite and the editor types are clean. The browser tests, three times each: 9 of 9 and 12 of 12.
- At cc54fc25c55, run `20270102T074735Z-cc54fc25c555-922b` (`go3.sh`): the three Go tests pass. No file of `packages/envoy` has changed since.

Each fault turned at least one test red:

- Server, five: the record sent first, the record alone, letters that came with the edit counted, awareness ignored, the edit's own list ignored.
- Browser, four: the rule reversed, the kept rows not read, the kept letters ignored (two processes only), a line one word too long (phone only).
- Put back, seven, and the notice, eight: `scratch/lost-words-trial/faults2.py`.
- The page's watch and the store, twelve. A thirteenth showed a line that did nothing, and the line is gone.

Not run: the wider Go tests on the last commit, the other browser tests of the document page, and Firefox or Safari on a desktop.
