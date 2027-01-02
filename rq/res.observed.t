PASS at @@HEAD@@ beside v102.3.0 (42f3fd732fbc), the release that the repository pins and production runs, and beside v102.0.0 (328134a6d864), the oldest release that a rollback may reach since #21907. Three tests carry this check, one of them with a real case and a control. Beside v102.3.0: @@COUNT@@. Beside v102.0.0: @@FCOUNT@@.

What the runs show:

- **Waiting texts move.** A comment, a message and a question name a question that is written later. Only the old queue owes them their links. After the migrations this build reads each of them with its link. The real case copied 2 rows, and the control, whose queue is emptied first, none.
- **Each build reads what the other writes**, and the older release alone at the end finds every link.

The same cases passed at earlier commits of this change: at 2c667d2c8cf6 beside v102.2.0 (a9f26de29089) and v91.0.0 (9e0815693078), at 108a552325db beside v93.1.0 (8325873f9578), at cdaa9c88834a beside v90.0.0 (175e90fbc9c3), at 178851261ff5 beside v82.0.0 (b19cafb0efc1), at e0dd5257006d beside v92.0.0 (0d59cc50fb99) and v65.6.0 (14607803e07e), and at 1ce3789273c2 beside v80.1.0. v91.0.0 cannot run on the schema of main any more: #21907 removes the columns of events that it writes, so two of the three tests fail beside it at e62e1f8b8c73 (run 20270102T044030Z-e62e1f8b8c73-773b), at its first write of an event. Since those commits this change took merges of main, shortened the lock waits of its migrations, and changed tests.

This change moves no token and posts no check run, so the check's two sentences on those have nothing to show here.

Production on 1 January at 06:01 UTC: 3 rows in refs_grammar_owed, and none in the other seven queues. The copy of those rows has not run yet.
