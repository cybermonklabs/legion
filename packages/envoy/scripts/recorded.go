// Package scripts holds the recorded webhook bodies for the programs that send deliveries.
package scripts

import "embed"

// RecordedGitHub holds GitHub's own example of each delivery, as fixtures/github/recorded/<event>-<action>.json,
// or <event>.json for an event with no action.
//
//go:embed fixtures/github/recorded/check_run-*.json fixtures/github/recorded/check_suite-*.json
//go:embed fixtures/github/recorded/issue_comment-*.json fixtures/github/recorded/issues-*.json
//go:embed fixtures/github/recorded/merge_group-*.json fixtures/github/recorded/pull_request*.json
//go:embed fixtures/github/recorded/push.json fixtures/github/recorded/workflow_*.json
var RecordedGitHub embed.FS
