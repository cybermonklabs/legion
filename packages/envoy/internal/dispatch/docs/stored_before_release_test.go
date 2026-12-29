package docs

// storedBeforeTheRelease puts the one source seed's cursor back at the start of every kind, as the
// migration leaves it on a database whose texts were stored before the release: a tick of this
// build's duty, which the fixture runs to index its texts, has seeded and finished it.
const storedBeforeTheRelease = `update refs_one_source_seed_cursor set after_id = null, done_at = null`
