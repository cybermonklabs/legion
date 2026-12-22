package store

import "github.com/sjawhar/envoy/internal/pgmigrate"

// AdmittedAnySize is Dispatch's list of landed texts that meet a rule of pgmigrate.AnySizeRefusal
// and that the guard and CI's pgmigrate.CheckAdded admit as written, each read for the spec and
// none building an index on a large table (store/README.md, "Migration guardrails"): 0043's and
// 0044's temporary migrated_ask_replies, the do bodies of 20261220063613 (alter extension …
// update), 20261221081300 (a check constraint through execute format) and 20261221081302 (an
// attach through execute format), and the forward migration of the revert of 20261221081302, the
// three text_trees down files in a rollback's order as one text, by its checksum under whatever
// version it ships. An edit of one of those texts changes its checksum, so it comes with its entry.
var AdmittedAnySize = pgmigrate.AdmittedTexts{
	"23f3bc5bf3da80be3d7c1ab791ae837bbdc8f83cc69161d9e7e72988cabd5e97": 43,
	"c8902069fcadf71eed8491618f6665ee5f3f2b08d0870a52a19f30b86a64cf67": 44,
	"3119c4011f5ff1ffdf4cbf8eb16e22ac5b920e301f81c0d4bb1ecc90a5ec7165": 20261220063613,
	"5556645387051469f6e7b59ba7133920343fcbb8d7463723bdb4f778c5e7f88f": 20261221081300,
	"afebbab2ce0fdb24d0f6b9d49ddd98e166330ef558b8c8032402d7ee7d755968": 20261221081302,
	"2761cdafe888ae06b65dfcb813b65dcde3dc6d3e0dfe43729a58a0d9b4f7e956": 0,
}
