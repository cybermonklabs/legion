package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
)

type mixSuccessor struct {
	When   string
	To     string
	Query  string
	Holes  map[string]string
	Fields map[string]string
	InBody []string
	Body   mixNewBody
	Pages  int
	Find   string
	None   string
}

type mixNewBody func(old map[string]any, drawn func(hole string) string) map[string]any

const (
	mixListPage   = 200
	mixIssueParts = "include=blocks,comment_count,open_asks,children,progress,design_gates,reach,plan_needs"
)

var mixAddresses = map[string][]mixSuccessor{
	"DELETE /api/v1/artifacts/{id}":                          {{To: "DELETE /api/v2/artifacts/{id}"}},
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}": {{To: "DELETE /api/v2/artifacts/{id}/subscribers/{session_id}"}},
	"DELETE /api/v1/asks/{id}/followers/{session_id}":        {{To: "DELETE /api/v2/asks/{id}/followers/{session_id}"}},
	"DELETE /api/v1/comments/{id}":                           {{To: "DELETE /api/v2/comments/{id}"}},
	"DELETE /api/v1/comments/{id}/followers/{session_id}":    {{To: "DELETE /api/v2/comments/{id}/followers/{session_id}"}},
	"DELETE /api/v1/issues/{key}/claim":                      {{To: "DELETE /api/v2/issues/{key}/claim"}},
	"DELETE /api/v1/issues/{key}/subscribers/{session_id}":   {{To: "DELETE /api/v2/issues/{key}/subscribers/{session_id}"}},
	"DELETE /api/v1/messages/{id}":                           {{To: "DELETE /api/v2/messages/{id}"}},
	"GET /api/v1":                                            {{To: "GET /api/v2"}},
	"GET /api/v1/access/person":                              {{To: "GET /api/v2/access/person"}},
	"GET /api/v1/agents":                                     {{To: "GET /api/v2/agents", Pages: mixListPage}},
	"GET /api/v1/agents/known":                               {{To: "GET /api/v2/known-sessions"}},
	"GET /api/v1/agents/pods":                                {{To: "GET /api/v2/agents/pods"}},
	"GET /api/v1/agents/states":                              {{To: "GET /api/v2/agents/states"}},
	"GET /api/v1/agents/{session_id}/answers":                {{To: "GET /api/v2/agents/{session_id}/answers", Fields: map[string]string{"since": "from"}, Pages: mixListPage}},
	"GET /api/v1/agents/{session_id}/artifacts":              {{To: "GET /api/v2/agents/{session_id}/artifacts", Pages: mixListPage}},
	"GET /api/v1/agents/{session_id}/messages":               {{To: "GET /api/v2/agents/{session_id}/messages", Pages: mixListPage}},
	"GET /api/v1/agents/{session_id}/stream/history":         {{To: "GET /api/v2/agents/{session_id}/stream/history"}},
	"GET /api/v1/artifacts/{id}":                             {{To: "GET /api/v2/artifacts/{id}"}},
	"GET /api/v1/artifacts/{id}/asks":                        {{To: "GET /api/v2/artifacts/{id}/asks", Pages: mixListPage}},
	"GET /api/v1/artifacts/{id}/blocks":                      {{To: "GET /api/v2/artifacts/{id}", Query: "include=blocks"}},
	"GET /api/v1/artifacts/{id}/blocks/{block_id}":           {{To: "GET /api/v2/artifacts/{id}/blocks/{block_id}"}},
	"GET /api/v1/artifacts/{id}/changes":                     {{To: "GET /api/v2/artifacts/{id}/changes", Fields: map[string]string{"from": "version_from", "to": "version_to"}}},
	"GET /api/v1/artifacts/{id}/comments":                    {{To: "GET /api/v2/artifacts/{id}/comments", Pages: mixListPage}},
	"GET /api/v1/artifacts/{id}/events":                      {{To: "GET /api/v2/artifacts/{id}/events", Fields: map[string]string{"order": "sort"}}},
	"GET /api/v1/artifacts/{id}/reviews":                     {{To: "GET /api/v2/artifacts/{id}/reviews", Pages: mixListPage}},
	"GET /api/v1/artifacts/{id}/spec-form":                   {{To: "GET /api/v2/artifacts/{id}/spec-form"}},
	"GET /api/v1/artifacts/{id}/subscribers":                 {{To: "GET /api/v2/artifacts/{id}/subscribers", Pages: mixListPage}},
	"GET /api/v1/artifacts/{id}/text":                        {{To: "GET /api/v2/artifacts/{id}", Query: "include=text", Fields: map[string]string{"blocks=true": "include=blocks"}}},
	"GET /api/v1/artifacts/{id}/versions/{number}":           {{To: "GET /api/v2/artifacts/{id}/versions/{number}", Fields: map[string]string{"blocks=true": "include=blocks"}}},
	"GET /api/v1/asks/open":                                  {{To: "GET /api/v2/asks", Query: "state=open", Pages: mixListPage}},
	"GET /api/v1/asks/{id}":                                  {{To: "GET /api/v2/asks/{id}", Query: "include=thread"}},
	"GET /api/v1/asks/{id}/rewrites/stream":                  {{To: "GET /api/v2/asks/{id}/rewrites/stream"}},
	"GET /api/v1/block-links":                                {{To: "GET /api/v2/block-links", Pages: mixListPage}},
	"GET /api/v1/broadcasts":                                 {{To: "GET /api/v2/broadcasts"}},
	"GET /api/v1/ci-reconcile/passes":                        {{To: "GET /api/v2/ci-reconcile-passes"}},
	"GET /api/v1/ci-verification":                            {{To: "GET /api/v2/ci-verification"}},
	"GET /api/v1/comments/{id}":                              {{To: "GET /api/v2/comments/{id}"}},
	"GET /api/v1/comments/{id}/followers":                    {{To: "GET /api/v2/comments/{id}/followers"}},
	"GET /api/v1/comments/{id}/history":                      {{To: "GET /api/v2/comments/{id}/corrections"}},
	"GET /api/v1/credential-requests":                        {{To: "GET /api/v2/credential-requests", Fields: map[string]string{"approver": ""}, Pages: mixListPage}},
	"GET /api/v1/credentials/capabilities":                   {{To: "GET /api/v2/settings/credential-broker"}},
	"GET /api/v1/dashboard/builds":                           {{To: "GET /api/v2/dashboard-builds", Pages: mixListPage}},
	"GET /api/v1/deploys":                                    {{To: "GET /api/v2/deploys", Pages: mixListPage}},
	"GET /api/v1/events/log":                                 {{To: "GET /api/v2/events"}},
	"GET /api/v1/github/app-installation/{owner}/{repo}":     {{To: "GET /api/v2/repositories/{owner}/{repo}/app-installation"}},
	"GET /api/v1/handoffs/{id}":                              {{To: "GET /api/v2/handoffs/{id}"}},
	"GET /api/v1/inbox":                                      {{To: "GET /api/v2/asks", Query: "state=open", Fields: map[string]string{"assignee": "waiting_on"}, Pages: mixListPage}},
	"GET /api/v1/issues":                                     {{To: "GET /api/v2/issues", Fields: map[string]string{"closed_before": "closed_to", "closed_since": "closed_from", "updated_since": "updated_from"}, Pages: mixListPage}},
	"GET /api/v1/issues/resolve":                             {{To: "GET /api/v2/issues"}},
	"GET /api/v1/issues/{key}": {
		{When: "referenced_by_count=none", To: "GET /api/v2/issues/{key}", Query: mixIssueParts, Fields: map[string]string{"artifacts": "", "referenced_by_count": "", "versions": ""}},
		{To: "GET /api/v2/issues/{key}", Query: mixIssueParts + ",referenced_by_count", Fields: map[string]string{"artifacts": "", "referenced_by_count": "", "versions": ""}},
	},
	"GET /api/v1/issues/{key}/artifacts":                          {{To: "GET /api/v2/issues/{key}/artifacts", Fields: map[string]string{"versions": ""}, Pages: mixListPage}},
	"GET /api/v1/issues/{key}/artifacts/{slug}":                   {{To: "GET /api/v2/issues/{key}/artifacts", Query: "slug={slug}"}},
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":            {{To: "GET /api/v2/issues/{key}/artifacts", Query: "slug={slug}&include=blocks"}},
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":              {{To: "GET /api/v2/issues/{key}/artifacts", Query: "slug={slug}&include=text", Fields: map[string]string{"blocks=true": "include=blocks"}}},
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}": {{To: "GET /api/v2/artifacts/{id}/versions/{number}", Fields: map[string]string{"blocks=true": "include=blocks"}, Find: "GET /api/v2/issues/{key}/artifacts?slug={slug}"}},
	"GET /api/v1/issues/{key}/asks":                               {{To: "GET /api/v2/issues/{key}/asks", Pages: mixListPage}},
	"GET /api/v1/issues/{key}/attestations":                       {{To: "GET /api/v2/issues/{key}/attestations"}},
	"GET /api/v1/issues/{key}/collaborators":                      {{To: "GET /api/v2/issues/{key}/collaborators", Pages: mixListPage}},
	"GET /api/v1/issues/{key}/comments": {
		{When: "order=activity", To: "GET /api/v2/issues/{key}/comment-threads", Fields: map[string]string{"order": ""}},
		{To: "GET /api/v2/issues/{key}/comments", Pages: mixListPage},
	},
	"GET /api/v1/issues/{key}/coverage":                {{To: "GET /api/v2/issues/{key}/coverage"}},
	"GET /api/v1/issues/{key}/decisions":               {{To: "GET /api/v2/issues/{key}/decisions", Query: "include=entries,open_questions", Pages: mixListPage}},
	"GET /api/v1/issues/{key}/events":                  {{To: "GET /api/v2/issues/{key}/events", Fields: map[string]string{"order": "sort"}}},
	"GET /api/v1/issues/{key}/handoffs":                {{To: "GET /api/v2/issues/{key}/handoffs", Pages: mixListPage}},
	"GET /api/v1/issues/{key}/handoffs/bodies":         {{To: "GET /api/v2/issues/{key}/handoffs/bodies"}},
	"GET /api/v1/issues/{key}/handoffs/{phase}/latest": {{To: "GET /api/v2/issues/{key}/handoffs", Query: "phase={phase}&sort=-version&limit=1&include=body"}},
	"GET /api/v1/issues/{key}/legion":                  {{To: "GET /api/v2/issues/{key}", Query: "include=legion"}},
	"GET /api/v1/issues/{key}/map":                     {{To: "GET /api/v2/issues/{key}/map"}},
	"GET /api/v1/issues/{key}/messages":                {{To: "GET /api/v2/issues/{key}/messages", Pages: mixListPage}},
	"GET /api/v1/issues/{key}/messages/{id}":           {{To: "GET /api/v2/messages/{id}"}},
	"GET /api/v1/issues/{key}/references": {
		{When: "counts=only", To: "GET /api/v2/issues/{key}/references", Query: "relation=links,linked_from&limit=1", Fields: map[string]string{"counts": "", "versions": ""}},
		{When: "direction=out", To: "GET /api/v2/issues/{key}/references", Query: "relation=links", Fields: map[string]string{"direction": "", "versions": ""}},
		{When: "direction=in", To: "GET /api/v2/issues/{key}/references", Query: "relation=linked_from", Fields: map[string]string{"direction": "", "versions": ""}},
		{To: "GET /api/v2/issues/{key}/references", Query: "relation=members,links,linked_from", Fields: map[string]string{"versions": ""}, Pages: mixListPage},
	},
	"GET /api/v1/issues/{key}/results":                                             {{To: "GET /api/v2/issues/{key}/checks", Pages: mixListPage}},
	"GET /api/v1/issues/{key}/role-holders":                                        {{To: "GET /api/v2/issues/{key}/role-holder-set"}},
	"GET /api/v1/issues/{key}/steps":                                               {{To: "GET /api/v2/issues/{key}/step-tasks", Pages: mixListPage}},
	"GET /api/v1/issues/{key}/subscribers":                                         {{To: "GET /api/v2/issues/{key}/subscribers", Pages: mixListPage}},
	"GET /api/v1/issues/{key}/summary":                                             {{To: "GET /api/v2/issues/{key}", Query: "exclude=artifacts"}},
	"GET /api/v1/lenses":                                                           {{To: "GET /api/v2/lenses"}},
	"GET /api/v1/limits":                                                           {{To: "GET /api/v2/limit-set"}},
	"GET /api/v1/me/agents/state":                                                  {{To: "GET /api/v2/me/marks", Query: "kind=agent", Pages: mixListPage}},
	"GET /api/v1/me/answers":                                                       {{To: "GET /api/v2/me/answers", Fields: map[string]string{"since": "from", "until": "to"}}},
	"GET /api/v1/me/asks/by-session":                                               {{To: "GET /api/v2/me/asks/by-session"}},
	"GET /api/v1/me/asks/waiting-count":                                            {{To: "GET /api/v2/me/asks/waiting-count"}},
	"GET /api/v1/me/documents/{id}/read":                                           {{To: "GET /api/v2/me/marks/{kind}/{id}", Holes: map[string]string{"{kind}": "document"}}},
	"GET /api/v1/me/github-account":                                                {{To: "GET /api/v2/me/github-account"}},
	"GET /api/v1/me/replies":                                                       {{To: "GET /api/v2/me/threads"}},
	"GET /api/v1/me/state":                                                         {{To: "GET /api/v2/me/marks", Query: "kind=issue", Pages: mixListPage}},
	"GET /api/v1/members":                                                          {{To: "GET /api/v2/members"}},
	"GET /api/v1/merge-window/repos/{owner}/{name}/tail":                           {{To: "GET /api/v2/merge-window/tail", Query: "repo={owner}/{name}"}},
	"GET /api/v1/messages/{id}":                                                    {{To: "GET /api/v2/messages/{id}"}},
	"GET /api/v1/messages/{id}/history":                                            {{To: "GET /api/v2/messages/{id}/corrections"}},
	"GET /api/v1/near-copy-checks":                                                 {{To: "GET /api/v2/projects/{key}/near-copy-checks", Holes: map[string]string{"{key}": "{project}"}, Fields: map[string]string{"project": ""}}},
	"GET /api/v1/people":                                                           {{To: "GET /api/v2/people"}},
	"GET /api/v1/people/{login}/nodes":                                             {{To: "GET /api/v2/nodes", Query: "person={login}"}},
	"GET /api/v1/priorities":                                                       {{To: "GET /api/v2/priorities", Fields: map[string]string{"summary=true": "limit=0"}, Pages: mixListPage}},
	"GET /api/v1/priorities/{id}/history":                                          {{To: "GET /api/v2/priorities/{id}/acts", Pages: mixListPage}},
	"GET /api/v1/projects":                                                         {{To: "GET /api/v2/projects", Pages: mixListPage}},
	"GET /api/v1/projects/{key}/access":                                            {{To: "GET /api/v2/projects/{key}/access"}},
	"GET /api/v1/projects/{key}/architecture":                                      {{To: "GET /api/v2/projects/{key}/architecture"}},
	"GET /api/v1/projects/{key}/architecture-sources":                              {{To: "GET /api/v2/projects/{key}/architecture-sources", Pages: mixListPage}},
	"GET /api/v1/projects/{key}/artifacts":                                         {{To: "GET /api/v2/projects/{key}/artifacts", Fields: map[string]string{"unlinked=true": "issue=none"}, Pages: mixListPage}},
	"GET /api/v1/projects/{key}/artifacts/{slug}":                                  {{To: "GET /api/v2/projects/{key}/artifacts", Query: "issue=none&slug={slug}"}},
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks":                           {{To: "GET /api/v2/projects/{key}/artifacts", Query: "issue=none&slug={slug}&include=blocks"}},
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary":                          {{To: "GET /api/v2/projects/{key}/artifacts", Query: "issue=none&slug={slug}"}},
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":                             {{To: "GET /api/v2/projects/{key}/artifacts", Query: "issue=none&slug={slug}&include=text", Fields: map[string]string{"blocks=true": "include=blocks"}}},
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}":                {{To: "GET /api/v2/artifacts/{id}/versions/{number}", Fields: map[string]string{"blocks=true": "include=blocks"}, Find: "GET /api/v2/projects/{key}/artifacts?issue=none&slug={slug}"}},
	"GET /api/v1/projects/{key}/asks/waiting-count":                                {{To: "GET /api/v2/projects/{key}/asks/waiting-count"}},
	"GET /api/v1/projects/{key}/controller":                                        {{To: "GET /api/v2/projects/{key}/controller"}},
	"GET /api/v1/projects/{key}/legion/board":                                      {{To: "GET /api/v2/projects/{key}/legion/board"}},
	"GET /api/v1/projects/{key}/legion/daemon":                                     {{To: "GET /api/v2/projects/{key}/legion/daemon"}},
	"GET /api/v1/projects/{key}/legion/observations":                               {{To: "GET /api/v2/projects/{key}/legion/observations"}},
	"GET /api/v1/projects/{key}/membership":                                        {{To: "GET /api/v2/projects/{key}/membership"}},
	"GET /api/v1/projects/{key}/plans":                                             {{To: "GET /api/v2/projects/{key}/plans", Fields: map[string]string{"since": "from", "until": "to"}}},
	"GET /api/v1/projects/{key}/privacy-state":                                     {{To: "GET /api/v2/projects/{key}/privacy-state"}},
	"GET /api/v1/projects/{key}/related":                                           {{To: "POST /api/v2/projects/{key}/related-searches", InBody: []string{"title", "text"}}},
	"GET /api/v1/projects/{key}/results":                                           {{To: "GET /api/v2/projects/{key}/spec-check-results", Pages: mixListPage}},
	"GET /api/v1/projects/{key}/spec-sources":                                      {{To: "GET /api/v2/projects/{key}/spec-sources", Pages: mixListPage}},
	"GET /api/v1/reference-reads":                                                  {{To: "GET /api/v2/reference-reads"}},
	"GET /api/v1/reference-row-count":                                              {{To: "GET /api/v2/reference-row-count"}},
	"GET /api/v1/reference-rows":                                                   {{To: "GET /api/v2/reference-rows"}},
	"GET /api/v1/reference-targets":                                                {{To: "GET /api/v2/reference-targets"}},
	"GET /api/v1/references":                                                       {{To: "GET /api/v2/references", Fields: map[string]string{"since": "after", "view=node": "limit=1"}, Pages: mixListPage}},
	"GET /api/v1/references/questions":                                             {{To: "GET /api/v2/asks", Query: "source={kind}:{id}", Fields: map[string]string{"kind": "", "id": ""}, Pages: mixListPage}},
	"GET /api/v1/repositories/{owner}/{repo}/snippet":                              {{To: "GET /api/v2/repositories/{owner}/{repo}/snippet"}},
	"GET /api/v1/schema/blocks":                                                    {{To: "GET /api/v2/block-schema"}},
	"GET /api/v1/search":                                                           {{To: "GET /api/v2/search-results"}},
	"GET /api/v1/search-records":                                                   {{To: "GET /api/v2/search-records"}},
	"GET /api/v1/search/coverage":                                                  {{To: "GET /api/v2/search-coverage"}},
	"GET /api/v1/search/results":                                                   {{To: "GET /api/v2/search-results", Fields: map[string]string{"updated_since": "from"}}},
	"GET /api/v1/server-processes":                                                 {{To: "GET /api/v2/server-processes"}},
	"GET /api/v1/settings/delivery":                                                {{To: "GET /api/v2/settings/delivery"}},
	"GET /api/v1/settings/new-issue":                                               {{To: "GET /api/v2/settings/new-issue"}},
	"GET /api/v1/settings/project-default-assignees":                               {{To: "GET /api/v2/projects", Query: "include=default_assignee", Pages: mixListPage}},
	"GET /api/v1/signins":                                                          {{To: "GET /api/v2/me/signins", Pages: mixListPage}},
	"GET /api/v1/users":                                                            {{To: "GET /api/v2/users", Pages: mixListPage}},
	"GET /api/v1/whoami":                                                           {{To: "GET /api/v2/me"}},
	"GET /api/v1/words":                                                            {{To: "GET /api/v2/words"}},
	"GET /api/v2/block-schema":                                                     {{To: "GET /api/v2/schema"}},
	"GET /api/v2/ci-reconcile-passes":                                              {{None: "No program calls it."}},
	"GET /api/v2/issues/{key}/attestations":                                        {{To: "GET /api/v2/issues/{key}/runs"}},
	"GET /api/v2/issues/{key}/role-holder-set":                                     {{To: "GET /api/v2/issues/{key}/runs"}},
	"GET /api/v2/issues/{key}/step-tasks":                                          {{To: "GET /api/v2/issues/{key}/runs"}},
	"GET /api/v2/limit-set":                                                        {{To: "GET /api/v2/schema"}},
	"GET /api/v2/me/marks/{kind}/{id}":                                             {{To: "GET /api/v2/me/marks", Query: "kind={kind}&id={id}"}},
	"GET /api/v2/merge-window/tail":                                                {{None: "A command of the server prints the same."}},
	"GET /api/v2/projects/{key}/issues":                                            {{To: "GET /api/v2/issues", Query: "project={key}"}},
	"GET /api/v2/projects/{key}/legion/board":                                      {{None: "No page shows it."}},
	"GET /api/v2/projects/{key}/legion/observations":                               {{None: "No program needs it."}},
	"GET /api/v2/settings/delivery":                                                {{None: "The delivery setting itself ends."}},
	"PATCH /api/v1/artifacts/{id}":                                                 {{To: "PATCH /api/v2/artifacts/{id}"}},
	"PATCH /api/v1/asks/{id}":                                                      {{To: "PATCH /api/v2/asks/{id}"}},
	"PATCH /api/v1/comments/{id}":                                                  {{To: "PATCH /api/v2/comments/{id}"}},
	"PATCH /api/v1/issues/{key}":                                                   {{To: "PATCH /api/v2/issues/{key}"}},
	"PATCH /api/v1/messages/{id}":                                                  {{To: "PATCH /api/v2/messages/{id}"}},
	"PATCH /api/v1/priorities/{id}":                                                {{To: "PATCH /api/v2/priorities/{id}"}},
	"PATCH /api/v2/me/marks/{kind}/{id}":                                           {{To: "PATCH /api/v2/me/marks", Body: markItem}},
	"POST /api/v1/agents/{session_id}/messages":                                    {{To: "POST /api/v2/agents/{session_id}/messages"}},
	"POST /api/v1/artifacts/{id}/approval-requests":                                {{To: "POST /api/v2/artifacts/{id}/approval-requests"}},
	"POST /api/v1/artifacts/{id}/comments":                                         {{To: "POST /api/v2/artifacts/{id}/comments"}},
	"POST /api/v1/artifacts/{id}/edits":                                            {{To: "POST /api/v2/artifacts/{id}/edits"}},
	"POST /api/v1/artifacts/{id}/plan-reviews":                                     {{To: "POST /api/v2/artifacts/{id}/plan-reviews"}},
	"POST /api/v1/artifacts/{id}/reviews":                                          {{To: "POST /api/v2/artifacts/{id}/reviews"}},
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":                        {{To: "POST /api/v2/artifacts/{id}/reviews"}},
	"POST /api/v1/asks/{id}/answer":                                                {{To: "PUT /api/v2/asks/{id}/state", Body: answeredState}},
	"POST /api/v1/asks/{id}/decline":                                               {{To: "PUT /api/v2/asks/{id}/state", Body: declinedState}},
	"POST /api/v1/asks/{id}/resolve":                                               {{To: "PUT /api/v2/asks/{id}/state", Body: endedState}},
	"POST /api/v1/asks/{id}/rewrites":                                              {{To: "POST /api/v2/asks/{id}/rewrites"}},
	"POST /api/v1/comments/{id}/resolve":                                           {{To: "PUT /api/v2/comments/{id}/state", Body: resolvedState}},
	"POST /api/v1/delivery-rank":                                                   {{To: "POST /api/v2/delivery-rank"}},
	"POST /api/v1/deploys":                                                         {{To: "POST /api/v2/deploys"}},
	"POST /api/v1/issues":                                                          {{To: "POST /api/v2/issues"}},
	"POST /api/v1/issues/{key}/artifacts":                                          {{To: "POST /api/v2/issues/{key}/artifacts"}},
	"POST /api/v1/issues/{key}/asks":                                               {{To: "POST /api/v2/issues/{key}/asks"}},
	"POST /api/v1/issues/{key}/claim":                                              {{To: "PUT /api/v2/issues/{key}/claim"}},
	"POST /api/v1/issues/{key}/comments":                                           {{To: "POST /api/v2/issues/{key}/comments"}},
	"POST /api/v1/issues/{key}/handoffs/{phase}":                                   {{To: "POST /api/v2/issues/{key}/handoffs", Body: handoffOfPhase}},
	"POST /api/v1/issues/{key}/lenses":                                             {{To: "POST /api/v2/issues/{key}/lenses"}},
	"POST /api/v1/issues/{key}/messages":                                           {{To: "POST /api/v2/issues/{key}/messages"}},
	"POST /api/v1/issues/{key}/nodes/{id}/findings":                                {{To: "POST /api/v2/issues/{key}/nodes/{id}/findings"}},
	"POST /api/v1/issues/{key}/result-carries":                                     {{To: "POST /api/v2/issues/{key}/result-carries"}},
	"POST /api/v1/issues/{key}/result-carries/dry-run":                             {{To: "POST /api/v2/issues/{key}/result-carries/dry-run"}},
	"POST /api/v1/issues/{key}/results":                                            {{To: "POST /api/v2/issues/{key}/results"}},
	"POST /api/v1/issues/{key}/results/dry-run":                                    {{To: "POST /api/v2/issues/{key}/results/dry-run"}},
	"POST /api/v1/issues/{key}/status-change":                                      {{To: "PATCH /api/v2/issues/{key}"}},
	"POST /api/v1/markdown/file-round-trip":                                        {{To: "POST /api/v2/markdown-file-round-trips"}},
	"POST /api/v1/markdown/round-trip":                                             {{To: "POST /api/v2/markdown-round-trips"}},
	"POST /api/v1/me/inbox/dismiss":                                                {{To: "PATCH /api/v2/me/marks", Body: dismissedMarks}},
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept":                       {{To: "PUT /api/v2/messages/{id}/deliveries/{attempt}/state"}},
	"POST /api/v1/messages/{id}/reply":                                             {{To: "POST /api/v2/messages/{id}/replies"}},
	"POST /api/v1/projects":                                                        {{To: "POST /api/v2/projects"}},
	"POST /api/v1/projects/{key}/artifacts":                                        {{To: "POST /api/v2/projects/{key}/artifacts"}},
	"POST /api/v1/projects/{key}/delivery-rank":                                    {{To: "POST /api/v2/projects/{key}/delivery-rank"}},
	"POST /api/v1/projects/{key}/related":                                          {{To: "POST /api/v2/projects/{key}/related-searches"}},
	"POST /api/v1/results/{id}/retract":                                            {{To: "PUT /api/v2/results/{id}/state", Body: retractedState}},
	"POST /api/v1/search-records/{id}/opened-hits":                                 {{To: "POST /api/v2/search-records/{id}/opened-hits"}},
	"POST /api/v2/markdown-file-round-trips":                                       {{To: "POST /api/v2/markdown-round-trips"}},
	"POST /api/v2/rum/forward":                                                     {{To: "POST /api/internal/rum/forward"}},
	"PUT /api/v1/asks/{id}/followers/{session_id}":                                 {{To: "PUT /api/v2/asks/{id}/followers/{session_id}"}},
	"PUT /api/v1/comments/{id}/followers/{session_id}":                             {{To: "PUT /api/v2/comments/{id}/followers/{session_id}"}},
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}": {{To: "PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"}},
	"PUT /api/v1/issues/{key}/design-gates":                                        {{To: "PATCH /api/v2/issues/{key}", Body: designGatesOfIssue}},
	"PUT /api/v1/issues/{key}/plans/{id}":                                          {{To: "PUT /api/v2/issues/{key}/plans/{id}"}},
	"PUT /api/v1/issues/{key}/role-holders":                                        {{To: "PUT /api/v2/issues/{key}/role-holder-set"}},
	"PUT /api/v1/issues/{key}/steps/{id}":                                          {{To: "PUT /api/v2/issues/{key}/steps/{id}"}},
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set":                               {{To: "PUT /api/v2/issues/{key}/steps/{id}/commit-set"}},
	"PUT /api/v1/issues/{key}/steps/{id}/rating":                                   {{To: "PUT /api/v2/issues/{key}/steps/{id}/rating"}},
	"PUT /api/v1/me/agents/{session_id}/state":                                     {{To: "PATCH /api/v2/me/marks/{kind}/{id}", Holes: map[string]string{"{kind}": "agent", "{id}": "{session_id}"}}},
	"PUT /api/v1/me/asks/{id}/snooze":                                              {{To: "PATCH /api/v2/me/marks/{kind}/{id}", Holes: map[string]string{"{kind}": "ask"}}},
	"PUT /api/v1/me/documents/{id}/read":                                           {{To: "PATCH /api/v2/me/marks/{kind}/{id}", Holes: map[string]string{"{kind}": "document"}, Body: documentMark}},
	"PUT /api/v1/me/issues/{key}/state":                                            {{To: "PATCH /api/v2/me/marks/{kind}/{id}", Holes: map[string]string{"{kind}": "issue", "{id}": "{key}"}}},
	"PUT /api/v1/me/threads/{id}/read":                                             {{To: "PATCH /api/v2/me/marks/{kind}/{id}", Holes: map[string]string{"{kind}": "thread"}}},
	"PUT /api/v1/projects/{key}/controller":                                        {{To: "PUT /api/v2/projects/{key}/controller"}},
	"PUT /api/v1/projects/{key}/default-repository":                                {{To: "PATCH /api/v2/projects/{key}"}},
	"PUT /api/v1/projects/{key}/gated-steps":                                       {{To: "PATCH /api/v2/projects/{key}"}},
	"PUT /api/v2/issues/{key}/steps/{id}":                                          {{None: "It is one-time work, which ends with the work from before the new workflow."}},
	"PUT /api/v2/issues/{key}/steps/{id}/commit-set":                               {{None: "It is one-time work, which ends with the work from before the new workflow."}},
	"PUT /api/v2/issues/{key}/steps/{id}/rating":                                   {{None: "It is one-time work, which ends with the work from before the new workflow."}},
}

