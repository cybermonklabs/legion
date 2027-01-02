//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v1/access/person":                      "a person's member kind, no project's row, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read",
	"GET /api/v2/access/person":                      "a person's member kind, no project's row, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read",
	"GET /api/v2/access/projects/{key}/repositories": "a listed reader's alone: every person, the control viewer among them, is refused 403 PROJECT_REPOSITORY_READER_REQUIRED before anything is read",
	"GET /api/v2/members":                            "an administrator's alone: every other person, the control viewer among them, is refused 403 ADMIN_REQUIRED before anything is read, and a member is a person, no project's row",
	"GET /api/v2/projects/{key}/exclusion-roster":    "read by the one service DISPATCH_EXCLUSION_ROSTER_READERS names for the project: the control viewer is refused 403 SERVICE_CALLER_REQUIRED; TestProjectExclusionRosterAdmitsOnlyTheProjectReader reads it as that service while the project is private",
	"GET /api/v1/projects/{key}/membership":          "the secrets broker's answer, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read; TestTheAccessAnswersAdmitOnlyTheAccessAccounts holds it",
	"GET /api/v2/projects/{key}/membership":          "the secrets broker's answer, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read; TestTheAccessAnswersAdmitOnlyTheAccessAccounts holds it",
	"GET /api/v2/projects/{key}/privacy-state":       "the control viewer is not a listed store; TestThePrivacyStateAnswersOnlyListedStores uses a listed store as the control",
})

var _ = apitest.AddRows(sendsARow, "sendsARow", map[string]bool{
	"GET /api/v2/access/projects/{key}/repositories":     true,
	"GET /api/v2/access/person":                          false,
	"GET /api/v2/members":                                false,
	"GET /api/v2/projects":                               false,
	"GET /api/v2/projects: with their default assignees": false,
	"POST /api/v2/projects":                              false,
	"PUT /api/v2/members/{email}":                        false,
})
