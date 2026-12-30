`versions.sql` supplies the split-export rows for `corpus-copy.test.sh`.
The test copies version and form rows into separate gzip-compressed COPY files, loads them through `load_rows`, and runs `restore_version_texts` separately.

The equal-text fixtures cover a base repointed past the newest copied whole version and a copied whole row whose later form describes a delta against an absent version.
The repair preserves schema versions and task-run maps, and whole Markdown takes precedence over a delta form.
A file version still reads no document text, and a form without a copied version is accepted and counted.

The chain fixtures accept exactly 15 increasing steps to a whole version and reject a missing middle base, a file base, a nonincreasing base and 16 steps.
A wrong digest in an unaffected document establishes that structural validation reconstructs no text there.
Wrong digests in documents selected by a copied whole-row delta form or a repaired base fail full reads in document UUID and version-number order without returning document text.
The test also refuses a local night missing `artifact_version_forms`.

The shell fixture uses `CORPUS_COPY_TEST_TEMPLATE` when set and requires that database to exist, reject connections and not be invalid (`datconnlimit <> -2`).
Without it, the service catalog must contain exactly one valid sealed template named `dispatch_shared_v1_<16 hex>_<12 hex>`; zero or multiple matches fail with a request to set `CORPUS_COPY_TEST_TEMPLATE`.