func designGatesOfIssue(old map[string]any, _ func(string) string) map[string]any {
	return renamedFields(old, map[string]string{"gates": "design_gates", "open": "design_gates_open"})
}

func handoffOfPhase(old map[string]any, drawn func(string) string) map[string]any {
	return withField(old, "phase", drawn("{phase}"))
}

func retractedState(old map[string]any, _ func(string) string) map[string]any {
	return withField(old, "state", "retracted")
}

func answeredState(old map[string]any, _ func(string) string) map[string]any {
	return withField(old, "state", "answered")
}

func declinedState(old map[string]any, _ func(string) string) map[string]any {
	return withField(old, "state", "declined")
}

func resolvedState(old map[string]any, _ func(string) string) map[string]any {
	return withField(old, "state", "resolved")
}

func endedState(old map[string]any, _ func(string) string) map[string]any {
	return renamedFields(old, map[string]string{"kind": "state"})
}

func documentMark(old map[string]any, _ func(string) string) map[string]any {
	return renamedFields(old, map[string]string{"version": "read_version"})
}

func dismissedMarks(old map[string]any, _ func(string) string) map[string]any {
	threads, _ := old["threads"].([]any)
	if len(threads) == 0 {
		return map[string]any{"filter": map[string]any{}, "set": map[string]any{"dismissed_through": old["dismiss_through"]}}
	}
	seen, _ := old["seen_replies"].(map[string]any)
	items := make([]any, 0, len(threads))
	for _, thread := range threads {
		row, _ := thread.(string)
		reply, _ := seen[row].(map[string]any)
		items = append(items, map[string]any{"kind": "thread", "id": strings.TrimPrefix(row, "reply:"), "dismissed": true, "version": reply["version"]})
	}
	return map[string]any{"items": items}
}

