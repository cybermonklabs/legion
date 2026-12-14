# Dispatch store

`migrations/` holds every `<version>_<name>.up.sql` boot applies in version order.
`<version>` is one of the numbers the set grew up with, each of whose files keeps the number it landed with, and for every migration added since the UTC moment its author created it, `YYYYMMDDHHMMSS` (`date -u +%Y%m%d%H%M%S`):
two pull requests open at once cannot both claim one timestamp, while both would claim the next number.
This file sits beside that directory rather than in it because the directory is embedded with `all:`, and both readers of it, `pgmigrate.LoadBuilt` at boot and `pgmigrate.Load` in the store's tests, refuse a set holding a file named anything but `<version>_<name>.up.sql` or `.down.sql`, which would refuse every boot.

Boot applies every version `schema_migrations` lacks, in version order, so a fresh database applies the whole set in that order, and a migration that merges below one a database has already applied still runs there, once.
A deployed database applies a migration when the release carrying it deploys:
if T2's release deploys before T1 merges, that database applies T2 then T1 while a fresh one applies T1 then T2.
So a migration must not depend on its order relative to one written in a concurrent pull request, another branch open at the same time;
one that needs another's effect is written after that one has merged.
`max(version)`, the `schema_version` `/healthz` reports, is the highest version applied, not proof that every version below it is applied, which is why the auto-deployer's rollback guard compares the whole set of recorded versions.

**Each table has one owner, and only that owner's code writes it.**
`internal/dispatch/tables/records/` holds one YAML record for each Dispatch table: its owner, its class, its lifecycle, its past-time treatment, and the triggers, functions and notifies the catalog reports on it.
`internal/dispatch/tables/owners/` holds one file for each owner, a module of `.dispatch/architecture/`, with lists for `functions`, `views`, `sequences` and `types`.
The lint job runs golangci-lint built with the `sqlowner` analyzer (`packages/envoy/sqlcheck`), with `.golangci-boundaries.yml`, over the packages that `internal/dispatch/tables/lint-packages.txt` lists, which `go run ./cmd/dispatch-modules write` writes from the module notes' `paths`.
In Go code, `sqlowner` refuses SQL outside the owner's store package (`place`), an SQL call whose statement it cannot read (`dynamic`), and a write to a table whose record names another owner (`owner`).
A read-only statement outside a store passes when each record of its tables lists the reading package.
In the database, `TestNoTriggerOrFunctionWritesATableItsOwnerDoesNotOwn` refuses a trigger or function that writes a table of an owner other than the one whose owner file names it.
The depguard rule `dispatch-pgx-in-stores` refuses a pgx import outside a store package, test support (each directory whose name ends in `test`, `internal/dispatch/testlimits`, `internal/dispatch/benchtime` and `internal/tests3`) and `internal/dispatch/platform`, except for the files its `platform`, `baseline` and `shared` lists name.
`internal/dispatch/tables/baseline/` lists each site that the rules refuse and that was there before the lint, by rule and by holder, with its count of sites and the tables it writes; `baseline/functions.txt` lists each database function that writes two owners' tables.
The lint's next step, `go run ./sqlcheck/cmd/sqlbaseline -check -base <base>`, refuses a baseline line, a higher count or an entry of the pgx `platform` or `baseline` list that the base does not hold, and a line that no longer matches the code (see below); the `shared` list may take new entries.
`sqlowner` reads the baseline files and the module notes (`.dispatch/architecture/`) from the checkout, and the table records and owner files from the copy that `tables.Load` embeds in `custom-gcl` when it is built.
After a local edit of a baseline file, a table record, an owner file or a module note, run `custom-gcl cache clean` before the next local lint run, and after an edit of a record or an owner file build `custom-gcl` again first (`golangci-lint custom` from the repository root): golangci-lint's cache does not key on those files, and CI starts with no cache.

In each new `.up.sql` file, put `-- owner: <owner ID>` on line 1, or on line 2 if line 1 is `-- pgmigrate:non-transactional`.
Use an ID from `internal/dispatch/tables/owners/`; an existing table's owner is in `internal/dispatch/tables/records/`.
One migration may write or alter only tables of its owner, or new tables it creates.
A view, a sequence no table owns, a type and a domain belong to the owner file that names them.
List a new object in its owner's file in the same change; `TestEveryViewSequenceAndTypeHasOneOwner` compares these lists with the migrated database.
If a table change requires a view over several owners' tables to be rewritten, put the rewrite in a separate migration whose `-- owner:` line names the view's owner; both migrations may be in the same pull request.
The check runs the added migrations on a scratch database: CI's edited-migrations step starts a Postgres for it where the head adds a migration, a local run passes `--postgres <URL of a superuser>`, and the package's tests read `DISPATCH_TEST_DATABASE_URL`.
It copies the base's migrated set, gives each table, view, materialized view, sequence no column owns, type, domain and function a role of its owner as its PostgreSQL owner, and runs the added migrations in version order, each on its own connection as its owner's role, one statement at a time, so a later migration sees what an earlier one made.
An object in `public` takes the owner of the head's record or owner-file entry of its kind and name, else the base's; an object outside `public` takes the base's entry alone, and has no owner where another schema holds an object of its kind and name.
PostgreSQL keeps an object's owner through a rename, a move and a `create or replace`, so an owner follows its object and not its name, and an index and a sequence a column owns have their table's owner.
Before each statement, each rule reads the object that a name resolves to in that migration's session, as PostgreSQL resolves it there, and that object's owner; an error PostgreSQL raises for a statement refuses the migration with PostgreSQL's message.
A plain `create` of a relation, and the new name of a rename or a move, fail in PostgreSQL where a relation of any kind, an index or a sequence among them, holds the name in that schema; where none does, a new relation of `public` is the migration owner's unless a head entry, else a base entry, of any kind names it for another owner.
A `create … if not exists` or a `create or replace` of a name that a relation holds is judged as a change of that relation, under its owner; `if not exists` then creates nothing.

Each owner's role logs in and is not a superuser, and it has no `CREATEROLE`, `CREATEDB`, `REPLICATION` or `BYPASSRLS`.
On another owner's table it holds only `SELECT`, `REFERENCES` and `TRIGGER`, and on another owner's sequence only `SELECT`, also for the ones a later migration makes.
So PostgreSQL itself refuses the migration's role a write of another owner's table on every path, stored code that no rule reads included, such as the triggers of a foreign key; code that runs with another owner's rights, that owner's trigger functions, is judged by the rules below.
The check reports that refusal in its own words, with the object, its owner and the migration's owner, and PostgreSQL's message after them.
It never uses `SET ROLE`, which a migration could undo with `RESET ROLE`.
`platform`'s migrations run as `platform`'s role too.

A statement that the rules admit and that PostgreSQL refuses the migration's role only because the role does not own an object runs through one function of the check that a superuser owns, where only a statement that evaluates no stored text goes.
The function takes the statement and a one-time token, which the check wrote and committed before on a connection of its own, and it runs the statement with event triggers off.
These statements are a drop, rename, comment or extension dependency of a trigger on another owner's table whose function the migration's owner owns, and, for `platform`, a `CREATE EXTENSION` of a version that is not trusted, a change of an extension that a superuser made and each statement of an event trigger; an extension statement runs the extension's own script from the server.
The check decides it from the statement and the catalog before the statement runs, never from a refusal, so a statement that PostgreSQL refused never runs again with a superuser's rights.
A change by its owner of a function with an execution role (see below) runs as the migration's role: the check gives the function to that role for the statement, and gives it back to its execution role, as `SECURITY DEFINER`, after it.
A publication for all tables also needs a superuser; the rules refuse it for every owner.

The check judges `ALTER … OWNER TO` against the object's current owner.
A statement made only of owner changes does not run.
A mixed `ALTER TABLE` runs its other subcommands, without its owner changes, as the migration's role, so the relation keeps its owner mark.
`ALTER SEQUENCE … OWNED BY NONE` makes a free sequence of the owner file that names it.

After each statement, the check compares definition catalogs with their earlier rows.
The comparison covers names, schemas, owners, ACLs, definitions and comments.
It refuses changes to another owner's object that no rule admitted.
Catalog queries call their functions as `pg_catalog.<name>` and hash catalog references as numeric OIDs.
A migration's `search_path` changes neither the rows they hash nor the functions they call.
Checker reads preserve the migration's effective settings.

