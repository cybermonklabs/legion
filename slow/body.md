**Outcome:** `store_test` no longer fails because one test takes longer than its 60 s.

**Why:** INFRA-10507, with the repair that INFRA-10598 wrote. `TestTheReleaseBeforeWritesAfterEachFileOfTheStamps` applies every migration since 29 December one by one, and writes and reads after each. That is about 370 migrations today, and each new migration makes it longer. In one run on the build cluster it took 85 s, and that failed its part of `store_test` (run `20270102T093242Z-9f09d47a2d30-5507`).

**Change:**

- The test splits its migrations into eight groups of equal length. Each group starts from a database at the migration before its first one, and the groups run beside each other.
- Each migration is still applied alone, with the same writes and reads after it. The test keeps its name.
- One thing that it proves is narrower. The row that is written before the first migration, and changed after each one, is now made at the start of each group. Before, one such row lived through all the migrations.

This is commit `b934759236` of #23291, alone and unchanged. That pull request takes it back with its next merge of `main`.

**Proven by:** @@PROVEN@@

**Not proven:** @@NOTPROVEN@@
