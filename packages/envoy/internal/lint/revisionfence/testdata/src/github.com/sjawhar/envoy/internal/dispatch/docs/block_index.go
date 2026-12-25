package docs

import (
	"regexp"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// plantedFenceWrite is the plant: a revision written outside the fence.
func plantedFenceWrite() string {
	return `update document_block_versions set version = 1 where artifact_id = $1` // want `^revisionfence: internal/dispatch/docs/block_index\.go writes a revision into document_block_versions in func plantedFenceWrite, outside the fenced writer \(refs' RevisionFenceStatement, which BlockIndexing\.queueStand queues in internal/dispatch/refs/block_stand\.go only where its pass won the fence\): "update document_block_versions set version = 1 where artifact_id = \$1"\. A statement that only owes a document an index sets version to null or sets no version at all; one that asserts a revision is the fence's$`
}

// owe owes documents an index, and asserts no revision.
func owe(exec func(string, ...any)) {
	exec(`update document_block_versions set version = null, store_owed_at = now() where artifact_id = $1`)                                                   // allowed: a version set to null owes the document an index
	exec(`UPDATE document_block_versions SET windows_owed_at = NULL WHERE artifact_id = $1`)                                                                  // allowed: a set that names no version
	exec(`insert into document_block_versions (artifact_id, store_owed_at) values ($1, now()) on conflict (artifact_id) do update set store_owed_at = now()`) // allowed: neither the column list nor the conflict arm names version
	exec(`insert into document_block_versions (artifact_id) values ($1) on conflict do nothing`)                                                              // allowed: a conflict arm that does nothing
	exec(`insert into document_block_versions (artifact_id, store_owed_at) values ($1, now()) on conflict (artifact_id) do update set version = null`)        // allowed: a conflict arm that sets version to null
	exec(`select version from document_block_versions where artifact_id = $1`)                                                                                // allowed: a read
	exec(refs.RevisionFenceStatement, "a", 1)                                                                                                                 // allowed: the fence's statement, named by its package

	exec("update document_block_versions set windows_owed_at = now(), store_owed_at = $$, version = 1$$::timestamptz where artifact_id = $1") // allowed: a dollar string's look-alike
	exec("update document_block_versions set store_owed_at = E'it\\'s /*'::timestamptz where artifact_id = $1")                               // allowed: an escape string's quote and comment look-alike
}

// asserts writes revisions outside the fence, in each form the rule reads.
func asserts(exec func(string, ...any)) {
	exec(`insert into document_block_versions (artifact_id, version) values ($1, $2)`)                                                                          // want `^revisionfence: internal/dispatch/docs/block_index\.go writes a revision into document_block_versions in func asserts`
	exec(`insert into document_block_versions (artifact_id, store_version) values ($1, $2) on conflict (artifact_id) do update set version = excluded.version`) // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec(`insert into document_block_versions values ($1, $2, $2)`)                                                                                             // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec(`insert into document_block_versions as v (artifact_id, version) values ($1, $2)`)                                                                     // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec(`update document_block_versions set (version, store_version) = (null, null) where artifact_id = $1`)                                                   // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec(`insert into document_block_versions (artifact_id, version) values ($1, null) on conflict (artifact_id) do update set version = null`)                 // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec("UPDATE Document_Block_Versions\n\tSET Version = $2\n\tWHERE artifact_id = $1")                                                                        // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec("update document_block_versions set store_owed_at = null -- cleared\n\t, version = $2 where artifact_id = $1")                                         // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec(`insert into document_block_versions (artifact_id, store_owed_at values ($1, now())`)                                                                  // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec(`update document_block_versions where artifact_id = $1`)                                                                                               // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec(`update document_block_versions set store_owed_at where artifact_id = $1`)                                                                             // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec(`update document_block_versions set (store_owed_at, windows_owed_at = (now(), now()) where artifact_id = $1`)                                          // want `^revisionfence: .* in func asserts, outside the fenced writer`

	exec("update document_block_versions set store_owed_at = $$/*$$::timestamptz, version = $2 where artifact_id = $1")       // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec("update document_block_versions set store_owed_at = $t$ /* $t$::timestamptz, version = $2 where artifact_id = $1")   // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec("update document_block_versions set store_owed_at = E'it\\'s /*'::timestamptz, version = $2 where artifact_id = $1") // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec("update document_block_versions set /* bump */ version = $2 where artifact_id = $1")                                 // want `^revisionfence: .* in func asserts, outside the fenced writer`
	exec(`insert into document_block_versions (artifact_id, /* rev */ version) values ($1, $2)`)                              // want `^revisionfence: .* in func asserts, outside the fenced writer`
}

// assertRevision is a revision written outside the fence, declared outside any function.
const assertRevision = `update document_block_versions set version = $2 where artifact_id = $1` // want `^revisionfence: internal/dispatch/docs/block_index\.go writes a revision into document_block_versions in the package-level value assertRevision, outside the fenced writer`

// runsTheConstant runs it.
func runsTheConstant(exec func(string, ...any)) {
	exec(assertRevision) // want `^revisionfence: internal/dispatch/docs/block_index\.go writes a revision into document_block_versions in func runsTheConstant, outside the fenced writer`
}

// owedRowWritePattern returns the rule's own pattern, its words apart by \s+.
func owedRowWritePattern() *regexp.Regexp {
	return regexp.MustCompile(`(?is)(?:insert\s+into|update)\s+document_block_versions\b`) // allowed: the pattern folds to no write of a revision
}
