# dispatch-search-two-builds.sh

- `dispatch-search-two-builds.sh`

  a search carrying one of the five narrowing members reaches an older build of Dispatch as 404 no route rather than as unnarrowed rows, driven over HTTP through two real `envoy-dispatch` binaries against one loopback PostgreSQL the caller names — the build of the commit `--base-commit` names, which for this proof is `legion-envoy-v29.47.1`, the release before those members, and the build of this checkout, both serving at once with the dev embedder so meaning search runs:
  for `number_project`, `status`, `author`, `updated_since` and `keywords_only` in turn, `GET /api/v1/search` carrying the member answers the base build's own unnarrowed answer, which is the hazard this proof records;
  `GET /api/v1/search/results` carrying it answers 404 `NOT_FOUND` there;
  this build answers that path narrowed, and answers `GET /api/v1/search` carrying the member the same way, so a page an earlier release served is still answered correctly.
  `keywords_only` is read by the rows it leaves: the keyword leg matches an item holding any word of a query that writes no operator, so it finds the issues holding both words of `quasar drift` and one of them, each with its spec, and not the issue holding the word only inside the tag `<quasar>`, which Postgres reads as a `tag` token it indexes nothing for and the search table adds no words for, and which only the meaning leg reaches.
  Deleting `GET /api/v1/search/results`'s route file (`route_api_v1_search_results+get.go`) leaves neither build serving the path, which is the negative control;
  `keywords_only` has its own, since that one stops the run first: with this build reading the member as false, the run fails at `keywords_only` case 3 with the tag issue in this build's answer