func markItem(old map[string]any, drawn func(string) string) map[string]any {
	return map[string]any{"items": []any{withField(withField(old, "kind", drawn("{kind}")), "id", drawn("{id}"))}}
}

func withField(old map[string]any, name string, value any) map[string]any {
	old[name] = value
	return old
}

func renamedFields(old map[string]any, names map[string]string) map[string]any {
	for from, to := range names {
		if value, held := old[from]; held {
			delete(old, from)
			old[to] = value
		}
	}
	return old
}

type mixMovedBody struct {
	fields map[string]any
	drawn  any
}

func (b mixMovedBody) MarshalJSON() ([]byte, error) { return json.Marshal(b.fields) }

func mixBodyFields(body any) map[string]any {
	payload, err := json.Marshal(body)
	if err != nil {
		return map[string]any{}
	}
	d := json.NewDecoder(strings.NewReader(string(payload)))
	d.UseNumber()
	fields := map[string]any{}
	if d.Decode(&fields) != nil || fields == nil {
		return map[string]any{}
	}
	return fields
}

func (row mixSuccessor) mount() mountedRoute { return mountOf(row.To) }

func mountOf(address string) mountedRoute {
	method, route, _ := strings.Cut(address, " ")
	route, _, _ = strings.Cut(route, "?")
	return mountedRoute{Method: method, Pattern: route}
}

