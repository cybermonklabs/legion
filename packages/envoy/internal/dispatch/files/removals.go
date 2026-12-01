package files

// RemovalsOwedChannel is the Postgres notification channel an owed removal of an object announces
// itself on at commit: the row trigger artifact_object_removals_owed_notify (migration
// 20261201174912_artifact_object_removals) notifies it for each insert of an
// artifact_object_removals row, and for each update of the row's owed_at or removed_at that
// leaves it owed (removed_at null), whichever build or command wrote it. It is the channel whose
// pglisten.Hub wake the server passes to the removal pass, so the pass runs after the commit of
// each delete that owes a removal. An update that names neither column, the record of a failed
// try (tried_at, last_error), announces nothing.
const RemovalsOwedChannel = "dispatch_object_removals_owed"
