package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerPicksSearchCandidates picks the candidates of a keyword search, and counts its matches, in search_items,
// search_items_bm25_terms, search_items_unwritten and search_word_projects, so that it still reads them once they are
// closed to requests. The statements take the caller's projects and visibility as their filter and answer no text: only
// the kind, id, time and rank of each candidate, and counts. The search's page then reads each candidate again at its
// source row. The page itself still reads search_items for an issue that the search names by its key, for the words
// that a candidate of the meaning list must hold, and for an exact phrase.
const OwnerPicksSearchCandidates ownerrule.Rule = "pick a search's candidates in the projects that its caller reads"
