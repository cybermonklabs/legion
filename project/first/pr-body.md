`GET /api/v2/projects/{key}` reads one project and adds its sources, its labels and its Legion daemon with `include`. `PUT` and `DELETE /api/v2/projects/{key}/sources/{owner}/{repo}` write what the project reads from one repository, its architecture and its spec together. All three are Huma operations at new addresses. The old routes stay.

**Who reads what.** A restricted member gets the key and the parts that they ask for, and `left_out` names the other fields. `default_assignee` needs the person scope, since it names a person. A project that the caller may not see answers as a missing one. The source writes keep the rule of their old routes: the settings scope, or the project's proven controller.

**A source names both parts.** `architecture` and `spec` are both required, and each is a branch or `null`. Both change in one transaction, after GitHub has confirmed each branch that is new. The same two branches again write no row, record no event and start no import (`TestASourceSetAgainWritesAndImportsNothing`). A new architecture branch queues an import. A new spec branch queues none, since Dispatch has no import of a spec.

**One repair of the shared routing kit.** A pointer to an object with the tag `ornull` refused `null`. The obvious repair, a schema copy that allows `null`, makes Huma skip the check of required members inside the object. So the kit also runs Huma's own check on those members. The regression test fails without the repair, and it fails with the schema copy alone.

**What differs from the older routes:**

- `GET /api/v2/projects/bad-key` answers `404 PROJECT_NOT_FOUND`. `GET /projects/{key}/legion/daemon` answers `400 INVALID_PROJECT` for it.
- `GET /api/v2/projects/CORE?unknown=1` answers `400 QUERY_KEY_UNKNOWN`. `legion/daemon` passes the key over.
- `PUT` of a source that leaves a part out answers `400 INVALID_INPUT`, and one with two `null` answers `400 SOURCE_INPUT`.
- `DELETE` of a source takes its writer from the body's `actor` or from `?session=`. One that differs from the session that the credential proves answers `403 ACTOR_SESSION_MISMATCH`.
- `DELETE` of a source sends no `Cache-Control`. The old `DELETE` of an architecture source sends `private, no-cache`.

**Merges after #22047.** The branch holds its head `bf7fe22f6826`. It also holds the shared commit `74c6099bfe45`, which asks a route that Huma reads for `as_of` at the mounted server.

**Checked so far.** On the join at `10ae91c0e753`: the server builds, the document generates, and every package of `internal/dispatch/platform` passes. The API tests, the route walks and the Bazel targets on the final head are still to run, so this is not ready to merge.