type mixDestination struct {
	mountedRoute
	label string
	found bool
}

func (s routeSet) destinations(address string, found bool) []mixDestination {
	at := mountOf(address)
	rows := mixAddresses[mountPattern(at)]
	if s.has(at.Method, at.Pattern) || len(rows) == 0 {
		return []mixDestination{{mountedRoute: at, label: address, found: found}}
	}
	var out []mixDestination
	for _, row := range rows {
		if row.Find != "" {
			out = append(out, s.destinations(row.Find, true)...)
		}
		if row.To != "" {
			out = append(out, s.destinations(mixEntryName(row.mount().Method, row.mount().Pattern, row.Query), found)...)
		}
	}
	return out
}

func (s routeSet) withoutSuccessor(at mountedRoute) string {
	rows := mixAddresses[mountPattern(at)]
	if s.has(at.Method, at.Pattern) || len(rows) == 0 {
		return ""
	}
	row := rows[len(rows)-1]
	if row.To == "" {
		return row.None
	}
	return s.withoutSuccessor(row.mount())
}

func (s *mixSetup) moveAddresses(served routeSet) {
	s.opt.served = served
	kept := s.entries[:0:0]
	for _, e := range s.entries {
		e.served = nil
		if at := (mountedRoute{Method: e.Method, Pattern: e.Route}); served.lists(e.Route) && !served.has(e.Method, e.Route) && len(mixAddresses[mountPattern(at)]) > 0 {
			if why := served.withoutSuccessor(at); why != "" {
				s.leftOut = append(s.leftOut, mixLeftOut{Name: e.Name, RequestsPerDay: e.perDay, Why: why})
				s.ended = append(s.ended, mixAddressMoved{From: mountPattern(at), RequestsPerDay: e.perDay, Why: why})
				continue
			}
			e.served = served
		}
		kept = append(kept, e)
	}
	s.entries = kept
}

