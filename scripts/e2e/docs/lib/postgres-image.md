# lib/postgres-image.sh

Source this helper with `root` set to the checkout root to set `postgres_image` to the digest-pinned `ci_pgvector_textsearch` image from `bazel/images/images.MODULE.bazel`.
The helper exits with an error if it cannot read exactly one pinned image from that row.

```bash
. "$root/scripts/e2e/lib/postgres-image.sh"
```

The image puts the PostgreSQL server and clients on `PATH` and accepts `POSTGRES_USER`, `POSTGRES_DB`, `POSTGRES_PASSWORD`, and server options through its entrypoint.
`//bazel/images:postgres_image_pins_test` checks literal image references across the repository against the row.
`//bazel/postgres:service_image_version_test` checks that the row's image runs the version of `//bazel/postgres:server`.
