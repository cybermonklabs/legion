PASS at 88b19d794bef beside v102.2.0 (a9f26de29089), the release that the repository pins, and beside v91.0.0 (9e0815693078), the oldest release that a rollback may reach.@@CARRY@@ Each run has three tests, one of them with a real case and a control, and repeats them in 12 shards. Go counts that as 60 passes, with 0 failures and 0 skips.

What the runs show:

- **Waiting texts move.** A comment, a message and a question name a question that is written later. Only the old queue owes them their links. After the migrations this build reads each of them with its link. Of the three rows that it copied, the scope row is the one that owes those links (see the control). The migration logged, in each repeat: "3 texts waited in the queues that no build drains from now on: refs_forms_owed held 0 of them and took 3, and it took 0 that the seed had not reached".
- **Each build reads what the other writes**, and the older release alone at the end finds every link.

The same cases passed at earlier commits of this change: at 108a552325db beside v93.1.0 (8325873f9578), at cdaa9c88834a beside v90.0.0 (175e90fbc9c3), at 178851261ff5 beside v82.0.0 (b19cafb0efc1), at e0dd5257006d beside v92.0.0 (0d59cc50fb99) and v65.6.0 (14607803e07e), and at 1ce3789273c2 beside v80.1.0. Since then this change took merges of main, shortened the lock waits of its migrations, and changed tests.

This change moves no token and posts no check run, so the check's two sentences on those have nothing to show here.

Production on 1 January at 06:01 UTC: 3 rows in refs_grammar_owed, and none in the other seven queues. The copy of those rows has not run yet.
