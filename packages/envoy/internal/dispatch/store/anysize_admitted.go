package store

import "github.com/sjawhar/envoy/internal/pgmigrate"

// AdmittedAnySize is Dispatch's list of texts that meet a rule of pgmigrate.AnySizeRefusal, by the
// sha256 of each text's tokens (pgmigrate.TokenChecksum, comments and spacing set aside) and the
// version it ships under, each with the reason its review read
// (store/README.md, "Migration guardrails"). A landed text (Landed), which predates these rules,
// the guard and CI's pgmigrate.CheckAdded admit as written: the guard follows no body of it, so
// each fact of a relation its statements other than data statements change is unknown for the
// rest of the run, and the runner measures that relation at each later statement as any other. A
// new entry comes with the pull request of DDL that depends on the data or on the server, which
// needs a do body, and lifts only that body's DDL (pgmigrate.BodyDDL): every other rule applies to
// its text. An edit of a listed text's statements changes its checksum, so it comes with its entry.
// TestEachAdmittedTextIsTheEmbeddedSetsOrTheRevertsText holds each entry to its text.
var AdmittedAnySize = pgmigrate.AdmittedTexts{
	{
		Version: 43, Checksum: "323cf9754a9302640fe6fbcc271b0978a0822241c40f62f21e1a6717e3e53a2b", Landed: true,
		Reason: "a temporary migrated_ask_replies, dropped at the commit, holds the replies whose ask_id the migration moves, so that both updates of comments read the same set; it changes comments' rows alone and builds no index",
	},
	{
		Version: 44, Checksum: "323cf9754a9302640fe6fbcc271b0978a0822241c40f62f21e1a6717e3e53a2b", Landed: true,
		Reason: "0043's text again for databases that ran 0043's first form: a temporary migrated_ask_replies, dropped at the commit; it changes comments' rows alone and builds no index",
	},
	{
		Version: 20261220063613, Checksum: "5dff9ed36a8fbed7846d9b7f17df87e1ee6317478292d27657b905be23eaa30c", Landed: true,
		Reason: "alter extension vector update to '0.8.7' needs a do body, since it runs only where the extension is installed below 0.8.7 and the server has an update path to it; it changes the extension's objects alone, which hold no table's rows, and builds no index",
	},
	{
		Version: 20261221081300, Checksum: "094e817b68ecace4662f671ffa50e998f26dade0385e6fb0d84ef4cf5dcb8aab", Landed: true,
		Reason: "a check constraint not valid on text_trees whose bound the do body reads from the rows of text_trees and text_tree_builds, through execute format of that integer; it changes text_trees alone, and a check constraint builds no index",
	},
	{
		Version: 20261221081302, Checksum: "2d61be75278ae8502611c21caa2565e66f23af8f1df45694666d0e25c847a835", Landed: true,
		Reason: "the attach of text_trees_legacy to the new partitioned text_trees, whose bound the do body reads from text_trees_legacy's validated check constraint, through execute format of that integer; it changes text_trees and text_trees_legacy, and the attach finds the legacy table's primary key and its index on version, so PostgreSQL attaches them and builds no index",
	},
	{
		Checksum: "ea03e7b7254057a2aff44d1948578b4ed6999b87bcf71f6cfd17892cae190d98", Landed: true,
		Reason: "the forward migration of the partitioning's revert, the three text_trees down files in the order store/README.md gives as one text, under any version, since it ships under a version of its own: do bodies that read the catalog to tell which state text_trees is in, detach and drop the partitioned parent and give text_trees_legacy back its name, or recreate an empty text_trees, and move the check constraint through execute format of its own definition; they change text_trees and text_trees_legacy, and build an index only on the empty text_trees they create",
	},
}

// admittedTexts is the store's list of landed texts its guard admits as written: admitted, or
// AdmittedAnySize where it is nil.
func (s *Store) admittedTexts() pgmigrate.AdmittedTexts {
	if s.admitted == nil {
		return AdmittedAnySize
	}
	return s.admitted
}
