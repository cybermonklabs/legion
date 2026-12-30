# testpg

`testpg.go` gives a Go test the URL of a database on the PostgreSQL server that `DISPATCH_TEST_DATABASE_URL` names.

## server-identity.sh

`server-identity.sh` says what a test can find on that server that the test did not make itself.
The incremental engine runs it for `--answers` (`answers.json` here; `tools/incremental/engine/README.md`), once before the first test and once after the last.
A kept result of a test that talked with the server holds only while the script prints the same.

Nothing that counts rests on it yet.
Legion's PostgreSQL tests rest on it in a run that counts only after Sami approves the spec.
Until then, a run with it is a measurement.

### What it prints

One line for each of these, as a number or a digest, never as text, because a role or a setting can hold something that belongs in no record:

- the server's version;
- when the server started and when it last read its settings, so that a restart or a reload shows, also where a setting was set and then set back;
- the settings that are not at their defaults;
- the roles, the members of each role, and the settings of roles and databases;
- the extensions that the server has, and its tablespaces;
- the list of databases, and a digest of a dump of each database that no test made.

It leaves out what is different each time and what no result may rest on: the server's clock, its counters (`pg_stat_*`), the next values of sequences and object numbers, and the databases that a test makes and drops again (`dispatch_test_run_*`, `dispatch_template_run_*`, `broker_test_*`, `dispatch_textsearch_boot_*`).

### The rights it needs

The role in `DISPATCH_TEST_DATABASE_URL` must be a superuser, or have all of these:

- `pg_read_all_settings`: without it, `pg_settings` shows fewer rows and gives no error;
- `pg_read_all_data`: `pg_dump` reads every table and sequence;
- `CONNECT` on every database that it lists;
- `CREATEDB`, where a template takes no connection: the script reads such a template through a copy.

A list that it can not read is no answer.
The script first checks the two roles, and stops with an error that names them where the role lacks one.
Where any query or dump fails, the script stops with an error and prints no digest for that list, since a digest of fewer rows can stay the same while the server changes.
The engine then keeps no test that rests on the server in that run.

### Its test

`server-identity_test.sh` runs the script on the server of `DISPATCH_TEST_DATABASE_URL` as three roles: the role of the URL, a role that may only log in, and a role with `pg_read_all_settings` and `pg_read_all_data`, which then meets a database that it may not connect to.
It makes these roles and the database, and drops them at its end.
It also checks that the made-up password of its roles is in nothing that the script printed.
Run it from `packages/envoy`:

```sh
bash internal/testpg/server-identity_test.sh
```

It needs a live server, `psql` and `pg_dump`, so no Bazel target and no CI job runs it.
