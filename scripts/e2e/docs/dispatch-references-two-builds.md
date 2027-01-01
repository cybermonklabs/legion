# dispatch-references-two-builds.sh

- `dispatch-references-two-builds.sh`

  Dispatch's references reads answer, byte for byte, what the merge base's build answers for every reader and every route form while both builds serve one PostgreSQL, driven over HTTP through two real `envoy-dispatch` binaries against one loopback PostgreSQL the caller names — the build of the commit `--base-commit` names (for a pull request, its merge base with `main`), taken with `git archive` into the run's own work directory, and the build of this checkout, the way a rolling release serves both at once:
  the base build migrates the empty database and seeds a public project and a private project (with private access rows written by SQL where no route writes them), issues with documents, blocks, typed pointers (listed and unlisted), removed blocks, comments and asks linking in both directions, some by the `message` address of a comment, and a lens on `PUB-2` that alice reserves for herself through `POST /api/v1/issues/{key}/lenses`;
  this build starts beside it and migrates forward;
  for six readers authenticated through `two_builds_identity` (signed-in author/owner, full and limited members on and off the private project's access list, and the shared agent bearer), both builds' status and raw response bytes are compared across `GET /api/v1/issues/{key}/references` (versions absent and `latest`), `GET /api/v2/issues/{key}/references` (`relation=links`, `linked_from`, `members`), `GET /api/v1/references` and `GET /api/v2/references` (`to=` and `from=` for every node kind, bare, with `kind=mentions`, and with `since=`/`after=`), and `GET /api/v1/artifacts/{id}/references` for every document, where a row of `GET /api/v2/issues/{key}/references` that names its `relation` in this build's answer alone is compared without that member;
  the first comparison fails as vacuous where `PUB-2`'s closure or `notes-md`'s references are empty, or where alice's `GET /api/v1/references?to=dispatch://PUB-2` holds no more edges than bob's (the lens she reserves gives her an edge he does not read);
  and the base build then writes each row of its mutation table (`link-added`, `link-removed`, `block-removed`, `block-restored`, `item-block`, `held`, `listed`, `deleted`) while this build serves, comparing both builds after each write.
  With `--sample FILE` it runs instead on a copy of a deployment's database (a restored production-size copy, for example), over the issues FILE names, one key a line, and neither empties the schema nor writes the fixture:
  it makes the project that holds the most sampled issues private and compares both builds for each sampled issue and each reader across the issue's v1 and v2 references reads and `GET /api/v1/references` and `GET /api/v2/references` to and from the issue.
  A read that answers 503 `REFERENCES_TIMEOUT` during the concurrent pass is not asked again under the same load; its item is kept aside and asked again at idle, one item and one build at a time, up to four more times before the answers are compared, and a build that still times out at idle fails the comparison.
  Each comparison runs in one Bun process, `dispatch-references-two-builds.ts`, which reads the manifest the script writes for it and takes the agent bearer from its environment.
  Its ports are 19095 (the base build), 19096 (this build) and 19097 (the fake Envoy), each refused when something already answers on it.
  Its database must already hold the `vector` extension, which only the cluster's master role can install.
  Through `legion-remote-test` with `--postgres-data-disk`, give it `--postgres-mem 10Gi`: at the runner's default of 3Gi there, PostgreSQL is killed for memory during the first comparison, and both builds then answer 500 at whatever forms they read at that moment, with `pgconn.ConnectError` in their logs.

`lib/two-builds.sh` is the harness of this proof and of `dispatch-historical-search-two-builds.sh`.
Running the proofs at once takes a database each: each resets its own `DATABASE_URL`'s public schema, so one database given to two of them leaves each build migrating a schema the other emptied.
Their ports differ, so nothing else collides.
