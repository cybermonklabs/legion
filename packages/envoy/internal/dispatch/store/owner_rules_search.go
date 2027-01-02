package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerPicksSearchCandidates picks the candidates of a keyword search, and counts its matches, in search_items,
// search_items_bm25_terms, search_items_unwritten and search_word_projects, which no request may read. The statements
// take the caller's projects and visibility as their filter and answer no text: only the kind, id, time and rank of
// each candidate, and counts. The search's page then reads each candidate again at its source row.
const OwnerPicksSearchCandidates ownerrule.Rule = "pick a search's candidates in the projects that its caller reads"
