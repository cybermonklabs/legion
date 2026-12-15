// Package mergebotstore implements the merge bot's Postgres Store (mergebot.Store).
// It stores groups, accepted judgements, outcome-step claims, pull-request head
// outcomes, failed-run causes and queue reads with their grouped entries. It also
// reads tested bases from the window's recorded merge groups, and a pull request's
// stored merge from pull_request_heads.
package mergebotstore
