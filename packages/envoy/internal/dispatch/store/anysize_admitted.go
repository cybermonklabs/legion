package store

import "github.com/sjawhar/envoy/internal/pgmigrate"

// AdmittedAnySize is Dispatch's list of landed texts that meet a rule of pgmigrate.AnySizeRefusal
// and that the guard and CI's pgmigrate.CheckAdded admit as written, by the sha256 of each text and
// the version it ships under, each read for the spec and none building an index on a large table
// (store/README.md, "Migration guardrails"). The guard follows no body of an admitted text, so each
// fact of a relation its statements other than data statements change is unknown for the rest of
// the run, and the runner measures that relation at each later statement as any other. A text that
// is not here meets the rules, so an entry changes only with them; an edit of a listed text changes
// its checksum, so it comes with its entry. TestEachAdmittedTextIsTheEmbeddedSetsOrTheRevertsText
// holds each entry to its text.
var AdmittedAnySize = pgmigrate.AdmittedTexts{
	// A temporary migrated_ask_replies, which lives as long as the migration's transaction.
	"23f3bc5bf3da80be3d7c1ab791ae837bbdc8f83cc69161d9e7e72988cabd5e97": 43,
	"c8902069fcadf71eed8491618f6665ee5f3f2b08d0870a52a19f30b86a64cf67": 44,
	// A do body's alter extension vector update.
	"3119c4011f5ff1ffdf4cbf8eb16e22ac5b920e301f81c0d4bb1ecc90a5ec7165": 20261220063613,
	// A do body's check constraint on text_trees through execute format.
	"5556645387051469f6e7b59ba7133920343fcbb8d7463723bdb4f778c5e7f88f": 20261221081300,
	// A do body's attach of text_trees_legacy to text_trees through execute format.
	"afebbab2ce0fdb24d0f6b9d49ddd98e166330ef558b8c8032402d7ee7d755968": 20261221081302,
	// The forward migration of the partitioning's revert: the three text_trees down files in the
	// order store/README.md gives, as one text, under any version, since it ships under a version
	// of its own when it ships.
	"2761cdafe888ae06b65dfcb813b65dcde3dc6d3e0dfe43729a58a0d9b4f7e956": 0,
}