After the last migration, each table has a head record, each other such object a head owner-file entry, each record and entry names an object of the database, and each object's owner is its entry's.
The check is default-deny: each statement kind and `ALTER TABLE` subtype it admits has a rule that names the owners of what it changes, and it refuses any other kind, a `cascade`, `drop owned` and `reassign owned`.

The check refuses `COPY … PROGRAM` before execution with `COPY PROGRAM is not allowed`.
This applies in both directions, through called bodies and through constant `EXECUTE`.
Other `COPY` statements keep their existing rules.
`COPY FROM` checks the target table's owner.
`COPY TO` adds no write target; a `COPY TO` a server file fails in PostgreSQL, because no owner's role may write a server file, which could be the data file of another owner's table.

An added migration may not change another owner's table, index, sequence, constraint, trigger, policy, partition or inheritance child, function, view, type or domain, or grant or revoke privileges on another owner's object; a schema, an extension, an event trigger and a default privilege belong to `platform`.
An added migration creates and alters no domain and uses none, creates no base type, and creates no range type that names a `CANONICAL` or `SUBTYPE_DIFF` function; the check refuses each such statement, naming the domain or the type.
This includes a domain rename, a rename of its constraint, a schema move and an owner change.
PostgreSQL runs a domain's check, and the input function of its base type, wherever it makes a value of the domain, and a type's own functions wherever it makes a value of the type, and no reading of a migration can list those places.
The shell form `CREATE TYPE name;` is refused too: it exists only to be completed as a base type.
A read of an `information_schema` view keeps the rules of a built-in: its casts reach only PostgreSQL's own fixed domain checks, and `ALTER DOMAIN` is refused.
A called built-in passes when the catalog marks it immutable or stable (outside the refused query, cursor and relation-reading built-ins below), when a rule names the object it changes (`nextval`, `setval`, BRIN and GIN maintenance), or when `internal/dispatch/tables/sqltree/builtins.txt` gives the reason it changes no object; a called schema function passes when everything its body changes belongs to the migration's owner.
The check refuses calls to `table_to_xml`, `table_to_xmlschema`, `table_to_xml_and_xmlschema`, `schema_to_xml`, `schema_to_xmlschema`, `schema_to_xml_and_xmlschema`, `database_to_xml`, `database_to_xmlschema`, `database_to_xml_and_xmlschema`, `query_to_xml`, `query_to_xmlschema`, `query_to_xml_and_xmlschema`, `cursor_to_xml`, `cursor_to_xmlschema`, `ts_stat`, `ts_rewrite`, `satisfies_hash_partition` and `pg_get_partition_constraintdef` by name: each runs a query, a cursor or a relation chosen by its arguments, or builds the partition key of a relation chosen by OID.
An explicitly schema-qualified user function with one of those names keeps the schema-function rules.

The check reads a called function's body as earlier statements and migrations left it.
It resolves names under the function's `SET search_path` option, or the caller's path when the function sets none.
It reads every name before the body's statements run.
It refuses these bodies:

- A body changes `search_path` and runs another command.
  The check includes effects from resolved helper calls, including transitive calls.
  It recognizes qualified `set_config`, case-varied or quoted setting names, `SET`, `RESET`, `RESET ALL` and constant `EXECUTE`.
  A nonconstant setting name passed to `set_config` may change `search_path` too.

- A body renames, moves or drops a relation that another command names.

- A body defines a function before calling it.
  The new function cannot be resolved before the body runs.

- A body creates a missing table before using it.
  The refusal explains when the table is missing:
  `table "<name>" does not exist when the check reads the body: it reads each name of a body before the body's statements run`.

The same commands as top-level statements are checked in order under the settings and names each earlier statement left.
Legitimate top-level session settings and function-local paths remain allowed.
A function's `SET search_path` option restores local path changes when the function returns.
It does not stop an ordinary `SET` or `set_config(..., false)` from changing the caller's path.
The check propagates those non-local effects to the caller.

Beside the calls a statement's text makes, the check reads from the catalog, before the statement, what PostgreSQL may run for each relation the statement reads or writes, as PostgreSQL deparses it under the statement's `search_path`.
For a view or a materialized view it reads, that is its query, and the query of each view that query reads in turn; for a table it reads, each row-level security policy.
For a table it writes, each child and partition the write reaches, and, for an update or a delete, each table a foreign key with `CASCADE`, `SET NULL` or `SET DEFAULT` reaches from it in turn, it is also each column default and generated column, each check constraint and default of its columns' domains, each rule's condition and action, and each trigger's `WHEN` condition.

PostgreSQL also folds each immutable call with constant arguments of a table's partition-key expressions and its ancestors', its check constraints, its index expressions and predicates and its statistics expressions (`eval_const_expressions`) wherever it plans a query of the table or proves a constraint from its checks: it builds the partition key (`RelationBuildPartitionKey`), excludes the table from a plan or proves a constraint implied (`relation_excluded_by_constraints`, `ConstraintImpliedByRelConstraint`), reads the index's expressions (`RelationGetIndexExpressions`, `RelationGetIndexPredicate`) and plans with the table's statistics (`get_relation_statistics`).
So the check reads each call of those texts, which a call whose arguments are columns can inline into one that folds, for each table a statement reads or writes, each child a read reaches without `ONLY`, and, for these statements, the tables named with each:

- `ALTER TABLE` of a table, with its children without `ONLY`: `SET NOT NULL`, `ADD … NOT NULL` and `ADD PRIMARY KEY` prove the not-null constraint from the table's checks (`set_attnotnull`).

