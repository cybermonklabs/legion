# The independent check of the hand-written deletion trees

A fresh-reader agent that wrote none of the trees checked `authored-deletions.json` against the seeds of the frozen input file (`../witness-inputs-f33fb75c/witness-inputs.json`) before any judged run. It had no shell, so it wrote its own jq programs from the stated rule and ran them through the read tool's jq engine. It reused no script.

- 59 inputs checked; 57 have entries; `upstream-2` and `upstream-blank` have none, and neither seed holds a sublist ending in an empty item.
- Each of the 57 seeds holds exactly one such sublist, followed by exactly one paragraph, the last of the parent item's three children.
- Every `delete` is the sublist's path and every `delete_count` is 2.
- Every `deleted` and `room_deleted` equals the tree the rule gives, compared as key-sorted JSON fingerprints (length and two independent hashes): no difference in attributes, text, block ids, list attributes or sibling order. Its output: `{"expected_entries":57,"actual_entries":57,"missing":[],"extra":[],"bad_keysets":[],"mismatches":[]}`.
- `room_deleted` is present in exactly the 26 entries whose parent item is spread; no `deleted` tree keeps a spread item holding one paragraph.
- No removed node holds a typed block or any text; each removed paragraph is the text `text`.
- Negative control: four entries changed on purpose (a wrong path, a changed `deleted`, a removed and an added `room_deleted`) were all caught, and the unchanged entry was not.

Its strongest reservations: it checked the stated rule, not whether the rule is right; and in the four typed-in-quote inputs the spread lies on the removed sublist, not the parent item, so they correctly get no `room_deleted`. The capture run in `capture/` shows both builds reading each post-deletion writing as `deleted`, those four included.