func (e *mixEntry) destinations() []mixDestination {
	address := e.Method + " " + e.Route
	if e.served == nil {
		return []mixDestination{{mountedRoute: mountOf(address), label: address}}
	}
	return e.served.destinations(address, false)
}

func (e *mixEntry) address() mountedRoute {
	to := e.destinations()
	return to[len(to)-1].mountedRoute
}

func (e *mixEntry) sentTo() []mountedRoute {
	var out []mountedRoute
	for _, to := range e.destinations() {
		if !slices.Contains(out, to.mountedRoute) {
			out = append(out, to.mountedRoute)
		}
	}
	return out
}

func (req mixRequest) sentRoute() mountedRoute {
	if req.label == "" {
		return req.entry.address()
	}
	return mountOf(req.label)
}

func (req mixRequest) drawnPath() string { return cmp.Or(req.drawn, req.path) }

func (req *mixRequest) move() {
	if req.entry.served == nil {
		return
	}
	req.drawn, req.label = req.path, req.entry.Method+" "+req.entry.Route
	req.follow()
	req.conditional = req.conditional && req.method == http.MethodGet
}

func (req *mixRequest) follow() {
	for {
		at := mountOf(req.label)
		rows := mixAddresses[mountPattern(at)]
		if req.entry.served.has(at.Method, at.Pattern) || len(rows) == 0 {
			return
		}
		req.take(at, rows[slices.IndexFunc(rows, func(row mixSuccessor) bool { return req.holds(row.When) })])
	}
}

