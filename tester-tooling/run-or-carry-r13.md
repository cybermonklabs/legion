# Run or carry at ab751eb8 (BASE 59eefbc5; Verification v25, spec v17)
Every before_merge check is `run`; nothing is carried, so no carry needs an independent reader.
- c-switch, c-messages, c-list, c-rows, c-owning: no qualifying prior pass (failed at 3b37f8e2; findings only since).
- c-apply-wait: its wording changed in v8 and it has no pass since.
- c-scope: passed at 4fbaa5d0; BASE moved to 59eefbc5 and the diff changed: run.
- c-release: after the merge.
c-list: at HEAD check-inventory.sh runs one inventory (the checker is unchanged): it must end 'test inventory: complete' and find only the two realhub_test cases (architect, 13:20Z). At HEAD2 32f0ddb4 with BASE2 67c220b5 it must exit 0 (tag r13-clist-head2).
