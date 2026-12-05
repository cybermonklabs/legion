// Package searchterms holds the cadence of the related-item check's term statistics, which the
// server that keeps them (api.RunSearchTermStatsRefresh) and the replay that reads them as they
// stood (askreplay) share, so neither keeps a copy. It imports nothing of the server.
package searchterms

import "time"

// StatsInterval is how often api.RunSearchTermStatsRefresh brings every project's term statistics
// up to date: it applies the items 20261101182522's triggers queued since the last pass, and counts
// every item of a project again only where no pass of this build has counted it. A lexeme written
// since the last pass is probed live (api's relatedProbeLimit), so a stale table costs probes, not
// results. The pass runs under a lease that serves one pass a period of this length, each period
// starting at a multiple of it since the Unix epoch (duty's periodBoundary).
const StatsInterval = 10 * time.Minute