func (req *mixRequest) holds(pair string) bool {
	if pair == "" {
		return true
	}
	_, query, _ := strings.Cut(req.path, "?")
	if slices.Contains(strings.Split(query, "&"), pair) {
		return true
	}
	name, value, _ := strings.Cut(pair, "=")
	moved, _ := req.body.(mixMovedBody)
	return moved.fields[name] == value
}

func (req *mixRequest) take(at mountedRoute, row mixSuccessor) {
	path, query, _ := strings.Cut(req.path, "?")
	values := map[string]string{}
	drawn := strings.Split(path, "/")
	for i, segment := range strings.Split(at.Pattern, "/") {
		if strings.HasPrefix(segment, "{") {
			values[segment], _ = url.PathUnescape(drawn[i])
		}
	}
	asked := slices.DeleteFunc(strings.Split(query, "&"), func(pair string) bool {
		return pair == "" || req.pages && strings.HasPrefix(pair, "limit=")
	})
	for _, pair := range asked {
		name, value, _ := strings.Cut(pair, "=")
		if hole := "{" + name + "}"; values[hole] == "" {
			values[hole], _ = url.QueryUnescape(value)
		}
	}
	filled := func(text string, escape func(string) string) string {
		var held []string
		for hole, value := range values {
			held = append(held, hole, escape(value))
		}
		return strings.NewReplacer(held...).Replace(text)
	}
	to := row.mount()
	segments := strings.Split(to.Pattern, "/")
	for i, segment := range segments {
		if strings.HasPrefix(segment, "{") {
			segments[i] = filled(cmp.Or(row.Holes[segment], segment), url.PathEscape)
		}
	}
	if row.Find != "" {
		found := *req
		_, asks, _ := strings.Cut(row.Find, "?")
		found.body, found.label = nil, row.Find
		found.path = filled(mountOf(row.Find).Pattern, url.PathEscape) + "?" + filled(asks, url.QueryEscape)
		found.follow()
		req.find = &found
	}
	var pairs []string
	add := func(text string) {
		for pair := range strings.SplitSeq(text, "&") {
			name, value, _ := strings.Cut(pair, "=")
			if i := slices.IndexFunc(pairs, func(held string) bool { return strings.HasPrefix(held, name+"=") }); i >= 0 {
				pairs[i] += "," + value
			} else if pair != "" {
				pairs = append(pairs, pair)
			}
		}
	}
	add(filled(row.Query, url.QueryEscape))
	body := map[string]any{}
	for _, pair := range asked {
		name, value, _ := strings.Cut(pair, "=")
		whole, fixed := row.Fields[pair]
		renamed, named := row.Fields[name]
		switch {
		case slices.Contains(row.InBody, name):
			body[name] = values["{"+name+"}"]
		case fixed:
			add(whole)
		case named && renamed == "":
		case named:
			pairs = append(pairs, renamed+"="+value)
		default:
			pairs = append(pairs, pair)
		}
	}
	switch {
	case len(row.InBody) > 0:
		req.body = body
	case row.Body != nil && req.body != nil:
		old := req.body
		if moved, ok := old.(mixMovedBody); ok {
			old = moved.drawn
		}
		req.body = mixMovedBody{fields: row.Body(mixBodyFields(req.body), func(hole string) string { return values[hole] }), drawn: old}
	}
	limited := slices.ContainsFunc(pairs, func(pair string) bool { return strings.HasPrefix(pair, "limit=") })
	req.pages = row.Pages > 0 && !limited
	if req.pages {
		pairs = append(pairs, "limit="+strconv.Itoa(row.Pages))
	}
	req.method, req.path = to.Method, strings.Join(segments, "/")
	if len(pairs) > 0 {
		req.path += "?" + strings.Join(pairs, "&")
	}
	req.label = mixEntryName(to.Method, to.Pattern, row.Query)
}

