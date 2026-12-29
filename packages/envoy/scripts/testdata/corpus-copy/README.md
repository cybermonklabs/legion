`versions.sql` supplies the split-export rows for `corpus-copy.test.sh`.
The test copies the version and form rows into separate gzip-compressed COPY files, then loads them through the script's `load_rows` function.

The first document has version 1 stored against version 2, version 2 stored against the missing version 4, and version 3 stored whole.
Versions 2, 3 and 4 have equal text, so the repair can use version 3 instead.
The form of version 3 also names version 4 but must stay unchanged because version 3 was copied whole.
A file version has no document text.

The test adds corrupt deltas in two documents to check that the read pass fails on the first unreadable version in document UUID and version-number order.
It also checks that a local night missing `artifact_version_forms` is refused.
