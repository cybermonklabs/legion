//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/me/github-account":                            "the caller's own GitHub account, no project's row",
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": "the GitHub App's installation on a repository, no project's row",
})

var _ = apitest.AddRows(sendsARow, "sendsARow", map[string]bool{
	"DELETE /api/v2/me/github-account":                                                                       false,
	"DELETE /api/v2/me/github-account: a linked account":                                                     false,
	"GET /api/v2/me/github-account":                                                                          false,
	"GET /api/v2/repositories/{owner}/{repo}/app-installation":                                               false,
	"GET /api/v2/repositories/{owner}/{repo}/snippet: a private repository, as the member GitHub grants it":  false,
	"GET /api/v2/repositories/{owner}/{repo}/snippet: a private repository, as the member GitHub refuses it": false,
	"GET /api/v2/repositories/{owner}/{repo}/snippet: a project's default repository":                        false,
	"GET /api/v2/repositories/{owner}/{repo}/snippet: a repository no project names":                         false,
	"GET /api/v2/snippets: a project's default repository":                                                   false,
	"GET /api/v2/snippets: a repository no project names":                                                    false,
})