func (s routeSet) request(mount, path string, body any) mixRequest {
	at := mountOf(mount)
	req := mixRequest{entry: &mixEntry{Name: mount, Method: at.Method, Route: at.Pattern, served: s}, method: at.Method, path: path, body: body}
	req.move()
	return req
}

func (s routeSet) call(ctx context.Context, a *api, mount, path string, w who, body any, opts sendOptions) callResult {
	req := s.request(mount, path, body)
	opts.drawn = req.asDrawn(req.body)
	return a.callMix(ctx, req.method, req.path, w, req.body, opts)
}

func (req mixRequest) asDrawn(body any) *drawnWrite {
	if req.label == "" || mountOf(req.label) == (mountedRoute{Method: req.entry.Method, Pattern: req.entry.Route}) {
		return nil
	}
	path, _, _ := strings.Cut(req.drawn, "?")
	drawn := &drawnWrite{method: req.entry.Method, path: path}
	if edit, ok := req.body.(*mixEdit); ok {
		drawn.path = strings.Replace(path, edit.drawn, edit.id, 1)
	}
	if moved, ok := body.(mixMovedBody); ok {
		_, drawn.payload, _ = requestPayload(moved.drawn)
	}
	return drawn
}

type mixMovedCounts struct {
	mu                          sync.Mutex
	sent, more, failed, unfound map[string]int64
}

func (c *mixMovedCounts) add(req mixRequest, sent, more, failed int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sent == nil {
		c.sent, c.more, c.failed = map[string]int64{}, map[string]int64{}, map[string]int64{}
	}
	c.sent[req.label] += sent
	c.more[req.label] += more
	c.failed[req.label] += failed
}

func (mr *mixRun) countMoved(req mixRequest, sent, more, failed int64) {
	if c := mr.counts[req.entry.Name]; c != nil && req.label != "" {
		c.moved.add(req, sent, more, failed)
	}
}

func (c *mixMovedCounts) addUnfound(req mixRequest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unfound == nil {
		c.unfound = map[string]int64{}
	}
	c.unfound[req.label]++
}

func (mr *mixRun) sendBeside(ctx context.Context, a *api, req mixRequest, in, more bool) callResult {
	res := a.send(ctx, http.MethodGet, req.path, req.who, "", nil, "", sendOptions{anonymous: req.anonymous, trees: req.trees,
		credential: mr.setup.credentials.of(req), userAgent: mixReplayAgent})
	mr.countAddress(req.sentRoute(), req.path, in, res)
	if in && res.wrote != 0 {
		failed := int64(1)
		if res.ok() {
			failed = 0
		}
		if more {
			mr.countMoved(req, 0, 1, failed)
		} else {
			mr.countMoved(req, 1, 0, failed)
		}
	}
	return res
}

func (mr *mixRun) findItem(ctx context.Context, a *api, req *mixRequest, in bool) bool {
	if req.find == nil {
		return true
	}
	res := mr.sendBeside(ctx, a, *req.find, in, false)
	var page struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if !res.ok() || json.Unmarshal(res.body, &page) != nil || len(page.Items) == 0 {
		if c := mr.counts[req.entry.Name]; c != nil && in {
			c.moved.addUnfound(*req)
		}
		return false
	}
	req.path = strings.Replace(req.path, "{id}", url.PathEscape(page.Items[0].ID), 1)
	return true
}

func (mr *mixRun) readPages(ctx context.Context, a *api, req mixRequest, res callResult, in bool) {
	for req.pages && res.ok() {
		next, more := nextPage(req.path, res.body)
		if !more {
			return
		}
		req.path = next
		res = mr.sendBeside(ctx, a, req, in, true)
	}
}

