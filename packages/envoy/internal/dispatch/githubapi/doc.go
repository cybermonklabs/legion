// Package githubapi answers the web app's GitHub reads: a pull request's or issue's state, and a
// commit's checks and the workflow runs that made them, read as the GitHub App installation that
// covers the repository.
//
// # GitHub REST reads
//
// GET /api/github/rest/ requires a person’s browser identity or a trusted harness header. It does
// not accept a bearer token as the caller’s identity.
//
// Dispatch reads with the GitHub App installation that covers the repository.
//
// The proxy serves only repos/{owner}/{repo}/pulls/{number}, repos/{owner}/{repo}/issues/{number},
// repos/{owner}/{repo}/commits/{sha}/check-runs and repos/{owner}/{repo}/actions/runs. Pull and
// issue reads take no query. Check and workflow reads take numeric per_page and page at most once.
// Workflow reads also require a full 40-hex head_sha.
//
// The dashboard joins checks to workflow runs by check suite. It keeps only the newest run for
// each check. It counts workflow checks for push, pull_request, pull_request_review,
// pull_request_target, deployment and deployment_status.
//
// The proxy's read token gets only the supported read permissions that the installation grants. A
// missing permission does not prevent token minting or use of the granted reads. The proxy never
// uses the close step's write token.
//
// Without Actions read permission, GitHub refuses the workflow read with 403 and the dashboard
// omits the checks indicator. Pull and issue reads can still succeed.
//
// Every person shares the App’s access. The proxy refuses other methods with 405
// METHOD_NOT_ALLOWED.
//
// A path or query outside this list returns 404 GITHUB_PATH_REFUSED. This includes a workflow
// run’s jobs or logs.
//
// A repository without an installation or a server without an App key returns 503
// GITHUB_TOKEN_UNAVAILABLE.
//
// A GitHub rate limit returns 503 GITHUB_RATE_LIMITED. Retry-After gives the wait in whole seconds
// with a minimum of one. The proxy does not pass through GitHub’s 403 or change the rate limit to
// 502.
//
// The response can come from a limit during the token mint or read. If a process already recorded
// the App or installation limit, the next request returns it without asking GitHub.
//
// A failed mint or read logs at WARN unless the reader closed first. In that case the access log
// records 499 and the close logs at DEBUG. Dispatch still attempts the response because a client
// that closed only its write side can read it.
//
// For status 200, the proxy keeps only the dashboard’s fields in check-run and workflow-run
// responses.
//
// Workflow responses keep total_count and each run’s check_suite_id, event and name in GitHub’s
// order. They omit the head commit, actor and repository.
//
// Check responses keep each run’s id, name, status, conclusion, app and check_suite in GitHub’s
// order. The last two hold only id or null.
//
// For example, trimming a page of 100 check runs reduces it from about 350 KB to about 15 KB.
// Those figures describe a sample, not a response size limit.
//
// The proxy uses trimmedResponseLimit for upstream check and workflow bodies and
// proxyResponseLimit for other reads.
//
// An invalid JSON body for a trimmed 200 response returns 502 GITHUB_UPSTREAM. The proxy passes
// other upstream responses through except rate limits.
//
// # Process and browser caches
//
// Each process starts with an empty cache. Signed-in people share successful responses by GitHub
// path and query.
//
// An entry stays fresh for proxyFreshWindow. This avoids repeated upstream reads while pages
// remain open.
//
// For a stale entry, the next read sends its ETag in If-None-Match. A 304 renews the cached
// response and a 200 replaces it.
//
// GitHub does not charge its primary rate limit for an authenticated 304.
//
// Concurrent reads for the same key share one fetch. A fresh cached response needs no fetch. When
// there is no usable entry or fetch in flight, the next read starts a new fetch.
//
// Each reader stops waiting when its request ends. The shared fetch continues for other readers
// and the cache, even when the first reader leaves.
//
// The shared fetch has its own deadline, proxySharedReadTimeout, which matches the dashboard
// request deadline. It covers work before the GitHub request starts.
//
// A changed 200 check response marks that commit’s workflow entries and pending workflow reads
// stale. Their next read validates with the stored ETag instead of using an older response.
//
// proxyCacheEntries bounds the number of entries. proxyCacheBodyLimit bounds one body and
// proxyCacheBytes bounds all bodies together. The cache evicts the least recently used entry. A
// response over the body cap still reaches the caller.
//
// The cache stores trimmed check and workflow JSON. It does not store refusals, rate limits or
// failed reads.
//
// A process remembers up to proxyAbsentRepositories repositories without an installation.
// Until proxyAbsentWindow ends, it returns 503 GITHUB_TOKEN_UNAVAILABLE for a remembered
// repository without another lookup against the App’s rate limit.
//
// The proxy checks the method and path and obtains a repository token before it reads a cached
// response.
//
// GitHub reads use the dashboard’s default freshness window of 30 seconds.
// The dashboard skips them during a full reconnect refresh because Dispatch events do not
// change them. A window focus rereads stale GitHub data.
//
// A visible pull request link or GitHub card polls every 30 seconds.
// Polling pauses while the page is hidden.
//
// With successful reads, a GitHub change usually reaches a visible card within about 45 seconds.
// That estimate combines proxyFreshWindow and the dashboard poll interval.
//
// After 503 GITHUB_TOKEN_UNAVAILABLE, a link or card neither polls nor retries that failure.
package githubapi
