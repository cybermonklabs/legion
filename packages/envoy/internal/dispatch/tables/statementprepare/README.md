# Static SQL preparation

`TestEveryStaticStatementPreparesOnTheMigratedSchema` checks the analyzer's whole production SQL inventory against a private PostgreSQL 18 database from `storetest.Open`.
The database contains the current migrated schema.
The test fails if its PostgreSQL service is absent or uses another major version.

The `statement_inventory` Bazel rule reads the same source scope and compiler exports as SQL lint.
Its `go_source_tree` holds that complete scope at repository-relative paths.
The action copies the sandbox-staged tree with `cp -RL` into its private work directory because the shared architecture-note reader accepts only regular files, not sandbox symlinks.
Compiler exports stay execroot-relative and resolve from the action's unchanged working directory, independently of the private source copy.
It writes one content-addressed manifest for all preparation targets.
No generated inventory is committed.
The action declares every source input and compiler archive, and permits no network access.

The version 1 JSON document contains:

- `version`: the format version, `1`.
- `modules`: every module ID from the existing table ownership reader, including modules with no static SQL.
- `files`: every production file the shared census scanned.
- `sites`: every `sqlsites.StatementSite`, with its exact SQL and original module, position, holder, name, class, kind, status and detail.

`SQLPREPARE_INVENTORY` names the manifest in the test's runfiles.
`SQLPREPARE_EXPORTS` names the declared compiler exports used by the small inline-extraction control.
Without Bazel or a partition selector, a direct Go test can load the complete source census itself.

`SQLPREPARE_PARTITION` optionally selects a zero-based `index/count`.
Each entire module belongs to `fnv32a(module) % count`.
All indices must run for a partitioned check.
Each report includes the complete module-to-partition assignment and each selected module's expected, prepared, unresolved and unsupported totals.
Modules with no static SQL remain in that report.
Without a selector, one target checks every module.

Expected sites come directly from the shared census, never lint violations or baseline allowances.
Prepared sites must match expected sites in both directions, by module, source position, holder and kind.
The comparison also checks exact statement metadata.
Equal SQL at separate sites remains separate inventory entries.

The test uses a raw harness connection from its private store database.
Every complete static statement uses PostgreSQL's Parse and Describe messages, including utility statements.
The parser splits multiple statements at its reported byte offsets, preserving each component's original text.
A site counts as prepared only when every component succeeds.
Before preparation, the parser identifies complete `CREATE TEMPORARY TABLE` components in the static inventory.
The harness executes only those components inside a disposable transaction so later statements can resolve their temporary relations.
Temporary setup is deduplicated by exact SQL, but every original site still receives its own Parse and Describe.
Savepoints let a failed preparation report its exact site without preventing later statements from preparing.
Rollback removes temporary setup when the run ends.
The harness executes no persistent production DDL or DML and never uses the restricted classed transaction's `Prepare` method.
Unresolved inputs and unsupported execution forms remain explicit report entries.
Declared fragments are not complete statements and are not separate preparation inputs.

Failures identify the module, source site, statement name, component SQL, PostgreSQL SQLSTATE, column metadata, position and message.
The focused controls cover a dropped column outside delivery, a missing expected site, changed or extra sites, and omitted inline extraction.
The temporary-relation control checks rollback, repeated source sites, continued preparation after an error, and no persistent SQL execution.
The inline control reads a fixed source fixture through the real scanner, so it still detects omitted extraction when the production inventory changes.
