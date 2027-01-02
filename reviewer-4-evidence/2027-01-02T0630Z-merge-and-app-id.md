# #20257, read between 06:20Z and 06:30Z on 2 January 2027

PR head: `ed48b3d291cd446442bca16518c937e836cdbf44` (conflicts with `main`). Repair: `4c1ec4f8028b55e7bec0210ad3302390b2928fe6`. All of this is source reading. No test ran.

## Hand-resolved merge `efb43b5e80e5c348cba453b43eb2d19dc4ba9643` (parents `ed48b3d291c`, `7d673cb7486`)

- `git show --remerge-diff` lists five files, all in `store/advisorystore`: families.go, keys_test.go, order.go, rows.go, statements.go.
- Both sides are kept. Against `main`, the directory gains only the check-run-journal entries: the key in statements.go, the row in families.go, the list and `check_run_journal_lock` in rows.go, the place in order.go and README.md, the case in keys_test.go, the base key in keys_at_base.txt.
- The key constant 0x43484b4a524e414c equals 4848207781444862284, the number in the migration.
- `4c1ec4f8` corrects the registry's words and the keys_test case to the final lock design: only a write of an attempt takes the lock.
- `git merge-tree` of `4c1ec4f8` with `main` at `008a96296ae2f7f9a79885dcc17f7e5fa2860602` shows no conflict.
- Go product code names the old pair only in the registry's description, the row-security classes and the generated list of SQL functions.

## App-ID finding: OPEN again since 07:10Z

**Correction:** the last point of this section was wrong. `4c1ec4f8` misses the sentence in two cases. See `final-findings.md`.

- INFRA-10507 spec v12, approved 2027-01-02T06:20:14Z by the parent architect (session 01a2cead-1dfb-779c-b14e-a80c3eff9b1a), sha256 251d836d593b9441b7a5ae4a97c1328936e347d3c0880a4a8795d1e2d5353888.
- v11 to v12 changes one sentence: "The new build writes the id with its first write after GitHub has named the App."
- `4c1ec4f8` meets it: `readAppID` keeps the named App in `namedApp` and each later write carries it. The upsert (publisher.go:33-34) and the mirror (migration line 123) keep a known id for the same run.

## Still needed before a verdict

- The pushed head of #20257, its CI and the builder's tests.
- tester-4's two runs of `c-values-kept` at that head.
- Both audits on the range since `ed48b3d2`.