func nextPage(address string, answer []byte) (string, bool) {
	var page struct {
		Items  []json.RawMessage `json:"items"`
		Total  *int              `json:"total"`
		Offset int               `json:"offset"`
		Next   json.RawMessage   `json:"next"`
	}
	if json.Unmarshal(answer, &page) != nil || len(page.Items) == 0 {
		return "", false
	}
	if page.Next != nil {
		var next string
		if json.Unmarshal(page.Next, &next) != nil || next == "" {
			return "", false
		}
		to, err := url.Parse(next)
		if err != nil || to.RequestURI() == address {
			return "", false
		}
		return to.RequestURI(), true
	}
	read := page.Offset + len(page.Items)
	if page.Total == nil || read >= *page.Total {
		return "", false
	}
	path, query, _ := strings.Cut(address, "?")
	pairs := slices.DeleteFunc(strings.Split(query, "&"), func(pair string) bool { return pair == "" || strings.HasPrefix(pair, "offset=") })
	return path + "?" + strings.Join(append(pairs, "offset="+strconv.Itoa(read)), "&"), true
}

type mixAddressMoved struct {
	From           string  `json:"from"`
	To             string  `json:"to,omitempty"`
	RequestsPerDay float64 `json:"requests_per_day"`
	Share          float64 `json:"share,omitempty"`
	Offered        int64   `json:"offered"`
	Sent           int64   `json:"sent"`
	More           int64   `json:"more_pages,omitempty"`
	MoreFailed     int64   `json:"more_failed,omitempty"`
	Why            string  `json:"why,omitempty"`
}

func (mr *mixRun) movedAddresses() []mixAddressMoved {
	var out []mixAddressMoved
	perDay := map[string]float64{}
	at := func(from, to string) *mixAddressMoved {
		i := slices.IndexFunc(out, func(m mixAddressMoved) bool { return m.From == from && m.To == to })
		if i < 0 {
			i, out = len(out), append(out, mixAddressMoved{From: from, To: to})
		}
		return &out[i]
	}
	for _, e := range mr.setup.recorded() {
		if e.served == nil {
			continue
		}
		from, counts := e.Method+" "+e.Route, mr.counts[e.Name]
		perDay[from] += e.perDay
		shares := counts.moved.shares(e.destinations())
		for _, label := range sortedKeys(shares) {
			row := at(from, label)
			row.RequestsPerDay += e.perDay * shares[label]
			row.Offered += int64(math.Round(float64(counts.offered.Load()) * shares[label]))
			counts.moved.mu.Lock()
			row.Sent, row.More, row.MoreFailed = row.Sent+counts.moved.sent[label], row.More+counts.moved.more[label], row.MoreFailed+counts.moved.failed[label]
			counts.moved.mu.Unlock()
		}
	}
	for i := range out {
		if day := perDay[out[i].From]; out[i].RequestsPerDay != day {
			out[i].Share = out[i].RequestsPerDay / day
		}
	}
	return append(out, mr.setup.ended...)
}

func (c *mixMovedCounts) shares(to []mixDestination) map[string]float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	var drawn int64
	requests := map[string]int64{}
	for _, d := range to {
		if _, counted := requests[d.label]; counted {
			continue
		}
		requests[d.label] = c.sent[d.label]
		if !d.found {
			requests[d.label] += c.unfound[d.label]
			drawn += requests[d.label]
		}
	}
	out := map[string]float64{}
	if drawn == 0 {
		for i := len(to) - 1; i >= 0 && (i == len(to)-1 || to[i].found); i-- {
			out[to[i].label] = 1
		}
		return out
	}
	for label, n := range requests {
		if n > 0 {
			out[label] = float64(n) / float64(drawn)
		}
	}
	return out
}

func (d *mixDifferences) withAddresses(moved []mixAddressMoved) *mixDifferences {
	if len(moved) == 0 {
		return d
	}
	out := mixDifferences{}
	if d != nil {
		out = *d
	}
	out.Addresses = moved
	return &out
}

func (d *mixDifferences) movedAddresses() []mixAddressMoved {
	if d == nil {
		return nil
	}
	return d.Addresses
}

func addressesText(moved []mixAddressMoved) string {
	if len(moved) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("The server does not have these addresses of the mix. The replay sent the requests of each to the address that took its place:\n\n")
	for _, m := range moved {
		if m.To == "" {
			fmt.Fprintf(&b, "- `%s`: no request sent. %s The mix has %.0f a day.\n", m.From, m.Why, m.RequestsPerDay)
			continue
		}
		fmt.Fprintf(&b, "- `%s` to `%s`: %d requests sent, of %d offered. The mix has %.0f a day.", m.From, m.To, m.Sent, m.Offered, m.RequestsPerDay)
		if m.More > 0 {
			fmt.Fprintf(&b, " The replay also read %d further pages of these lists.", m.More)
		}
		if m.MoreFailed > 0 {
			fmt.Fprintf(&b, " %d of the requests that go beside an old one failed.", m.MoreFailed)
		}
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return b.String()
}

func (e mixEntryRecord) inMix() mountedRoute {
	return mountOf(cmp.Or(e.MovedFrom, e.Method+" "+e.Route))
}

func movePlanned(routes []mixPlannedRoute, moved []mixAddressMoved) []mixPlannedRoute {
	at := func(routes []mixPlannedRoute, address string) int {
		to := mountOf(address)
		return slices.IndexFunc(routes, func(r mixPlannedRoute) bool { return r.Method == to.Method && r.Route == to.Pattern })
	}
	out := slices.DeleteFunc(slices.Clone(routes), func(r mixPlannedRoute) bool {
		return slices.ContainsFunc(moved, func(m mixAddressMoved) bool { return m.From == r.Method+" "+r.Route })
	})
	for _, m := range moved {
		from := at(routes, m.From)
		if from < 0 || m.To == "" {
			continue
		}
		part := routes[from]
		part.PerSecond *= cmp.Or(m.Share, 1)
		part.RequiredPerSecond *= cmp.Or(m.Share, 1)
		if to := at(out, m.To); to >= 0 {
			out[to].PerSecond += part.PerSecond
			out[to].RequiredPerSecond += part.RequiredPerSecond
			continue
		}
		part.Method, part.Route = mountOf(m.To).Method, mountOf(m.To).Pattern
		out = append(out, part)
	}
	return out
}
