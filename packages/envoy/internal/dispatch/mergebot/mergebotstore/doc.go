// Package mergebotstore implements the merge bot's Postgres Store (mergebot.Store).
// It stores groups, accepted judgements, outcome-step claims, pull-request head
// outcomes, failed-run causes and queue reads with their grouped entries. It also
// reads tested bases from the window's recorded merge groups.
// Group ranks retain own and effective board facts, including cross-project lending.
// Rows without those facts remain readable without reconstructing a past rank from current issues.
package mergebotstore