- `ALTER TABLE` that rewrites the table or validates a constraint, with its children without `ONLY`: `ALTER COLUMN … TYPE` (`ATPrepAlterColumnType`, then `ATPostAlterTypeCleanup` for the column's constraints), `SET EXPRESSION` (`ATExecSetExpression`), `ADD COLUMN` with a generation expression, an identity, a default or a serial type (`ATExecAddColumn`), `SET LOGGED` and `SET UNLOGGED` (`ATPrepChangePersistence`), `SET ACCESS METHOD` (`ATPrepSetAccessMethod`) and `VALIDATE CONSTRAINT` (`ATExecValidateConstraint`).
  They evaluate over the rows, through `ATRewriteTable` and the index rebuild of `finish_heap_swap`, the table's column defaults, generated columns and domain checks besides the texts PostgreSQL folds, and the check reads them even where PostgreSQL rewrites nothing.

- `ALTER TABLE … ATTACH PARTITION` (`ATExecAttachPartition`): the partition-key expressions of the parent and of each of its ancestors, over the rows of the attached table and its partitions, the parent's own key over the rows of its default partition (`QueuePartitionConstraintValidation`), and the expression and predicate of each index of the parent that the attached table has no match for, which it builds there (`AttachPartitionEnsureIndexes`).
  It folds the checks of each table it scans and the indexes of the attached table, so the check reads those of the attached table and of the parent's partitions.

- `ALTER TABLE … DETACH PARTITION` (`ATExecDetachPartition`): where a foreign key references the parent, the partition's constraint, of the parent's key and each ancestor's, in the query of the rows that reference the partition (`ATDetachCheckNoForeignKeyRefs`, `RI_PartitionRemove_Check`), which plans the partition and the referencing tables.

- `ALTER TABLE … ADD FOREIGN KEY`, `VALIDATE CONSTRAINT` and `ALTER CONSTRAINT … ENFORCED`: the query of the foreign key's validation (`validateForeignKeyConstraint`, `RI_Initial_Check`, `ATExecAlterConstrEnforceability`), which plans the table and the table it references.

- `CREATE TABLE … PARTITION OF` (`DefineRelation`): the parent's partition-key expressions over the rows of its default partition (`check_default_partition_contents`), whose checks it folds, and each index of the parent, which it clones onto the new partition (`DefineIndex`).
  The check reads the parent's keys and indexes whether or not the parent has a default partition.

- `REINDEX` of a table or of an index (`reindex_relation`, `reindex_index`) and `CLUSTER` (`cluster_rel`), with the table's partitions, and `REFRESH MATERIALIZED VIEW` for the view's indexes (`ExecRefreshMatView`): as for an `ALTER TABLE` that rewrites the table.

The check refuses `VACUUM FULL` (`cluster_rel`) and `ANALYZE` (`compute_index_stats`, `BuildRelationExtStatistics`), which have no rule, and `ALTER DOMAIN … ADD CONSTRAINT` or `VALIDATE CONSTRAINT` (`validateDomainCheckConstraint`, `validateDomainNotNullConstraint`) with every domain.
This list is not every place where PostgreSQL runs a stored text: a foreign key's own triggers plan the other table of the key at a plain `INSERT`, `UPDATE` or `DELETE` (`RI_FKey_check`, `ri_restrict`), and `CREATE INDEX` on a partitioned table reads the partition key of each partition it recurses into (`DefineIndex`).
The reads above give the rules' refusal for the forms they name; for the rest, a write of another owner's table from such a text fails in PostgreSQL, because the migration's role may not write that table, and the check refuses the migration with PostgreSQL's message.

The check judges a view's query, a rule's action, a policy and each expression by the migration's rules, so each call they make is a call of the statement, and the body rules above read those calls as the command's.
So a block that reads a view whose query calls `set_config`, or fills a default that calls it, and then runs another command is refused.
A relation of `pg_catalog`, of `information_schema` or of an extension keeps the rules of a built-in: the check reads nothing it runs.
Each trigger function runs with its owner's rights on the scratch database, since the check makes it `SECURITY DEFINER`, and passes when everything its body changes belongs to the function's owner.
So `events_session_title`, which `agents` owns and which writes `session_titles`, passes when `platform` writes `events`.
It may also write another owner's table that the function's line of `internal/dispatch/tables/baseline/functions.txt` lists in both the base commit and the head, so a pull request cannot add a line to admit its own migration's write.
On the scratch database such a function belongs to an execution role of its own, a member of its owner's role that also holds the writes its lines name and that no login role is a member of, and every rule reads that role as the function's owner.
A body a migration stores reads the triggers of each table its writes reach, including through a foreign-key action, again at the file's end.
These triggers are judged under the same function-owner and baseline rules.
The check refuses, by its name, a schema function it reaches this way whose body is in a language other than SQL and PL/pgSQL.
It refuses a trigger or an event trigger whose function is PostgreSQL's or an extension's, or in a language other than SQL and PL/pgSQL, when the migration creates it: the trigger runs after the migration, and the check cannot read what its function writes, such as the table that `refint`'s `check_foreign_key` takes from the trigger's arguments.

A body that can run after the migration is judged as it will resolve there: a function's body, and each function body that a stored text reaches (a partition key, an index expression, a check, a default, a statistics expression, a view, a policy, a rule or a trigger).
Its relation names resolve as they do outside the migration's session: the temporary schema is left out, also where the function's own `SET search_path` lists `pg_temp` first, and a name qualified with it is refused.
A body with no `SET search_path` of its own is judged under the caller's path and again under `public`, the path a session of the runner resets to.
The check judges each body that a migration stores when it stores it, and again at the end of the file, as the file left the names it reads.
Such a body may call no function of `pg_temp`, which no later session holds.
A function of `pg_temp` and a `DO` block run only in the migration's session, so their names keep the session's resolution.
A body that a statement of the migration runs, a call's or a trigger's, is judged with its names resolved in the migration's session too, since it runs there as well.
A name of such a body that resolves there to a temporary relation, or to another relation or other functions than it does after the migration (under the body's own `search_path`, else `public`), such as a relation or a function of the migration ahead of `pg_catalog` in a path the migration set, is refused, whether the body reads, writes or calls it: the body would act on one object there and on another after the migration, and another owner's trigger could take from the migration's object which of its own rows to change.
A migration may change only a setting that changes no row a statement reads or writes: a timeout, a planner, cost or memory setting, a message setting, or `search_path`, which the rules above judge.
It may not change another, such as `standard_conforming_strings` or `DateStyle`, by `SET`, `RESET`, `set_config`, a function's `SET` clause or a `DO` block: a body that runs in its session, another owner's trigger among them, would compute under the migration's value there and under the runner's after it.
A custom setting, whose name holds a dot, may change where no function of another owner names it, as `graph`'s `priority_members_mark_exclusive` marks its transaction for `graph`'s own `priority_members_lock_shared`.
A deferrable trigger on a table the migration wrote, by any path, can run at its commit, still in its session, so the end of the file reads again, there too, the function of each such trigger of another owner on each table whose rows the transaction wrote (`pg_stat_xact_user_tables`), and each trigger function of the migration's owner.

It refuses a call from a stored body to a function of which a later added migration of the pull request creates, replaces, renames to or moves into `public` an overload, since a database may run that migration before the body's first call.
A stored body that no function holds once the file has run, because the file dropped or replaced its function, runs nothing later, so the check reads none of its calls; a body that some function still holds, under any name, is read.
Add the rule of a new statement kind or subtype, or the reason of a write-free volatile built-in, in the change that first needs it; the first line of `builtins.txt` is the command that writes it again from a migrated database.

The command keeps its own cache of migrated templates.
It builds from the longest cached prefix of the migration set.
It does not use storetest's private template helpers.

`acquireBuildLock` bounds each template build-lock wait with a temporary server-side `lock_timeout`.
The bound is `buildLockTimeoutCap` (ten minutes) or the caller's remaining deadline, whichever is less.
This is a standalone wait cap, not time reserved within the CI job.
Caller cancellation also ends the wait.
The diagnostic names the template build lock and its bound.

The check restores the connection's previous `lock_timeout`.
An ordinary server-side lock timeout preserves the connection and its template holds.
If cancellation or an error closes or breaks the connection, the check invalidates its recorded holds before reuse.

For each new table, run `go run ./internal/dispatch/tables/cmd/tables -migrate -new -dsn <test database URL>` from `packages/envoy` against an empty test database.
Commit the generated file in `internal/dispatch/tables/records/`; it takes its table name, triggers and functions from the migrated schema.
Replace `owner: TODO` with the owner that writes the table, and set its `class`, `lifecycle` and `as_of` treatment.
Use the lists in `internal/dispatch/asof/shadows.go` to choose the past-time treatment.
For a `backfill` or `cursor` class, set `lifecycle_reason` to explain why the table is one-time or lasting.
For a `one-time` lifecycle, set `retire` to the condition that must hold before a later migration can drop the table.
`TestEveryTableHasOneRecord` compares the records with a freshly migrated schema.

CI also lints each added migration with Squawk, as described below.
Put each `-- squawk-ignore` at the affected statement, not at file scope; the owner check rejects `-- squawk-ignore-file`.
For `ban-drop-column`, `ban-drop-table`, `renaming-column`, `renaming-table` or `changing-column-type`, put `-- contract: legion-envoy-v<major>.<minor>.<patch>` on the line immediately before the `-- squawk-ignore`.
Choose a release that works without the old schema: `origin` must list its tag, and the tag must name a release at or above `legion-envoy-v30.11.0`.
The tag must also be an ancestor of CI's comparison base, which is the branch's merge base with `main` by default on a manually started branch run.
The `dispatch-two-builds` job runs a separate Go two-build test leg pairing this change with each distinct contract release and requires every leg to pass.

**Pull requests opened before the SQL lint.**
CI reads the cutoff from the first commit on `main`'s first-parent history that adds `packages/envoy/sqlcheck/rules.go`, and reads the pull request's creation time and changed files from GitHub.
For a pull request opened before that cutoff, CI allows new `place`, `dynamic` and `owner` baseline lines for holders in files its own diff adds or changes.
It also allows exact pgx baseline globs for those files when they import pgx.
Each allowance is logged with the pull request number; missing history or pull request data grants no allowance.
An up migration that such a pull request adds needs no owner line, and CI logs each one.
Table records and the tests for any named contract release still apply.

When you merge `main` forward into one of these pull requests, save the repository-relative paths that the pull request itself adds or changes to a file, one path per line.
For example, from the repository root, run `git diff --name-only --diff-filter=AMRC origin/main...HEAD > /path/to/pr-files.txt`.
From `packages/envoy`, run `go run ./sqlcheck/cmd/sqlbaseline -baseline-add-files /path/to/pr-files.txt` and include the changed SQL baseline files and `.golangci-boundaries.yml` in the pull request.
The command adds new lines and globs only for the named files.
It keeps an existing line whose writes are unchanged, count and all, and writes again at the head's count a line of a named file's holder whose writes changed.
So a holder that gained a site and no new write keeps its old count, and its `sites=` is raised by hand to the scanner's count.

The baseline step refuses exact pgx globs for files that do not exist or import no pgx.
Remove the glob in the same change that removes the file or its last pgx import.
The baseline step refuses a SQL baseline line if its count exceeds the holder's sites at the head, if it names a table absent from the holder's writes, or if the holder has no sites.
From `packages/envoy`, run `go run ./sqlcheck/cmd/sqlbaseline -baseline` to lower or remove stale lines in the same change.
If two pull requests lower the same line, Git can keep a count above the number of sites in the merge group.
Merge `main` forward, then run the same command again.

The blocking lint also checks generated Go files (`linters.exclusions.generated: disable`).
In non-test Go files that Dispatch module notes claim, the baseline step refuses new `//nolint` directives that name `sqlowner`, `depguard`, or `all`, or name no linter.

When you move a Dispatch package, rename its SQL baseline file to the new package path and update each exact pgx glob for its moved files in the same change.
The baseline step uses Git's rename detection and logs each moved glob.
Git requires at least 50% similarity by default, so a file rewritten below that threshold counts as a new exemption.

An unmarked migration and its version record commit in one transaction.
A file whose first line is exactly `-- pgmigrate:non-transactional` must hold one statement: one non-unique `CREATE INDEX CONCURRENTLY IF NOT EXISTS`, or one `DROP INDEX CONCURRENTLY IF EXISTS` of one index with `RESTRICT`, the default.
It runs outside a transaction under the same migration key's session-level advisory lock through its separate version insert.
An unmarked migration waits at most five seconds for each lock (`pgmigrate.LockTimeout`), and a marked one at most five minutes (`pgmigrate.IndexBuildLockTimeout`); both modes share the lock diagnostics.
Every wait for that key polls `pg_try_advisory_lock` with nothing open between two tries, because a blocking wait deadlocks with the concurrent index build that holds the key.
For a build, the concurrent mode drops an INVALID index of the migration's own name on its own table and builds it again, refuses an index of that name on another table with an explicit `DROP INDEX CONCURRENTLY` recovery command, and refuses a relation of that name that is no index by name, to be renamed or removed, instead of recording a skipped, incomplete build as success.
A drop needs neither step: its `IF EXISTS` makes a repeat drop nothing, and the next attempt finishes a drop that failed after Postgres had marked the index INVALID.
A plain `drop index` takes ACCESS EXCLUSIVE on the table, and every new read of the table queues behind its wait for that lock; the concurrent drop takes SHARE UPDATE EXCLUSIVE, which no ordinary read or write waits on, so a drop of an index on a table every request reads is written this way (`20261207080201_drop_issues_in_flight.up.sql`).

The runner tries either mode again after a lock timeout while the run's three-minute retry budget (`pgmigrate.LockTimeoutRetryBudget`) holds the next pause.
Each unmarked migration also runs under a transaction-local `statement_timeout` of five minutes (`pgmigrate.MigrationStatementTimeout`).
A migration can change that bound with its own `SET LOCAL statement_timeout`.
A statement that runs past it fails the migration as a statement timeout, which the runner does not try again.
The runner sets no statement timeout for a concurrent index build or drop.
CI lints each added `<version>_<name>.up.sql` under a `migrations` directory of `packages/envoy`, outside `testdata`, with Squawk.
`.github/scripts/squawk-migrations.sh` selects the files against the edited-migrations check's base, excluding existing migrations and `.down.sql` files.
It uses the migration's first-line marker to select the transaction mode, and `.squawk.toml` holds its rules and disabled-rule reasons.
A finding fails CI, and so does an added migration whose name holds a control character, which the script refuses before Squawk runs, since Squawk's report prints each name raw.
There is no pre-deploy migration census.
`.census.sql` companions are refused.

`schema_migrations` records, beside each applied migration's version, an identity, a file's name (`name`) and the sha256 of its whole text (`checksum`), and the sha256 of the text the runner applied (`applied_checksum`); the runner adds the columns to a table an earlier runner made.
The identity is the one the file's first replaces line names, the version's first file, or the file's own where it has none (`pgmigrate.Migration.RecordedIdentity`).
Before it applies anything, under the migration key, the runner judges every recorded row against this build's file of its version (`pgmigrate.Reconcile`), and it judges them all again before each migration it applies, since it gives the key back in between and another process may have recorded a version.
A row whose name is null, as every row an earlier runner wrote, is filled and never refused, and each fill is logged.
A row whose identity is the file's own or one its `-- replaces: <name> sha256:<hex>` lines name, and whose applied text, where it records one, is the file's own text or one its lines name, passes and is left as it is, so the release that recorded it still boots.
A version with no file is left as it is.
Any other row refuses the boot, and nothing applies:
a database that ran another branch's or an earlier commit's migration, or an edit of one, is reset (dropped, created empty and migrated by the server), and a file edited or renamed on purpose gets the replaces line the refusal names, after the ones it has.
`../../../cmd/dispatch/README.md` ("A recorded version under another file") has the refusal word for word.

**An index on a large table can be built concurrently.**
The concurrent mode avoids holding off the table's ordinary writes during a build.
Use a first line of exactly `-- pgmigrate:non-transactional`, then one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`, non-unique and named, in the shape `20261102233630_embeddings_window_owner.up.sql` uses.
`20261116172615_graph_nodes_proposed_index` builds a partial index of the nodes at `proposed`, and `20261122230407_graph_nodes_interaction_live_index` builds a partial index of the interaction nodes of source `going_requests` that are not gone, which the sweep reads for runs past the hour whose row is gone.
Each has a `.down.sql`, the `DROP INDEX CONCURRENTLY` an operator runs by hand outside a transaction; nothing depends on any of these indexes, so rolling back past one is an image rollback alone.
The loader refuses a UNIQUE build in the concurrent mode.

**A migration must leave the release before it able to read and write the schema.**
A Dispatch release rolls, so the old build and the new build run against this schema at once, and nothing at boot refuses a schema newer than the binary knows.
A change is therefore expand-then-contract across two releases:
the expanding migration adds, with a default or a backfill, and the release that ships it writes both shapes, while the migration that drops, renames or narrows ships no earlier than the next release, once no running build reads the old shape.
No migration is an exception:
a change that cannot be written that way is split into releases that can, so no release stops every server process.
The node and tuple store's migrations of lenses and runs of the command bar expand alone:
`20261123174710_lens_catalogue` and `20261123174720_lens_catalogue_further_kinds` write type nodes and catalogue nodes with their tuples, `20261122230406_interaction_source` writes the interaction type's `source` attribute node with its tuples the same way, `20261116081010_block_pointer_targets_present` and `20261117042519_block_moved_to_lens` restate a function that answers every call the release before makes as it did, and `20261126050002_graph_edges_asks_and_store_class` and `20261126050007_graph_edges_store_class_last`, the view's last restatement, restate `graph_edges` with every arm the release before reads.
No migration writes a run's node: `envoy-dispatch backfill-graph-store` does that work in batches while the service runs.
So `envoy-dispatch backfill-graph-store` writes the interaction node and `frame` values of each run recorded before this release, row by row, once the roll that brings it is done.
During a roll the release before records a run with no node, appends its frames with no `frame` value and no lock on the node, and deletes a run's rows an hour old, leaving its node live.
This release keeps a run readable for one hour too; then its sweep states the run's node gone and removes its rows, and the node, its words and its frames stay in the store (`api/going.go`'s `sweepGoingRequests`), and it states gone the node of a run the release before deleted.
The sweep deletes no row of `graph_nodes` or `graph_tuples`.
A frame of this release takes the run's interaction node row `for no key update` before the run's `going_requests` row, so frames of one run queue at the node; a run with none gets its node from its row first, under that row, and no frame waits on a node's row while it holds the run's (`api/going.go`'s `lockGoingRun`).
The `going_events_terminal` index and the frame's `on conflict do nothing` settle a frame both releases write at one sequence, and `backfill-graph-store` mends what the release before wrote.
The same rule holds for everything else the two builds share (request bodies and routes, query values, socket frames, response members, stored documents, NATS stream and consumer settings and subjects, messages, and settings), and the two-build test checks it (`go test -tags twobuild ./cmd/dispatch`).
**Messages:** envelope and payload members are additive, and every consumer ignores a member it does not know;
a consumer ignores an event type or `kind` it does not know, and acks it;
a member or a kind is removed only after no running build reads it.
The decoders that make this true are the listener's (`cmd/listener/delivery.go`), the session plugins' (`packages/envoy-client/src/delivery.ts`, `renderInbound`), the Legion daemon's (`packages/daemon/internal/intake/decode.go`) and the delivery intakes' (`internal/dispatch/delivery/intake.go` and `jobs.go`).

`../../../cmd/dispatch/README.md` has the rule for each surface ("Two builds at once") and for migrations with their examples ("Database migrations"), the naming and the identifiers a set is refused for, and the migration lint and timeouts.

**Copied approvals retain the review's carried version.**
Migration `20261210180602_asks_fill_approved_carries_version` fills a missing `approval.approved.carries_version` from the one matching approved review.
It backfills existing requests and fills older builds' later writes, without overwriting an explicit member or rewriting events.
The Database migrations section of `../../../cmd/dispatch/README.md` describes the match, refusals, locks and rollback.

**A migration that drops a table or column the session rule functions read, or retypes such a column, changes them around it.**
`session_clause_visible` and `session_content_visible` have SQL-standard bodies (`begin atomic … end`), which PostgreSQL stores parsed, binding each name once when a migration creates them (`20261212064519_rule_functions_standard_bodies`).
So PostgreSQL records their dependence on each table and column they read, and refuses to drop such a table or column, or to retype such a column, while they depend on it; a body that still reads it records the dependence again.
A `DROP … CASCADE` of such a table or column drops each function that reads it.
A migration that drops such a table or column first replaces the functions with bodies that do not read it.
One that retypes such a column drops the functions, or replaces them with bodies that do not read it, before the type change, and creates them again after it, in the same migration.

**A read at a past time binds each statement to the cut.**
Package `internal/dispatch/asof` reads Dispatch as it stood at a past time, the cut.
A route that answers `as_of` runs its present statements under a context that carries the cut (`asof.WithCut`).
Under such a context `Pool` binds each statement before it sends it (`asof.Bind`): a statement of `Query`, `QueryRow`, `Exec` or `SendBatch`, and each statement of a transaction that `Begin` or `BeginTx` opens and of its savepoints.
`Bind` puts the shadow of each shadowed table that the statement names in front of the statement, as a `WITH <table> AS NOT MATERIALIZED (…)` member of the same name.
PostgreSQL resolves the table's name to that member before the table, so the statement reads the table as it stood at the cut.
So a read at a cut runs the filters, the joins, the order and the pages of the read at the present.
A shadow answers the columns of its table at the cut (`asof.ShadowedTables`, `TestEveryShadowAnswersEveryColumnOfItsTable`).
It reads `events`, the append-only tables, `post_body_history`, `schema_migrations`, and the present rows of `issues`, `issue_links`, `issue_components`, `priority_tuples`, `projects`, `project_rank_orders`, `asks`, `comments`, `messages`, `comment_deliveries`, `message_deliveries` and `artifacts`.
It keeps a present row only where the row existed at the cut, and takes the row's values at the cut from the events where they record them.
The cut is a `timestamptz` literal in each shadow, written from the parsed time and never from the text of a request.
Each base table in a shadow is named with the schema `public`, so no shadow reads another shadow.
`Bind` refuses a statement that is not a read, and a string that holds more than one statement, so the pool sends nothing and returns the refusal (`*asof.RefusedError`).
A batch that begins its own transaction (`pgx.Batch.BeginTx`) queues a `begin`, which `Bind` refuses.
`Bind` tells a read by the first word after the statement's WITH list, so a read that calls a function that writes, such as `nextval`, passes it.
So every statement under a cut runs in a read-only transaction, and PostgreSQL refuses that write (SQLSTATE `25006`).
A transaction that `Begin` or `BeginTx` opens under a cut is read-only, whatever access mode its options name.
A statement of `Query`, `QueryRow` or `Exec`, and a batch of `SendBatch`, run in a read-only transaction of their own on one pooled connection, and the pool rolls that transaction back when the statement or the batch ends.
That costs two round trips more for each such statement: the begin and the rollback.
A statement that `Bind` changes holds the cut in its text, so the pool sends it with `pgx.QueryExecModeCacheDescribe`, and it leaves no prepared statement on its connection.
pgx sends a batch in the mode of its connection's configuration, and has no mode for one batch, so the pool sends the statements of a batch under a cut one at a time, in order: one round trip for each statement, where pgx sends a batch in one.
The first error of a statement stops the batch, and `Close` runs the callbacks of the statements not read yet, as pgx does.
Under a cut the pool refuses each connection that it hands out and each copy, because a connection sends statements that nothing binds, and a copy writes (`RefusedAtCutError`).
`Acquire`, `AcquireFunc`, `Listener`, `Dedicated`, `CopyFrom`, `BeginTx` with a begin query of the caller's own (`pgx.TxOptions.BeginQuery`, which sets its own access mode) and a transaction's `CopyFrom` and `Prepare` return that error, a transaction's `Conn` and `LargeObjects` panic with it, and `AcquireAllIdle` takes no connection.
The separate pools that `Rooms`, `RoomAppends`, `Compaction` and `Horizon` hand out check no cut: a statement sent through one of them is sent as the caller wrote it, under a cut too.
Under a context with no cut, the pool sends each statement as the caller wrote it.
A table that a read at a cut reads with no shadow is in `asof.MachineryTables`, the state of Dispatch's own machinery read as it is now, or in `asof.CutReadTables`, read under a predicate of its own that holds the read to the cut, each with its reason.

**Thirteen indexes on `events` serve the reads at a cut.**
Each index is a migration of its own, marked `-- pgmigrate:non-transactional`, holding one `CREATE INDEX CONCURRENTLY IF NOT EXISTS`.
The build takes `SHARE UPDATE EXCLUSIVE` on `events`, which no ordinary read or write of `events` waits on.
Each header names the read that it serves and the size of the index on a copy of production's event log; the headers of `events_issue_parent` and `events_issue_blocked_by` give instead the size and the build time of the index on the database `cmd/dispatch-seed` writes at `--scale 1`, since neither was measured on production.
The predicate of each partial index that serves a shadow matches the shadow's list of types because the planner uses a partial index only when the read's condition implies its predicate.
`asof.TestEachEventIndexNamesTheTypesItsShadowReads` compares the type list of each index whose predicate is `type in (…)` or `type not in (…)` with its shadow's list.
`events_created_at` has no predicate, and the predicates of `events_artifact_renamed` and `events_repo_project` each name one type.
`asof.TestTheShadowsUseTheirIndexes` checks that each of the thirteen indexes appears in the plan of the read it serves.
A build that fails leaves an invalid index, which the planner does not use, and the next boot drops it and builds it again.
Reads at a cut stay correct until then, and slower.

- `20261120004315_events_issue_state`, `(issue_key, seq desc) include (created_at)` over `asof.IssueStateTypes`: the newest state of each issue at the cut (the `issues` shadow).

- `20261205233000_events_issue_parent`, `((payload->>'parent'), created_at)` over `asof.IssueStateTypes`, where the payload names a parent: the issues whose state events at or before the cut name a parent (`asof.IssuesNamingParent`), which `api`'s children read (`issueChildrenStatementAtCut`) and the children count of the issue's own row (`issueProgressLateralAtCut`) take before they build any issue's state.
  The `issues` shadow takes `parent_key` from a payload, so PostgreSQL pushes no filter on it into the shadow, and without these candidates such a read builds the state of every issue.
  Its predicate also holds `payload->>'parent' is not null`, which the read's `=` on the same expression proves, and which keeps the events of every root issue out of the index.

- `20261205233001_events_issue_blocked_by`, GIN on `((payload->'blocked_by') jsonb_path_ops)` with `fastupdate` off, over `asof.IssueStateTypes` and nothing else: the issues whose state events name a target in `blocked_by` (`asof.IssuesNamingBlocker`), which `api`'s read of the issues an issue blocks (`issueBlocksStatementAtCut`) takes before it builds any issue's state.
  The `issue_links` shadow takes `target_key` from a payload, so no filter on it reaches the shadow either.
  The read's type test proves the predicate, so the read tests the payload by its containment test alone, and the bitmap heap scan's recheck of each match reads the payload once; a clause on the payload in the predicate, which the read would have to repeat, is rechecked too, and two such clauses read a payload out of its row three times for each match (the migration's comment gives the measurement).
  The predicate keeps no event out for its payload, so each state event whose `blocked_by` is JSON null or `[]` adds one entry, under a key no read of a target uses.
  A GIN index has no order by time, so the read takes every state event that names the target and drops those after the cut by `created_at`.

- `20261120004316_events_ask_state`, `((payload->>'id'), id desc) include (created_at)` over `asof.AskStateTypes`: the newest state of each ask at the cut (the `asks` shadow), and each read at the cut built on `asof.AskEventsAtCut`: an ask's edits and answers (`api`'s `askEventsSource`), the asks' opening event ids (`events`' `openedEventIDsQuery`), a copied ask's history (`docs`' `copiedAskHistoryStatement`) and a session's answers (`sessionanswers`' `cutAnswerEvents`).
  Its predicate also holds `created_at is not null`, which each of its reads implies by comparing `created_at` with `'-infinity'` (`asof.askEvents`), a test every event passes, and a present read of an ask's events does not, so no present read takes it in place of `events_ask_payload_id` (the migration's comment gives the measurement).

- `20261120004317_events_created_at`, `(created_at, id)`: the largest id of the events at the cut, at which a page of `GET /api/v1/events/log` at the cut ends (`asof.NewestEventIDStatement`).

- `20261120140001_events_issue_claim`, `(issue_key, seq desc) include (created_at)` over `asof.IssueClaimTypes`: the claim of an issue at the cut (the `issues` shadow).

- `20261120140002_events_issue_activity`, `(issue_key, created_at) include (seq)` over each type but `asof.IssueStateTypes`, of the events that name an issue: the `updated_at` and the `last_seq` of an issue at the cut (the `issues` shadow).
  Its predicate also holds `issue_key is not null`, which the shadow's `e.issue_key = i.key` implies and a read with no condition on an issue's key does not, so a present read that names an event type but no issue cannot read the whole index (the migration's comment says how one did).

- `20261120140003_events_comment_state`, `((payload->>'id'), id desc) include (created_at)` over `asof.CommentStateTypes`: the events of a comment at or before the cut and its first edit or delete after it (the `comments` shadow), and the creating event of an ask's reply (the `asks` and `ask_followers` shadows).

- `20261120140004_events_message_state`, the same key over the message types: the `edited_at` and the body of a message at the cut (the `messages` shadow).

- `20261120140005_events_repo_project`, `(created_at)` over `settings.repo_project.updated`, serves no read in this release.
  The index stays with the table `repo_projects`, which this release still holds.
  The release that drops `repo_projects` can also drop the index.

- `20261120140006_events_ask_follower`, `((payload->>'ask_id'), id) include (created_at)` over `asof.AskFollowerTypes`: the follows and unfollows of an ask at the cut (the `ask_followers` shadow).

- `20261120140007_events_artifact_renamed`, `((payload->'artifact'->>'id'), id)` over `artifact.renamed`: the name of a document at the cut, the `previous_name` of its first rename after the cut (the `artifacts` shadow).

- `20261130142333_events_artifact_deleted`, `((payload->'artifact'->>'id'), id)` over `asof.ArtifactDeletedTypes`: the deleted mark of a document at the cut, the time and the actor of its newest `artifact.removed` at or before the cut where no `artifact.restored` follows it (the `artifact_deletions` shadow).

- `20261120140008_events_project_setting`, `(project_key, seq desc) include (created_at)` over the project setting types: the default assignee and the gated steps of a project at the cut (the `projects` shadow).

**The keyword table holds each past version of the searchable text.**
Migration `20261120021308_search_text_versions` creates two tables, with no foreign key.
`search_text_versions` holds one row for each version of the text that keyword search reads of an issue, a comment, an issue message or an ask, with the vector of that text.
A new version is a new row, and a row is updated in three cases alone: the fill's re-read, after a fill of a lower rules version wrote (`textversions`' `rereadBatch`), writes again a post's row whose cut body that version read from another source than this build reads first, with its body, its `body_from` and its vector; the fill's spec vector pass narrows an issue version once a later version of the same issue has replaced it (below); and `envoy-dispatch keyword-versions-restore` writes a narrowed row whole again.
`search_text_versions_fill` holds the one cursor row of the keyword fill (`internal/dispatch/textversions`): every event at or below its `event_id` has its rows.
Its `rules` is the lowest rules version that wrote the rows up to the cursor; a batch of a higher version that finds a lower one stored reads again what that version passed over before it writes past the cursor, and only that re-read raises the column.
The fill writes both tables from the event log while Dispatch serves, under the hold `search-text-versions-fill`.
It pauses while an answers read that its process serves takes longer than 800 ms (`../../../cmd/dispatch/README.md`, "Background loops").
No migration writes a row of either table, except migration `20261202072449`, whose volatile default on `search_text_versions_fill.token` rewrites the one cursor row to give it a token.

Migration `20261202072449_search_text_versions_spec` lets a replaced issue version store its spec's vector once.
An issue version's vector is its key and title at weight A and its spec version's text at weight C, and the spec version's own vector is already stored in `artifact_versions.search`, the row (`av`) that the version names by `spec_artifact_id` and `spec_version`.
The fill writes every version whole and marks none, so an issue's latest version is always whole and unmarked.
The fill's spec vector pass (`textversions`' `specvectors.go`) narrows each issue version that a later version of the same issue has replaced, where its vector equals `ts_filter(search, '{a}') || setweight(av.search, 'C')` byte for byte: it stores `ts_filter(search, '{a}') || strip(av.search)` in its place, the key and the title with their positions and the spec's lexemes without them, which the GIN index still holds.
`search_text_versions_spec` holds the marks, one row for each issue version the pass examined, keyed by the issue's key and the version's `event_seq` (`id`, `event_seq`), with no foreign key.
A mark is `'version'` for a narrowed row, with the bytes of the `av.search` it was compared with (`spec_vector_bytes`), and `'row'` for a row the pass keeps whole: one whose vector does not recompose, whose spec vector holds no lexeme or is too large to compare, or that names no spec version or one with no markdown.
The pass writes a narrowed row and its mark in one statement, and the restore writes the row whole again and deletes its mark in one statement, so a read in any snapshot sees an issue row whole and unmarked, whole and marked `'row'`, or narrowed and marked `'version'`.
The migration also creates `server_process_keyword_spec_vectors`, one row per process keyed by its instance, instead of adding a column to `server_processes`, so it takes no lock on that table (`../../../cmd/dispatch/README.md`, "Database migrations" and "Two builds at once").
It adds `search_text_versions_fill.token` too, new for each cursor row written (the column's default, `gen_random_uuid()`), and each mark carries the token of the cursor row the pass wrote it under (`fill_token`).
A mark counts only while the cursor row holds its token, so the marks a fill of an earlier build leaves where it empties the keyword table for a reset log count as none: the relation reads each row under them as unmarked, the pass deletes them at the start of each hold, and the restore deletes them and writes no row.
No migration writes a mark.

`TextVersions.SQL()` is the relation of the version of each item that held at `TextVersions.Cut`, for a statement to join as `from <SQL()> v`.
A version holds at the cut when it started at or before the cut, and no later version of the same item in its owner's `seq` order started at or before the cut.
So an item has at most one version at a time, and none before its first version started.
The SQL writes the cut as a literal in UTC to the microsecond, from the time value and never from the text of a request.
It names each table with the schema `public`, so a common table expression of the statement that joins it cannot replace them.
Its columns, in this order, are a contract (`TestTheKeywordRelationAnswersTheContractColumns`): `kind`, `id`, `issue_key`, `project_key`, `event_id`, `event_seq`, `started_at`, `body`, `spec_artifact_id`, `spec_version`, `search`, `deleted_at` and `match_search`.
`search` is each version's whole vector, which a reader ranks and rechecks a match on.
For an issue row marked `'version'` by a mark that counts it is `ts_filter(search, '{a}') || setweight(av.search, 'C')`, the value the pass proved equal to the vector it replaced, or the stored vector where no `av.search` is found; for every other row it is the stored vector.
The relation reads the cursor row's token once in each statement.
`deleted_at` is the post's own delete mark as the post stands now, `comments.deleted_at` or `messages.deleted_at`, on every version of a deleted comment or message at every cut, and null on every other version, so a reader leaves out or marks every version of a deleted post.
So a search at a cut hides a post deleted after the cut as soon as its delete commits, before the fill reads the delete.
`match_search` is the vector the row stores, which the GIN index `search_text_versions_search` holds, so a reader that matches through the index names `match_search`.
A stored vector holds the same lexemes as its whole vector, so it answers a query's words alone, the query's querytree with each phrase operator made `&` (lexemes, `&` and `|`), as the whole vector does.
So a search at a past time matches `match_search` through the index by the query's words alone (`searchAsOfQueryWords` in `../api/search_as_of.go`) and keeps and ranks the rows whose `search` matches the query, unless its querytree is T, which it tests on `search` with no index read.
The relation reads the mark and `av.search` each by a unique key in its select list, as it reads `deleted_at`, so a statement that never reads `search` reads neither.
A change of a stored `artifact_versions.search` changes the `search` of each `'version'` row that names it, whether it is an update of the version's `markdown`, which the trigger `artifact_versions_search` follows, or a write of the vector past that trigger, and each first sweep of the pass logs at ERROR the marked rows whose spec vector is gone or changed size since it compared them.

A past-time keyword search with no status, author or updated_since filter, and whose query has a word to rank by, ranks posts by their keyword rank before reading their issues at the cut (`searchAsOfBoundedPosts`).
To keep deleted posts out of that ranking without fetching the matched posts' rows, it anti-joins on `id` with `deleted_at is not null`.
Two concurrent partial indexes serve those anti-joins:

- `20261124162630_comments_deleted`, `(id)` on `comments` where `deleted_at is not null`.

- `20261124162631_messages_deleted`, `(id)` on `messages` where `deleted_at is not null`.

`Store.TextVersionsAt(ctx, cut)` answers the relation only for a cut at or before the reach.
For a later cut it answers `*TextVersionsNotReachedError`, whose `Error()` names the reach and the cut.
With no cursor row, the error has `Reached` false and says that the fill has reached no time yet.
The same is true while the cursor row records rules older than `TextVersionsRules` (2).
The first rules passed the edit of an issue message and the delete of a comment or a message, and the fill reads those events again before the row records the rules that read them.
Call `TextVersionsAt` and `TextVersionsReach` with a context that carries no cut (`asof.WithoutCut`): they read the fill's own row and `pg_stat_activity` now.

The reach is the latest time T such that every event whose `created_at` is at or before T has its rows.
This includes an event that a transaction still open will commit.
`ComputeTextVersionsReach` computes the reach in a READ COMMITTED transaction, one statement at a time, in this order:

1. T0, `clock_timestamp()`, and whether the cursor is at most 5,000 events behind the newest event and not past it.
   When it is not, no value is computed and no later step runs.

2. A, the oldest `xact_start` of another client backend of this database that can write an event.
   A backend can write an event when its login is a superuser, when its login or a role it is a member of has `INSERT` on `public.events`, or when its login is a role that the query cannot resolve.

3. B, the oldest `created_at` of the events above the cursor, read in a later statement with its own snapshot, which checks the cursor against the newest event again.

4. The reach: the earliest of A, B and T0 less the margin, 1 s, less 1 µs.

A transaction open at step 2 is in A.
A transaction that commits after step 2 and before step 3 is in B.
A transaction that starts after step 2 started after T0.
The margin covers the moment between the start of a transaction and its report of `xact_start`.
It is a parameter of `ComputeTextVersionsReach`: zero is 1 s, which every serving process uses.
A test may pass a shorter one, through `Store.TextVersionsReachMargin` and the fill's own field, so its waits on the database's clock pass it sooner; no deployment sets either.
No value is computed, and the stored reach stands, while a backend that can write an event is in a transaction whose start this role cannot read.
The same is true while the cursor is more than 5,000 events behind the newest event, and while it is past the newest event after a reset of the log that the fill has not found yet.
The fill stores the reach in each batch's transaction and never lowers it, and a reset of the event log sets it to null.
`Store.TextVersionsReach` computes the reach again and answers the later of the computed reach and the stored reach.
So a database whose fill is caught up and quiet is not refused a cut that the fill has reached.

**The search table holds one row for every item that today's keyword arms search.**
Migration `20261201082431_search_items` creates `search_items` and `search_items_fill`, and `20261201082432_search_items_queue` creates `search_items_queue` and its triggers, with no foreign key.
`search_items` holds one row for each issue, each document of kind `doc` in a project whose latest version holds markdown, each comment, each ask and each message on an issue, keyed by its kind and the id that today's arm answers for it (`buildSearchKeywordLegs` in `../api/search.go`).
A row holds the item's project, issue, author, written time and the node that `refs.VisibleEnd` reads, its text as the functions of its kind's `search` column make it, its vector, and a name field (an issue's key and title as `SearchNameOfIssue` joins them, or a document's name and slug with the name's extension left out as `SearchNameOfDocument` joins them, in the words `SearchNameWords` makes); it holds no issue status, no issue `updated_at` and no visibility.
A row's vector is the vector today's arm of its kind matches, copied as it stands: an issue's, a comment's, an ask's and a message's is the item's own `search` column, and a document's is its `document_search` vector, so a document's name and slug are in its text and its name and not in its vector.
A trigger on `issues`, `artifacts`, `document_search`, `comments`, `asks` and `messages` writes at most one queue row inside the person's transaction, and nothing else; a message with no issue, which no arm searches, writes none.
The worker's batch (`Store.DrainSearchItemsQueue`) takes the oldest queue rows, reads each item's current row from the live tables, and writes the row, or deletes it where no arm searches the item any more.
The one-time search items fill has left the server.
Production recorded it done on 2026-12-03.
Worker batches take one transaction-scoped advisory lock before reading.
An older read cannot overwrite a newer read from another process.
A search of the present reads the table through its bm25, GIN and btree indexes (`../api/search_bm25.go`), and reads around any of those indexes still being built; [the server README's Search section](../../../cmd/dispatch/README.md#search) says how it reads them and what it answers meanwhile.

**The search indexes are built after the migrations, not by one.**
The eleven indexes a search of the present reads on `search_items`, the nine `bm25` indexes, the GIN index `search_items_search` and the btree index `search_items_kind_written_at`, are a list in Go (`search_indexes.go`, `searchIndexes`), each with its `create index concurrently if not exists` statement, and `store.BuildSearchIndexes` builds them.
Built by the migration runner they held the boot:
at production's volume, 3.84 GB of text in 696,000 rows, through `store.Migrate` with its 1 GB `maintenance_work_mem` and no parallel maintenance worker, the ten builds of the `bm25` and GIN indexes took 18 min 22 s on a fast host (the `bm25` index over every kind 498.6 s, the documents' 350.0 s, the comments' 105.6 s, the GIN index 98.6 s, the issues' 36.5 s, the rest seconds), past the 10 minutes pulumi-kubernetes waits for the app Deployment's rollout.
And pg_textsearch 1.5.1 builds a `bm25` index serially under one LWLock it holds for the whole scan of the table (`src/access/build.c`), so Postgres holds every interrupt until the scan ends:
`pg_cancel_backend` and `pg_terminate_backend` stop it only once the scan is over, when the backend aborts and leaves the index `INVALID`.
A pod that stops or is killed in mid-build sends neither, and its backend finishes the build (below).

After the migrations, a boot that finds every index valid builds nothing.
Otherwise it reads `pg_total_relation_size('search_items')`.
At most 64 MiB (`searchIndexSyncLimit`, `cmd/dispatch/startup_search_indexes.go`), it builds them before it serves, logging `dispatch: built the search indexes before serving`:
the ten builds of the `bm25` and GIN indexes took 1.0 s on a test's table of 16 kB, and 6.3 s on a synthetic table of 63 MB at the limit.
Past it, it logs `dispatch: search_items is too large to build the search indexes before serving; building them in the background while this process serves`, serves at once, and builds them in a background task (`api.RunSearchIndexBuild`).
A read or a build that fails before serving leaves them to that task too, logged at ERROR, rather than stop the boot.

`store.BuildSearchIndexes` runs on one connection of the shared pool, which it closes rather than give back.
There it first tries a session-level advisory lock of its own, `store.SearchIndexLockKey` (`SRCHIDXB`), and builds nothing where another session holds it.
Then, one index at a time in the list's order, it skips an index the catalog reads valid, ready and live (`pg_index`), and builds any other through the migration runner's own concurrent build (`pgmigrate.Locking.ExecNonTransactional`).
The list's order is the order a search of the present gets the indexes back in, cheapest first: the btree index of each kind's newest items, the three name indexes, the asks', the messages', the issues', the comments' and the documents' text indexes, the GIN index, and last the `bm25` index over every kind's text.
No two builds run at once: each takes `SHARE UPDATE EXCLUSIVE`, which conflicts with itself.
Each build has the runner's build settings (`statement_timeout` and `transaction_timeout` at 0 among them, whatever a role or database default says), each lock wait bounded at 5 minutes, and an `INVALID` index of the same name dropped first with `DROP INDEX CONCURRENTLY`, the leftover of a build that failed.
It logs `dispatch: building a search index` and `dispatch: built a search index` with how long the build took, and frees the lock before it closes the connection.
A process that stops in mid-build leaves the build running, as a killed one does: when its context ends once the build's `CREATE INDEX CONCURRENTLY` is sent, as the shutdown ends it, the statement reads on with no `CancelRequest` sent (`pgmigrate.Locking.ExecNonTransactionalOutlivingCancel`), and its connection leaves the pool, so the shutdown waits for none of it (`buildOutlivingContext`); it logs `dispatch: the search index build runs on past this process's stop; its backend finishes the index and then frees the build's advisory lock` with the index and the backend's pid.
A stop before the statement is sent, in the settings or the drop of a leftover, ends the call as any failed build does, and nothing runs on.
An outlived build that answers an error while the process still runs reads its index's state on a connection of the pool and logs, with the error, `dispatch: the search index build that ran on past this process's stop failed, and the index is not valid; the next build builds it again` at ERROR, or, where the index is valid and the error came after the build, as a failed restore of the session's settings does, `dispatch: the search index build that ran on past this process's stop built the index, then ended with an error` at WARN (`logOutlivedBuildEnd`).
pgx sends a `CancelRequest` whenever a statement's read breaks, at a context's end or a closed connection alike (pgconn's `asyncClose`), and that would stop the build and leave its index `INVALID`, so nothing of the process breaks that read: the process's exit closes the socket.
Postgres learns of that close only when it reads from the client or writes to it, and a backend that finds its client gone ends `FATAL` before the build commits and leaves the index `INVALID`.
So the build's session sets `client_connection_check_interval` to 0 whatever a default says, which stops Postgres polling the socket, and `client_min_messages` to `error`, which stops every NOTICE and WARNING the build would send (the messages pg_textsearch and pgvector send, and what each can do, are listed beside `indexBuildSettings` in `internal/pgmigrate/lock.go`): the build's first write to its client is its answer, once the index is valid.
A build is still lost, its index left `INVALID` for the next try to drop and build again, where the server stops, restarts or fails over before the build ends, an operator cancels or terminates its backend, one of its lock waits outlasts the 5 minutes, or the build fails with an error of its own.
The lock is held on the builds' own connection, so it outlives the process: the backend finishes the index, then ends and frees the lock, and every other process's try finds it held until then.
The background task logs `dispatch: another session holds the search index build's advisory lock` at INFO for such a try, or the error of a try that failed at ERROR, waits a minute (`api.SearchIndexBuildRetry`), reads whether another process built every index meanwhile, and tries again.
Once the backend has ended, the next try finds that index built.
The task stops with the server, or once every index is valid, logging `dispatch: built the search indexes in the background; a search of the present now reads them`.
A boot on a small table that finds the lock held waits for it, polling, since there the holder is another process building the same small table.

The search index build's lock watch, which reads what a build waits for from 12 s into its statement, and a holder's diagnosis after a lock timeout borrow a second connection of the shared pool (`pgmigrate.Locking.WatchConn`), close it and release it, so the pool drops it and a build holds no connection outside `store.ConnectionsPerProcess` however long it waits (`TestALongSearchIndexBuildHoldsNoConnectionOutsideItsPool`).
A migration's own lock watch, given no such connection, still dials one of its own, outside every pool.
A watch that gets none within 5 seconds counts that reading as failed and tries again at its next, and the build goes on.
For a concurrent build or drop, `ExecNonTransactional` restores session settings under `diagnosisCleanupTimeout` (1 s), and Dispatch's `closeAndDrop` closes its connection under `pgmigrate.LockTimeout`.

A build holds `SHARE UPDATE EXCLUSIVE` on `search_items`, which no read or write waits on and which holds up an autovacuum, an `ANALYZE` and DDL of the table.

For a test, `DISPATCH_TEST_SEARCH_INDEX_BACKGROUND=1` has the boot read the table as past the limit and `DISPATCH_TEST_SEARCH_INDEX_RETRY` shortens the task's minute, both only under `DISPATCH_TEST_HOOKS=1`; the configuration reference describes both settings.
Open's template of `storetest` and the store package's own head template are built with the indexes, so every database a Go test clones from them holds them, and `dispatch-seed` builds them on its empty database before it seeds, unless `--no-migrate` leaves the schema and its indexes to its caller.
The local database script refuses a server with `pg_textsearch.compress_segments` on.

## Related-item records

The related-item check's keyword search reads items' search vectors.
Its meaning search also reads their rows in `embeddings`.
`api/related_statements.go` builds both from search's own statements.
Migration `0140_issue_embedding_spec` gives an issue's embedding its title and spec.
Triggers on `issues` and `artifact_versions` enqueue that text.

### Term statistics

Migration `0139_related_checks` creates each project's `search_term_stats` and `search_term_totals`.
The check uses its project's statistics to choose keywords.
A pass under the `search-term-stats` lease refreshes them.
When a check finds no totals row, `ensureSearchTermStats` starts a background refresh for that project.
Checks in one process share a refresh that still runs for the same project.
The check does not wait for it.

A refresh applies queued changes when a pass of this build last wrote the project's totals row.
Triggers on `asks`, `comments`, `issues`, `messages` and `document_search` queue changes to searchable text or vectors.
Each queued change keeps the item's previous vector in `search_term_queue`.
Migrations `20261101182508_search_term_queue` and `20261101182522_search_term_queue_triggers` define the queue and its triggers.

`searchTermStatsStep` applies and deletes exactly the project's queued rows that its snapshot sees.
It writes that snapshot beside the counts in `search_term_totals.snapshot`.
Migration `20261101182515_search_term_totals_snapshot` adds this field.
A later pass uses it to distinguish this build's work from another writer's.
With no visible queued row for the project, the step writes nothing.

`refreshSearchTermStats` counts every item again in these cases:

- The project has no totals row.

- No pass of this build counted the project.

- Another writer changed the totals row's `refreshed_at`.

Deleting a document marks it deleted and deletes no row of it, `document_search`'s included (`deleteArtifactAs` in `api/artifact_removal.go`), so no trigger queues a change for it.
At the end of the refresh pass, `searchTermQueueSweep` deletes queued rows that no project's step can apply.
The sweep uses one statement.

### Suggestions and retries

A `related_checks` row records an issue-create check, an ask check or a new decision-block check whose project is known.
Migration `0139_related_checks` defines these rows.
An issue-create or ask check also records each offered item in `write_suggestions`.
A new decision-block check writes no `write_suggestions` row.
A failed suggestion insert is only logged.

Migration `20261111212235_write_suggestions_other_project` admits three `write_suggestions.role` values:

- `related`.

- `decision`.

- `other_project`, for an answered question from another project.

The migration replaces the narrower constraint in one statement.
The column is never without a constraint, and the migration rewrites no row.
`persistSuggestions` writes only `related` and `other_project`.
The constraint keeps `decision` so earlier rows remain valid.

`retryRecord` retries a request's failed `related_checks` write once in the background when `relatedRecordRetryable` says a retry may work.
At most four retries run at once across `related_checks` and `near_copy_checks`.
Rows that cannot be written are logged.

## Lease pool

`LeasePoolSize` is 31 connections, one per caller that can hold a connection while another does.
These include the parent status fix (`parent-status-fix`), Legion facts (`legion-facts`) and merge window reconcile (`merge-window-reconcile`).
The merge window evaluator (`merge-window`) also reserves a connection.
Each of the three intakes reserves callers for its lease, hold statements and hold renewal.
The keyword fill reserves callers for its own work and hold renewal.

`reserveLeases` in `cmd/dispatch/startup_leases.go` reserves each caller by name before any loop starts.
It reserves every caller whether or not the configuration runs that loop.
`store.LeaseCallers.Complete` refuses to serve unless the reservations equal the pool size.
The refusal names the callers.

Reservation counting does not count goroutines or consumers.
A caller can start another goroutine on its reservation without changing the count.
Passing one reservation to a second consumer also leaves the count unchanged.
Each caller that can use a connection at the same time needs its own reservation.
