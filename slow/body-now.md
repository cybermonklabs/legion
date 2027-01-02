**Outcome:** `store_test` no longer fails because one test takes longer than its 60 s.

**Why:** INFRA-10507, with the repair that INFRA-10598 wrote. `TestTheReleaseBeforeWritesAfterEachFileOfTheStamps` applies every migration since 29 December one by one, and writes and reads after each. That is about 370 migrations today, and each new migration makes it longer. In one run on the build cluster it took 85 s, and that failed its part of `store_test` (run `20270102T093242Z-9f09d47a2d30-5507`).

**Change:**

- The test splits its migrations into eight groups of equal length. Each group starts from a database at the migration before its first one, and the groups run beside each other.
- Each migration is still applied alone, with the same writes and reads after it. The test keeps its name.
- One thing that it proves is narrower. The row that is written before the first migration, and changed after each one, is now made at the start of each group. Before, one such row lived through all the migrations.

This is commit `b934759236` of #23291, alone and unchanged. That pull request takes it back with its next merge of `main`.

**Proven by:** runs on the build cluster.

- **Time:** at this head, on `main` `1f224b40e2e3`, the test takes 22.9 s of its 60 s, and no group takes more than 6 s. The three targets of the run passed: `store_test_shard_8`, `go_vet_linux` and Gazelle (run `20270102T111046Z-60c2e5b59521-beb0`).
- **It still finds the fault:** in a control, the migration `20270102002800` drops the trigger that stamps a comment. The test fails from that migration on and names it: `after 20270102002800_comment_act_tables.up.sql the message and the comment ... hold SEEDA none, want SEEDA SEEDB`. Only group 8, which holds it, fails (run `20270102T112740Z-eac08a492c7c-77ca`, at `eac08a492c7c`).
- **Before and after:** INFRA-10598 measured the part of `store_test` that holds this test, 44.6 s before (run `20270102T091641Z-77da914969b8-91e0`) and 20.0 s after (run `20270102T091641Z-2f1c5fcc6db3-1a2b`).

**Not proven:** a fault that shows only on a row older than one group of migrations, or only with more than 47 messages in the database. Before, one older row lived through all the migrations.
