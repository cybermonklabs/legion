package store

import "github.com/sjawhar/envoy/internal/pgmigrate"

// earlierTexts says which text the runner records as applied for an embedded file edited after it
// shipped (pgmigrate.RecordEarlierTexts): the version's first text, which its first replaces line
// names, where the file's statements are that text's. The pre-merge check holds every edit of a
// landed Dispatch migration to its statements (pgmigrate.StatementRule), so a file can differ from
// its first text in a statement only through an edit made before that rule. Those are the five
// versions below, each found by comparing the statements of every file with replaces lines against
// its first text, read from history by its checksum. Each records the earliest text of its chain
// whose statements are its own: three the text #7055 edited in comments alone, which
// legion-envoy-v40.30.0 holds, one the text a later edit changed in comments alone, and one its own
// text, which no edit since changed. A release before a comment edit names the first text, or the
// earlier one listed, and not the edit's, so it boots on a database this runner creates from empty.
var earlierTexts = pgmigrate.EarlierTexts{
	FirstText: true,
	Versions: map[int]string{
		20261201141645: "e89b84736ecab408e345955ecfea4a81eae6649357cabeda5c2833daadfef5f0", // project_rank_order: the text before its comment edit
		20261202072449: "a3b710217794bd1d0965a50e53c98b9bcf4267e2def490f4de87224aa951ac48", // search_text_versions_spec
		20261203165018: "9cd32f9ab126753aadae7ab10dc3938d17d174a1ed950ec4823321b1abd0b783", // question_map_revisions
		20261204090404: "d953bdba66854191a8ee8de55cbe92d81f61df8bf65303568bb70df6d895e28f", // message_send_request_key: its own
		20261205112557: "441328fb192353d64044d18eaf2f44de7d5dd05be22b290448e4a59c846667c3", // reference_excerpt_owed
	},
}
