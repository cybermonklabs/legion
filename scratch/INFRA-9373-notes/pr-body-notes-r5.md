# PR body notes, round 5 (spec v41 / Verification v58 / plan v282)

## Change (new this round)
- A direct post's reference queues are owed on the comment side alone, also for a post the base writes during the roll and for every historical direct post the copy carries (20261223091101 owe functions; post_mirror.qnt owesUnpaired). Proof: TestEachMessageShapeIsCarriedIntoItsComment (direct shape), row 34.
- No referenced_by_count counts a direct post's reference (backlinkCountSQL arms, issue arms, kept backlink_counts via new migration 20261224131500_backlink_counts_comments_triggers); K's reference list shows a direct post to the readers the session rule admits, also under a private project (seenReferences). Proof: TestADirectPostCountsTowardNoReferencedByCount (api_release_one part: see CopyPassTests' repack), 3 controls.
- Release 1's texts arm and moved posts' window copy run under their own lease `moved-posts` (release-1 processes only), each interval, beside the base's `block-index` pass. Proof: TestTheTextsArmRunsWhileAnotherBuildServesTheBlockIndexLease, TestTheTextsArmBesideTheBasesIndexOfAMovedPost; BOM row drains within one interval (control: arm under block-index).
- The copy runs as one batched, resumable release pass with elapsed-time batch sizing (target 500 ms, floor 1/16 of measured, ceiling measured); a batch shorter than its size ends its step in the same transaction. Proof: c-copy-pass store rows + TestAStepOffBootRunsTheCopyPassBeforeItListens.
- The store census counts moved comment rows with no node in a class of their own (TestTheStoreCensusCountsMovedPostsInTheirOwnClass, 4 controls).
- projectionwrites lists the copy's comments writer (summarise.go attributes movedPostsCopySteps' SQL to its batch function).

## Run ids so far (at 73716c98 / a775b26e + working-copy patches; final-head runs replace these)
- copy pass: green5 …-d694, green6 …-45fd, green8 …-7643 (CopyPassTests report)
- rows: m9-guard4 20261224T123746Z-73716c980e11-5f47 (20/22), c9-keptrole …124855Z-…-f9bf (red at cursor wait)
- stack: lanes10 …074739Z-…-b4ad, lanes12 …092140Z-…-b60f, lanes15 …104602Z-…-52bd; controls lanes4/5/6/8/9/13/16/17/19 (StackLanesFix2 report)
- counts: pod runs (BacklinkCountsFix report); census refs fix Job …142406Z-a775b26efe64-9d59 (red before fix)

## Not proven yet
- api_release_one parts within their deadline (repack in progress)
- copy measurement at final copy code with validations
- BOM row within one interval after the lease change
