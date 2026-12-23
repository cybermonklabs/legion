package delivery

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/citebody"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/distinct"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A pull request's issue is named by the first of its five ranked sources that names an issue: of
// the issues that source names, the first that resolves to the repository the pull request is in.
// A link names an issue whatever repository it resolves to, and a `Dispatch:` trailer names one
// with every key it holds, whether or not an issue has that key, so where such a source names no
// issue of the pull request's repository, the pull request is attributed to nobody, with the
// source "none", and no later source is consulted. A GitHub issue the body cites, a key in the
// branch name and a key mentioned in prose name an issue only where that issue resolves to the
// pull request's repository (attributionCitedHeld, attributionKeysHeld), so the walk goes on past
// any other: a bare #N names whatever issue links that number, so it is no statement of this pull
// request's issue, and a branch name or prose can hold text shaped like any key. Every candidate
// of one source ranks above any of the next (attributionCandidates):
//
//  1. the issue whose external link is the pull request's own URL;
//  2. the issue whose external link is a GitHub issue the body cites, a full
//     github.com/<owner>/<repo>/issues/<n> URL or a bare #N in the pull request's own repository,
//     the first such citation in body order whose issue resolves to the pull request's repository;
//  3. a key in its head branch name, whatever its case;
//  4. keys on the body's `Dispatch:` trailer lines, then on the commits' trailer lines;
//  5. keys mentioned in the title or body, title first, then in commit messages in commit order.
//
// Each part of sources 4 and 5 is a rank of its own. A commit trailer is the pull request's own
// statement of its issue; a mention in prose is not. In particular, quoted evidence in a body
// must not outrank the commits' trailer. The body trailers still rank above the commit trailers.
// In a body any line can be a trailer (dispatchTrailer); in a commit message only a line below
// its subject can (commitTrailerKeys), since a subject is the commit's title. A commit titled
// "dispatch: keep the rows" declares nothing and its subject's keys are mentions. Trailer keys
// keep the order they were read in, the commits' in commit order. Where a trailer names a key the
// walk stops there, even where no issue of the pull request's repository has it.
//
// Links and a branch name are acts that name the issue: someone linked it or branched for it.
// Mentions can as readily name work the pull request reverts, follows or quotes. Commit mentions
// stay last, but commit trailers precede title and body mentions, so attributeHead reads commits
// whenever only a mention or no source yet names an issue.
//
// The walk stops at the first source that names an issue because a later source is weaker
// evidence about the same pull request, never evidence that the pull request belongs to another
// issue (dispatch://INFRA-3992/artifact/attribution-fallthrough-md). Each source gives one answer
// for a key that names no issue and a key of an issue of another repository, since the pull
// request's issue decides the merge window's check, which every reader of the repository sees: an
// answer that differed would tell that reader whether an issue they cannot see exists. So a
// trailer stops the walk at either key, crediting nobody, and a branch name or a mention passes
// over either. An issue of another repository claims a pull request through its external link
// instead (linked_pull_requests.go).
//
// The holding to the repository is the server's one repository-resolution rule, spliced into the
// same statement as the candidates (refs.IssueRepoTerms, attributionHeld), so what an
// attribution believes an issue's repository is can never disagree with the issue page.
//
// Sources 2, 3, 4 and 5 read what GitHub says about the pull request, which after its merge
// changes only when someone edits its title or body, so those inputs (AttributionInputs) are read
// from GitHub at the merge, and again after each such edit (ForgetAttributionInputs), and stored
// on its row. Sources 1 and 2 also read Dispatch's external links, which change whenever someone
// links an issue, every source reads whether the issue it names exists, and the holding reads
// where that issue sits — a reparent, or a change of its project's default repository, moves it —
// so a stored row's issue is judged again from the database alone (AttributePullRequests), a
// batch of rows a pass, the rows checked longest ago first: an issue that links a pull request
// tomorrow credits it within one walk of the table, with no GitHub call, and the walk moves the
// pull request's head row with it and appends the move. A row whose inputs wait for a read of
// GitHub (attributionInputsUnread: a row stored before 20261215043907 among them) is judged only
// after the backfill has read them (reconcileAttributionInputs). Nothing in the schema says which
// rows a change could affect (a link carries no time, and adding or removing one leaves its issue's
// updated_at alone), so the walk visits them all in turn.

// AttributionRuleVersion names the rule this build judges a pull request by: the first source, of
// the five above, that names an issue as above, and of that source's issues the first whose issue
// resolves to the repository the pull request is in. pull_request_heads.attribution_rule records
// the rule that last judged a row, and the reconcile re-judges an open or merged row once when the
// rule that judged it is older than this one (ListStalePullRequestHeads, pull_request_heads.go).
// 0 is what a row written before that column has: the rule that took the first candidate
// outright, whatever repository its issue resolved to. 1 held every candidate to the pull request's
// repository and ranked the title and the body first. 2 is the order above, with the two links and
// the head branch over the title and the body. 6 is the rule of 2, with each merged row's merge
// commit and merge time stored: raising it offers each merged row stored before once more, and
// that refresh stores both from GitHub's answer (RefreshPullRequestHead, headRow). It is 6, not 3,
// because cybermonklabs/legion#4230 numbers its own rules 3 to 5.
// 8 is the rule of 6 with a tie between candidates broken by issue key in byte order
// (collate "C"). It is 8, not 7, because cybermonklabs/legion#4230 numbers its own rule 7.
// 10 is the rule of 8 with the walk stopped at the first source that names an issue (above): where
// that source names no issue of the pull request's repository, nobody is credited rather than an
// issue a later source names, and the commit messages are read only where no earlier source names
// an issue; a `Dispatch:` trailer line ranks above every key its own source only mentions. It is
// 10, not 9, because cybermonklabs/legion#4230 numbers its own rule 9.
// 12 is the rule of 10 with a cited GitHub issue whose linking issue resolves to another
// repository, or to none, no candidate, so the walk goes on to the branch and the trailers: under
// 10 an edit that added a bare #N such an issue links moved a pull request to nobody. It is 12,
// not 11, because cybermonklabs/legion#4230 numbers its own rule 11.
// 14 is the rule of 12 with commit trailers above title and body mentions: quoted evidence in a
// body must not outrank a commit's own statement of its issue.
// 16 is the rule of 14 with one answer for a key that names no issue and a key of an issue of
// another repository: a branch's or a mention's key of such an issue is no candidate, so the walk
// goes on past it, and a trailer's key that names no issue is one, so the walk stops there and
// credits nobody. It is 16, not 15, because cybermonklabs/legion#4230 numbers its own rules odd.
// 18 is the rule of 16 with a pull request's whole history read where GitHub cuts its commit list
// at 250 (fetchCommitMessagesWithToken). The commit keys a row stores (attribution_commit_keys,
// UpsertPullRequestHead) are read under 18, so a later raise that changes how commit keys are read
// clears them in its migration. It is 18, not 17, for the reason 16 is not 15.
//
// Raising this is how a later change to the attribution, or to what a merged row stores, reaches
// the rows already stored. Nothing else revisits every one — the reconcile reads an open or merged
// row a read has stamped again only when a write leaves it unread (ListStalePullRequestHeads), a
// merged row is written once more at most, and the walk of the stored rows (AttributePullRequests)
// judges only the delivery population's merged pull requests, from their stored inputs — so a
// change made without raising it leaves every other pull request judged before it by the rule of
// its day until its next event, and a merged one for good.
//
// A change that alters the keys a merged row stores (what attributionInputsFrom takes from the
// title, body, branch and commits) must also mark those stored inputs unread, as migration
// 20261128154633 did for the trailer keys and 20261215043907 for the head repository
// (attributionInputsUnread). Without that, the head pass reads the head row under the new rule and
// moves it, with its events, and the walk then judges the old stored keys and moves it back, with
// its own; the head row now carries the new rule, so nothing reads it again.
const AttributionRuleVersion = 18

// attributionSource names the source a pull request's issue came from.
type attributionSource string

const (
	sourceTitleBody       attributionSource = "title_body"
	sourceExternalLink    attributionSource = "external_link"
	sourceGitHubIssueLink attributionSource = "github_issue_link"
	sourceBranch          attributionSource = "branch"
	sourceCommitMessage   attributionSource = "commit_message"
	sourceNone            attributionSource = "none"
)

// These ranks order the attribution's sources, best first, and distinguish trailers from mentions
// even where they share an attributionSource. They are the one statement of that order:
// attributionCandidates' union arms take their ranks from these constants, and attributeHead's
// stop test (commitMessagesCanDecide) and reason read them.
const (
	rankExternalLink = iota
	rankCitedIssue
	rankBranch
	rankBodyTrailer
	rankCommitTrailer
	rankTitleBodyMention
	rankCommitMention
)

// AttributionInputs is what the attribution reads from GitHub, as stored on the pull request's
// row: the issue keys its title and body name, the GitHub issue URLs its body cites, the keys its
// head branch names and the keys its commit messages name, each deduplicated in first-seen order,
// and of those the keys the body's and the commits' `Dispatch:` trailer lines name
// (dispatchTrailer). Nil on a DeliveryPullRequest means they have not been read; a row stored
// before the trailer keys were holds nil trailer keys, which the attribution reads as no trailer.
//
// HeadRepo is the repository GitHub named for the head branch at the same read, "" where it named
// none (a deleted fork), and nil where it was not read: attributionInputsFrom leaves it nil, and
// the two writers of a delivery row's inputs set it from their read (completePullRequest,
// readAttributionInputs). The walk of the stored rows holds a pull request whose head is in
// another repository to nobody by it, as a read of GitHub does (headInOwnRepository,
// AttributePullRequests).
type AttributionInputs struct {
	TitleKeys         []string
	CitedIssues       []string
	BranchKeys        []string
	CommitKeys        []string
	BodyTrailerKeys   []string
	CommitTrailerKeys []string
	HeadRepo          *string
}

// dispatchTrailer matches a `Dispatch:` trailer line, whatever its case and its indentation, and
// captures what follows the colon. The colon must be followed by a space or a tab, so a line that
// starts with a dispatch:// reference is no trailer. It reads every line of the text it is given:
// a body whole, and a commit message below its subject line alone (commitTrailerKeys).
var dispatchTrailer = regexp.MustCompile(`(?im)^[ \t]*dispatch:[ \t]+(.*)$`)

// trailerKeys is every key text's `Dispatch:` trailer lines name, deduplicated in first-seen order.
func trailerKeys(text string) []string {
	keys := distinct.New()
	addTrailerKeys(keys, text)
	return keys.List()
}

// addTrailerKeys lets all commit messages share the caller's set.
func addTrailerKeys(keys *distinct.Strings, text string) {
	for _, line := range dispatchTrailer.FindAllStringSubmatch(text, -1) {
		keys.Add(issueKeyCandidate.FindAllString(line[1], -1)...)
	}
}

// commitTrailerKeys is trailerKeys over each commit message below its subject line, in commit
// order: a subject is no trailer, whatever word it begins with, so a commit titled "dispatch: …"
// does not declare the issue its subject mentions.
func commitTrailerKeys(messages []string) []string {
	keys := distinct.New()
	for _, message := range messages {
		_, below, _ := strings.Cut(message, "\n")
		addTrailerKeys(keys, below)
	}
	return keys.List()
}

// attributionFacts is what GitHub says about one pull request that the attribution reads.
// historyKeys is the commit keys of a stored row's whole read (storedHistory.keysFor), which stand
// in for the commit messages where no messages were read (readCommitPulls, headStandIn). Nil
// wherever messages were read or no keys stand in.
type attributionFacts struct {
	Repo           string
	URL            string
	Title          string
	Body           string
	HeadRef        string
	CommitMessages []string
	historyKeys    *commitKeys
}

// githubIssuePath matches the path a citation carries, `/<owner>/<repo>/issues/<n>`, and no host
// at all; githubBareReference matches a bare #N of two to six digits (the prototype's reference
// shape), which GitHub reads as an issue or pull request of the same repository. A # after a word
// character, `&` (an HTML character reference), `/` (a URL fragment) or another # (a heading) is
// not a reference.
//
// The host is no part of the pattern. A pattern that matched `github.com` would have to say where
// a host ends, and an expression matching a host name unanchored is itself the kind of defect
// this file was changed to fix. citesGitHubIssue decides instead, from what stands before the
// path, and net/url reads the host.
var (
	githubIssuePath     = regexp.MustCompile(`/([\w.-]+)/([\w.-]+)/issues/([1-9][0-9]*)\b`)
	githubBareReference = regexp.MustCompile(`(?:^|[^\w&/#])#([1-9][0-9]{1,5})\b`)
)

const (
	// maxHostName is the longest run of host bytes read before the path: a DNS name is at most
	// 253 bytes (RFC 1035), so a longer run is no host. It bounds the digits of a port too,
	// since the digits a writer puts between a colon and the path name no host: a port no URL
	// may carry is still github.com, and measuring those digits against 65535 would only lose
	// citations to a typo.
	maxHostName = 253
	// citationReach is the most of a body before an issue path that citesGitHubIssue reads: up to
	// maxHostName digits of a port, the colon before them, and up to maxHostName bytes of the run
	// before that (authorityBefore). citedIssues hands each decision no more of the body than
	// that and the path itself, so citesGitHubIssue, as it is or as a later change makes it, reads
	// no more than citationReach bytes before a path however long the body is.
	citationReach = 2*maxHostName + 1
)

// citesGitHubIssue says whether the issue path running from pathAt to the end of text belongs
// to a URL whose host is github.com. text is the part of a body that ends where the path does and
// starts at most citationReach bytes before the path (citedIssues). It asks one question, and
// it is the question the alert this file was changed for asks: what is the host of the URL this
// path hangs off?
//
// authorityBefore answers it by reading the run of host bytes immediately before the path, and
// that read is what refuses most of the names that look like github.com: `@` and `%` are no host
// bytes, so `github.com@evil.test` and a percent-escaped name end the run elsewhere, and a run
// that is longer than github.com — `evilgithub.com`, `www.github.com`, `my-github.com`,
// `Seegithub.com` — is simply another name; userinfo stops the run at its `@` the same way, so
// `https://user@github.com/…` reads the host after it. net/url then separates a port from that
// run and says what host it names, and the comparison refuses every name but github.com, however
// the body spells its case. A github.com URL whose path is not an issue's is refused by the same
// read: the bytes before `/main/docs/issues/12` in a blob URL are `blob`, not a host. The path
// comparison states what that leaves true, that the authority runs to where the match begins.
//
// What stands further left decides nothing. The default branch reads less than this — the bytes
// `github.com/` wherever they fall — and credits every lower-case, portless shape a reader
// writes; a rule for the bytes before the host credited some of those shapes and dropped others,
// which is why there is none. So a citation inside another URL's path, query or fragment is
// credited here as it is there, and what this change does to attribution is to refuse a host
// that is not github.com and to credit a host spelled in any case or carrying a port.
func citesGitHubIssue(text string, pathAt int) bool {
	host := authorityBefore(text, pathAt)
	if host < 0 {
		return false
	}
	parsed, err := url.Parse("//" + text[host:])
	return err == nil && strings.EqualFold(parsed.Hostname(), "github.com") &&
		parsed.EscapedPath() == text[pathAt:]
}

// authorityBefore is where the authority owning the path at pathAt begins, or -1 where no host
// stands before the path at all. It reads the port's digits and then the run of host bytes, each
// bounded by a host name's length, so it reads no byte more than citationReach before the path.
func authorityBefore(body string, pathAt int) int {
	at := pathAt
	digits := at
	for digits > 0 && at-digits < maxHostName && isDigitByte(body[digits-1]) {
		digits--
	}
	if digits < at && digits > 0 && body[digits-1] == ':' {
		at = digits - 1 // a port, which belongs to the authority
	}
	start := at
	for start > 0 && at-start < maxHostName && isHostByte(body[start-1]) {
		start--
	}
	if start == at || at-start >= maxHostName {
		return -1 // no host before the path, or a run too long to be one
	}
	return start
}

func isDigitByte(b byte) bool { return b >= '0' && b <= '9' }

func isHostByte(b byte) bool {
	return isDigitByte(b) || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '.' || b == '-'
}

func attributionInputsFrom(facts attributionFacts) AttributionInputs {
	mentions, trailers := uniqueKeys(facts.CommitMessages...), commitTrailerKeys(facts.CommitMessages)
	if facts.CommitMessages == nil && facts.historyKeys != nil {
		mentions, trailers = facts.historyKeys.mentions, facts.historyKeys.trailers
	}
	return AttributionInputs{
		TitleKeys:         uniqueKeys(facts.Title, facts.Body),
		CitedIssues:       citedIssues(facts.Repo, citebody.New(facts.Body, nil)),
		BranchKeys:        uniqueKeys(strings.ToUpper(facts.HeadRef)),
		CommitKeys:        mentions,
		BodyTrailerKeys:   trailerKeys(facts.Body),
		CommitTrailerKeys: trailers,
	}
}

func uniqueKeys(texts ...string) []string {
	keys := distinct.New()
	for _, text := range texts {
		keys.Add(issueKeyCandidate.FindAllString(text, -1)...)
	}
	return keys.List()
}

// citedIssues is every GitHub issue body cites, as https://github.com/<owner>/<repo>/issues/<n>,
// in the order the citations appear; a bare #N names an issue of repo. A URL cited twice is kept
// once. It reaches the body only through citebody's counted reads, so the cost tests can count
// every byte it reads (citebody.Reads); its production caller wraps the body with no counter,
// which counts nothing. Each path's decision gets the body from citationReach bytes before the
// path to the path's end, the most it reads, so its cost is bounded per path whatever the body
// holds before it.
func citedIssues(repo string, body citebody.Body) []string {
	type citation struct {
		at  int
		url string
	}
	citations := []citation{}
	for _, match := range body.Find(githubIssuePath) {
		from := max(0, match[0]-citationReach)
		if !citesGitHubIssue(body.Span(from, match[1]), match[0]-from) {
			continue
		}
		citations = append(citations, citation{match[0], "https://github.com/" + body.Span(match[2], match[3]) + "/" + body.Span(match[4], match[5]) + "/issues/" + body.Span(match[6], match[7])})
	}
	for _, match := range body.Find(githubBareReference) {
		citations = append(citations, citation{match[2], "https://github.com/" + repo + "/issues/" + body.Span(match[2], match[3])})
	}
	slices.SortStableFunc(citations, func(a, b citation) int { return cmp.Compare(a.at, b.at) })
	urls := distinct.New()
	for _, c := range citations {
		urls.Add(c.url)
	}
	return urls.List()
}

// attributionColumns are the SQL expressions attributionCandidates reads a pull request's URL
// and its six stored inputs from: bound parameters for one pull request
// (resolveAttributionCandidates), or a stored row's own columns (attributionRowColumns, which
// AttributePullRequests and ResolvedCandidates read). Named, so the callers cannot hand the six
// text[] inputs over in another order. The citations and the branch's and the mentions' keys are
// each read in two places: attributionCitedHeld reads CitedIssues, and attributionKeysHeld
// BranchKeys, TitleKeys and CommitKeys, with the repository and the number of the pull request
// (Repo, Number) and From, the FROM item the inputs are columns of, which their unnest joins
// laterally (empty for bound parameters); attributionCandidates reads only what those terms held,
// as the arrays CitedKeys and CitedNs and the array HeldKeys. The links and the trailers' keys are
// held to the repository in the enclosing statement, through attributionHeld, from
// attributionOneRepo or the batch's own c.pr_repo.
type attributionColumns struct {
	URL, TitleKeys, CitedIssues, BranchKeys, CommitKeys, BodyTrailerKeys, CommitTrailerKeys string

	Repo, Number, From, CitedKeys, CitedNs, HeldKeys string
}

// attributionCandidateBound is how many ranked candidates one attribution carries out of the
// union, which bounds the candidates the enclosing statement holds and answers. Only a link or a
// trailer's key can fail that hold: a citation, a branch's key and a mention are held before the
// source is chosen (attributionCitedHeld, attributionKeysHeld), and those terms walk every issue
// the inputs name, so their work grows with the issues a pull request's text names. A Legion pull
// request names one or two, while a body listing a tree's issues can name a dozen, so 25 is room
// for the shapes that occur. The bound drops only candidates ranked below it, so it decides an
// attribution alone only where the first source names more than 25 links or trailer keys and none
// of the first 25 is held to the pull request's repository.
const attributionCandidateBound = 25

// attributionCandidates is the issues the first of a pull request's five sources that names an
// issue names, best first, where a citation, a branch's key and a mention name an issue only
// where that issue resolves to the pull request's repository, and a trailer names every key it
// holds. The union below ranks every candidate of a source
// before any of the next, in the file's order, and the statement answers the candidates of the
// best rank alone: that rank is read with a window over the whole union (`min(u.rank) over ()`)
// before the bound, so the bound keeps the first source's own candidates. Its rank and place are
// returned too, so a head write can explain the deciding input. The source is chosen here, once,
// so no reader of the answer can pick from a later source. Within the source the candidates keep
// the order the keys were read in (n), and the issues one place names together — the issues whose
// link is the pull request's URL, or those whose link is the GitHub issue one citation names —
// rank by key in byte order (`collate "C"`), as do the statements that order the candidates
// again, so two databases holding the same links rank them alike whatever order the links were
// stored in: the first held candidate is the pull request's issue, and ResolvedCandidates returns
// the whole answer. The union's arms are written in that ranked order, so the text reads as the
// list at the top of this file reads.
// The two link sources compare URLs lowercased on both sides: GitHub's owner and repository names
// are case-insensitive, its answers spell them as their owners do (`Acme/Widgets`), and Dispatch
// stores an issue's GitHub link lowercased (refs.ExternalRepo) or as a person typed it
// (issue_external_links_url_lower serves the comparison).
//
// The link source compares a link with the URL it looks for in lower case, as
// `lower(l.url) = any(array[lower(…)])`, which issue_external_links_url_lower serves. The
// citations' term compares each cited URL the same way, as a row of its own
// (attributionCitedHeld).
//
// The citations' arm reads only the issues the term cited_held holds to the pull request's
// repository, as the pull request's two arrays CitedKeys and CitedNs, and the branch's and the
// mentions' arms only the keys the term keys_held holds, as its array HeldKeys
// (attributionCitedHeld, attributionKeysHeld, which the enclosing statement defines before this),
// so a citation, a branch's key or a mention of any other issue names nothing and the walk goes on
// to the next source. The trailers' arms read every key a trailer holds, so a trailer stops the
// walk at a key whatever issue it names, if any.
func attributionCandidates(c attributionColumns) string {
	return `select s.key, s.source, s.rank, s.n from (
	select u.key, u.source, u.rank, u.n, u.rank = min(u.rank) over () as first_source from (
		select l.issue_key as key, '` + string(sourceExternalLink) + `' as source, ` + strconv.Itoa(rankExternalLink) + ` as rank, 0 as n
			from issue_external_links l where lower(l.url) = any(array[lower(` + c.URL + `)])
		union all
		select k.key, '` + string(sourceGitHubIssueLink) + `', ` + strconv.Itoa(rankCitedIssue) + `, k.n
			from unnest(` + c.CitedKeys + `, ` + c.CitedNs + `) k(key, n)
		union all
		select b.key, '` + string(sourceBranch) + `', ` + strconv.Itoa(rankBranch) + `, b.n
			from unnest(` + c.BranchKeys + `) with ordinality b(key, n) where b.key = any(` + c.HeldKeys + `)
		union all
		select t.key, '` + string(sourceTitleBody) + `', ` + strconv.Itoa(rankBodyTrailer) + `, t.n
			from unnest(` + c.BodyTrailerKeys + `) with ordinality t(key, n)
		union all
		select m.key, '` + string(sourceCommitMessage) + `', ` + strconv.Itoa(rankCommitTrailer) + `, m.n
			from unnest(` + c.CommitTrailerKeys + `) with ordinality m(key, n)
		union all
		select t.key, '` + string(sourceTitleBody) + `', ` + strconv.Itoa(rankTitleBodyMention) + `, t.n
			from unnest(` + c.TitleKeys + `) with ordinality t(key, n) where t.key = any(` + c.HeldKeys + `)
		union all
		select m.key, '` + string(sourceCommitMessage) + `', ` + strconv.Itoa(rankCommitMention) + `, m.n
			from unnest(` + c.CommitKeys + `) with ordinality m(key, n) where m.key = any(` + c.HeldKeys + `)
	) u
	) s where s.first_source order by s.n, s.key collate "C" limit ` + strconv.Itoa(attributionCandidateBound)
}

// attributionCitedHeld is the term cited_held that the citations' arm of attributionCandidates
// reads: for each pull request (pr_repo, pr_number), the issues whose external link is a GitHub
// issue it cites and that resolve to its repository (attributionHeld), as two arrays in the
// order of its citations, keys and the place each was cited at (ns). A citation of any other
// issue is no candidate, so it does not stop the walk: a bare #N names whatever issue links that
// number, often one of no repository or of another, and an edit that adds one to a body is no
// statement of the pull request's issue. The citations are held before the first source is
// chosen, as the branch's and the mentions' keys are (attributionKeysHeld), so their issues take
// a repository walk of their own, in a WITH of the term's own so its subjects are theirs alone.
//
// The term is materialized and holds one row per pull request, so the lookup of the links, the
// walk and the hold run once per statement over every citation it reads, and each pull request's
// arm reads only its own two arrays: the statements over stored rows join the term to the batch
// by the pull request (attributionRowTerms), and the statement of one pull request reads the
// term's one row. An arm that joined the term itself read every row of it for each pull request,
// a cost that grew with the batch times the issues the term held. Each cited URL, in lower case,
// is a row of its own (s), so the lookup of the links is an equality, which the planner can hash
// or serve from issue_external_links_url_lower; over a small table it compared every link with
// every citation for `lower(l.url) = any(…)`.
func attributionCitedHeld(c attributionColumns) string {
	return `cited_held as materialized (
		with recursive cited as (
			select distinct ` + c.Repo + ` as pr_repo, ` + c.Number + ` as pr_number, u.n, l.issue_key as key
			from ` + c.From + ` unnest(` + c.CitedIssues + `) with ordinality u(url, n)
				cross join lateral unnest(array[lower(u.url)]) s(spelling)
				join issue_external_links l on lower(l.url) = s.spelling
		), subjects as (select distinct key from cited), ` + refs.IssueRepoTerms + `
		select c.pr_repo, c.pr_number,
			pg_catalog.array_agg(c.key order by c.n, c.key collate "C") as keys,
			pg_catalog.array_agg(c.n order by c.n, c.key collate "C") as ns
		from cited c
			left join issues i on i.key = c.key
			` + refs.IssueRepoJoin + `
		where ` + attributionHeld("c.pr_repo") + `
		group by c.pr_repo, c.pr_number
	)`
}

// attributionKeysHeld is the term keys_held that the branch's and the mentions' arms of
// attributionCandidates read: for each pull request (pr_repo, pr_number), the keys its branch
// name and its title, body and commit messages name whose issue resolves to its repository
// (attributionHeld), as one array. A key of any other issue is no candidate there, as a key that
// names no issue is not, so neither stops the walk; a trailer stops it at either (its arms read no
// such term). Each source must give the two keys one answer: a pull request's issue decides the
// merge window's check, which every reader of the repository sees, and an answer that differed
// would tell that reader whether a key names an issue of a project the reader cannot see. The
// term is materialized and holds one row per pull request, for attributionCitedHeld's reason, and
// its walk is its own for the same reason.
func attributionKeysHeld(c attributionColumns) string {
	return `keys_held as materialized (
		with recursive named as (
			select distinct ` + c.Repo + ` as pr_repo, ` + c.Number + ` as pr_number, u.key
			from ` + c.From + ` unnest(` + c.BranchKeys + ` || ` + c.TitleKeys + ` || ` + c.CommitKeys + `) u(key)
		), subjects as (select distinct key from named), ` + refs.IssueRepoTerms + `
		select n.pr_repo, n.pr_number, pg_catalog.array_agg(n.key) as keys
		from named n
			join issues i on i.key = n.key
			` + refs.IssueRepoJoin + `
		where ` + attributionHeld("n.pr_repo") + `
		group by n.pr_repo, n.pr_number
	)`
}

// attributionHeld is the condition a candidate of the first source passes to be the pull
// request's issue: it resolves, through the server's one repository-resolution rule
// (refs.IssueRepoTerms, joined by refs.IssueRepoJoin in the enclosing statement), to the
// repository the expression repo reads. It is never null — a candidate whose issue row is
// missing, and one whose parent chain ran out of depth, is simply not held — so a caller may read
// it as a plain boolean and a `where` over it drops exactly the candidates that are not held. The
// comparison is lowercased on both sides because GitHub spells an owner and a repository as their
// owners do (`Acme/Widgets`), and a stored repository may be spelled either way.
func attributionHeld(repo string) string {
	return `coalesce(not ` + refs.IssueRepoTooDeep +
		` and lower(` + refs.IssueRepoResolved + `) = lower(` + repo + `), false)`
}

// attributionOneColumns are the bound parameters one pull request's candidates are read from:
// its URL, then its first four inputs; attributionOneRepo, the sixth parameter, is the repository
// the pull request is in, which attributionHeld reads; the seventh and the eighth are the two
// trailer inputs. resolveAttributionCandidates binds the eight in that order. HeldKeys is cast to
// text[] because `= any((select …))` reads a subquery's rows, and the arms compare with the one
// array the term holds.
var attributionOneColumns = attributionColumns{
	URL: "$1", TitleKeys: "$2::text[]", CitedIssues: "$3::text[]",
	BranchKeys: "$4::text[]", CommitKeys: "$5::text[]",
	BodyTrailerKeys: "$7::text[]", CommitTrailerKeys: "$8::text[]",
	Repo: attributionOneRepo, Number: "0",
	CitedKeys: "(select h.keys from cited_held h)", CitedNs: "(select h.ns from cited_held h)",
	HeldKeys: "(select k.keys from keys_held k)::text[]",
}

const attributionOneRepo = "$6"

// attributionSubjects is the `subjects` term the three statements below splice: the distinct
// keys their candidates name, which is the set refs.IssueRepoTerms walks. One text, spliced
// three times, because the statements must ask the walk about exactly the same keys — a term
// that differed between them would resolve one statement's candidates and not another's. `where
// key is not null` because the two statements over stored rows read their candidates through a
// `left join lateral`, which answers one null-keyed row for a pull request whose five sources
// name nothing at all.
const attributionSubjects = `subjects as (
	select distinct key from candidates where key is not null
)`

// attributionCandidatesQuery is the one statement that resolves a pull request's candidates from
// stored inputs: every candidate the first source that names an issue names, best first, each
// marked whether it is held to the pull request's own repository. The repository rule is spliced
// in over the candidate keys the way refs.IssueRepository splices it over one key, so one walk
// resolves them all together. `left join issues`, not `join`: a candidate whose issue row has
// gone stays in the answer, unheld, so a caller can name the candidates it passed over.
// NewAttributor builds the text once, rather than each read: the concatenation is work a read
// would repeat for a statement that never differs within a process, and pgx caches a prepared
// plan per statement text.
func attributionCandidatesQuery() string {
	return `with recursive ` + attributionCitedHeld(attributionOneColumns) + `, ` + attributionKeysHeld(attributionOneColumns) + `, candidates as (
	` + attributionCandidates(attributionOneColumns) + `
), ` + attributionSubjects + `, ` + refs.IssueRepoTerms + `
select c.key, c.source, c.rank, c.n, ` + attributionHeld(attributionOneRepo) + ` as held
from candidates c
	left join issues i on i.key = c.key
	` + refs.IssueRepoJoin + `
order by c.n, c.key collate "C"`
}

// attributionRowColumns are a stored row's own columns, aliased src, which the two statements over
// stored rows read the candidates from (attributionBatchQuery, resolvedCandidatesQuery).
var attributionRowColumns = attributionColumns{
	URL: "src.url", TitleKeys: "src.attribution_title_keys", CitedIssues: "src.attribution_cited_issues",
	BranchKeys: "src.attribution_branch_keys", CommitKeys: "src.attribution_commit_keys",
	BodyTrailerKeys: "src.attribution_body_trailer_keys", CommitTrailerKeys: "src.attribution_commit_trailer_keys",
	Repo: "src.repo", Number: "src.number", From: "batch src cross join lateral",
	CitedKeys: "h.keys", CitedNs: "h.ns", HeldKeys: "k.keys",
}

// attributionRowTerms is the terms the two statements over stored rows splice after their batch
// (attributionBatchQuery, resolvedCandidatesQuery): cited_held over the batch's citations
// (attributionCitedHeld) and keys_held over its keys (attributionKeysHeld); `candidates`, each
// batch row's (src) candidates read from its own columns and its rows of cited_held (h) and
// keys_held (k, attributionRowColumns), with the row's repository and number (pr_repo,
// pr_number) and each candidate's source, rank and place; then attributionSubjects and the
// repository walk over their keys (refs.IssueRepoTerms). One text, for attributionSubjects'
// reason: the two statements must resolve the same candidates alike.
func attributionRowTerms() string {
	return attributionCitedHeld(attributionRowColumns) + `, ` + attributionKeysHeld(attributionRowColumns) + `, candidates as (
			select src.repo as pr_repo, src.number as pr_number, f.key, f.source, f.rank, f.n
			from batch src
			left join cited_held h on h.pr_repo = src.repo and h.pr_number = src.number
			left join keys_held k on k.pr_repo = src.repo and k.pr_number = src.number
			left join lateral (` + attributionCandidates(attributionRowColumns) + `) f on true
		), ` + attributionSubjects + `, ` + refs.IssueRepoTerms
}

// attributionBatchQuery is the statement AttributePullRequests judges a whole batch of stored
// rows with: the same five sources, the same first source and the same holding as
// attributionCandidatesQuery above, read from each row's own columns instead of bound
// parameters, with the batch's size the one parameter. It answers one row per stored row, with
// what the pass decides from: the row's issue, whether its inputs are unread
// (attributionInputsUnread) and the head repository they were read with, the first held candidate
// (picked), the first candidate whether held or not (passed, which a move to nobody names), the
// head row the row follows (followedHeadJoin), and the owner row of that head row, or of the pull
// request where it has none (ownerRowJoin), the one row whose stored inputs move it. Its rows come
// in pull request order, each pull request's rows in byte order of the repository
// (spellingOrder). It writes nothing: AttributePullRequests locks what it moves, then writes.
// NewAttributor builds it once, for that statement's reason: the concatenation never differs
// between passes, and pgx caches a prepared plan per statement text.
func attributionBatchQuery() string {
	return `
		with recursive batch as (
			select repo, number, url, issue_key, updated_at, attribution_title_keys, attribution_cited_issues,
				attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys,
				attribution_commit_trailer_keys, attribution_head_repo, ` + attributionInputsUnread + ` as unread
			from delivery_pull_requests
			where attribution_title_keys is not null
			order by attribution_checked_at nulls first, repo, number
			limit $1
		), ` + attributionRowTerms() + `, judged as (
			select c.pr_repo, c.pr_number, c.key, c.source, c.rank, c.n, ` + attributionHeld("c.pr_repo") + ` as held
			from candidates c
				left join issues i on i.key = c.key
				` + refs.IssueRepoJoin + `
			where c.key is not null
		), picked as (
			select distinct on (pr_repo, pr_number) pr_repo, pr_number, key, source, rank, n
			from judged where held order by pr_repo, pr_number, n, key collate "C"
		), passed as (
			select distinct on (pr_repo, pr_number) pr_repo, pr_number, key, rank, n
			from judged order by pr_repo, pr_number, n, key collate "C"
		)
		select src.repo, src.number, src.url, src.issue_key, src.updated_at, src.unread, src.attribution_head_repo, src.attribution_cited_issues,
			p.key, p.source, p.rank, p.n, f.key, f.rank, f.n,
			h.repo, h.issue_key, h.state, h.head_ref, h.attribution_complete, r.repo, r.issue_key
		from batch src
			left join picked p on p.pr_repo = src.repo and p.pr_number = src.number
			left join passed f on f.pr_repo = src.repo and f.pr_number = src.number
			` + followedHeadJoin("src") + `
			` + ownerRowJoin("src") + `
		order by lower(src.repo), src.number, ` + spellingOrder("src.repo", "") + `
	`
}

// spellingOrder is the one order among the rows of one pull request that hold its repository in
// different spellings: both tables store GitHub's spelling, which an owner may change between two
// writes, so one pull request can, rarely, have two rows in either. The row under anchor's
// spelling comes first where anchor is given, then byte order (collate "C"), which no locale moves.
func spellingOrder(column, anchor string) string {
	if anchor == "" {
		return column + ` collate "C"`
	}
	return column + ` = ` + anchor + ` desc, ` + column + ` collate "C"`
}

// followedHeadJoin attaches, as h, the head row the delivery row aliased alias follows: of the
// head rows of its number whose repository is the row's own compared without case, as
// LeaveLinkedHeadsUnread compares them, the first by spellingOrder anchored on the row's own
// spelling. The delivery row follows that one, the same one at every read
// (storeCompletedPullRequest, attributionBatchQuery, followHeadIssue, lockStoredPullRequests).
// The merge's completion follows that row's issue whatever write left it, and the walk where the
// head row is merged or a read of every source decided it (attribution_complete, wants): an open
// head row an incomplete write left holds an issue no full read chose, or none.
func followedHeadJoin(alias string) string {
	return `left join lateral (
				select h.repo, h.issue_key, h.attribution_source, h.state, h.head_ref, h.attribution_complete from pull_request_heads h
				where lower(h.repo) = lower(` + alias + `.repo) and h.number = ` + alias + `.number
				order by ` + spellingOrder("h.repo", alias+".repo") + ` limit 1
			) h on true`
}

// ownerRowJoin attaches, as r, the owner row of the head row the delivery row aliased alias
// follows, or of its pull request where it follows none: of the pull request's delivery rows, the
// repository compared without case, the first by spellingOrder anchored on the head row's own
// spelling, which is the mirror of followedHeadJoin's anchor, and on nothing where the pull
// request has no head row. followedHeadJoin must be spliced before this join, since this one reads
// its h.
//
// The owner row is the one row whose stored inputs move the pull request: it moves the head row
// it follows (AttributePullRequests), or, where there is none, itself, and every other row of the
// pull request takes the issue it holds. Two delivery rows of one pull request hold the repository
// in two spellings and can hold different inputs, since the backfill's re-read names one spelling
// (StoreAttributionInputs), while an edit's stale mark reaches every spelling
// (ForgetAttributionInputs); without one owner they would move the head row to their own verdicts
// in turn, each move with its events, at every pass. Where the pull request has no head row, h.repo
// is null, every row's comparison with it is null, and the rows fall to byte order alone. Only a
// row whose inputs have been read can own: the walk judges no other (attributionBatchQuery), so a
// partial row that never completes would otherwise hold the pull request where it stands for good.
func ownerRowJoin(alias string) string {
	return `left join lateral (
				select d.repo, d.issue_key from delivery_pull_requests d
				where lower(d.repo) = lower(` + alias + `.repo) and d.number = ` + alias + `.number
					and d.attribution_title_keys is not null
				order by ` + spellingOrder("d.repo", "h.repo") + ` limit 1
			) r on true`
}

// resolvedCandidatesQuery is the statement ResolvedCandidates reads named stored rows' candidates
// with: the same five sources over each row's own columns as attributionBatchQuery, of the rows
// of the pull requests its two arrays name (repositories, then numbers) whose attribution inputs
// are stored, and the same repository walk over every key they name. Where the batch holds each
// candidate to the live default of its issue's project, this answers what that holding is made
// of, so a reader can hold the candidates to the defaults it reads by: for each candidate, best
// first, its issue's project, the repository its own chain names (repo.owned of
// refs.IssueRepoTerms), whether that repository is the pull request's, compared as
// attributionHeld compares them (without case), and whether the walk ran out of depth. A row
// whose five sources name nothing answers one row of no key, the lateral's null row, so a reader
// can tell a row whose inputs name no issue from one whose inputs are not stored, which answers
// no row. NewAttributor builds it once, for the batch's reason.
func resolvedCandidatesQuery() string {
	return `
		with recursive batch as (
			select pr.repo, pr.number, pr.url, pr.attribution_title_keys, pr.attribution_cited_issues,
				pr.attribution_branch_keys, pr.attribution_commit_keys, pr.attribution_body_trailer_keys,
				pr.attribution_commit_trailer_keys
			from unnest($1::text[], $2::int[]) as given(repo, number)
			join delivery_pull_requests pr on pr.repo = given.repo and pr.number = given.number
			where pr.attribution_title_keys is not null
		), ` + attributionRowTerms() + `
		select c.pr_repo, c.pr_number, c.key, i.project_key, coalesce(repo.owned, ''),
			coalesce(lower(repo.owned) = lower(c.pr_repo), false),
			` + refs.IssueRepoTooDeep + `
		from candidates c
			left join issues i on i.key = c.key
			` + refs.IssueRepoJoin + `
		order by c.pr_repo, c.pr_number, c.n, c.key collate "C"`
}

// Attributor attributes pull requests to issues, writes the pull_request_heads rows, reads the
// heads an issue's results are compared with, its linked pull requests' included
// (linked_pull_requests.go), and loads the merge window's snapshot (LoadWindowSnapshot).
// NewAttributor builds its statements once. cmd/dispatch's main builds one Attributor and gives
// it to the delivery reconcile (NewReconcile), the intakes (StartIntakes) and the merge window
// (WindowReconcile.WithHeads, and its evaluator's LoadWindowSnapshot). The API builds its own
// (api.NewDeps). mergeWindow is the repositories the merge window runs for (WithMergeWindow),
// none by default, approvalCheck the window's approval check (WithApprovalCheck), none by
// default, waits the clock its own reads wait on between a page's tries (WithPageWaits), the
// real clock by default, and histories the process's memo of whole histories
// (WithCommitHistories), none by default.
type Attributor struct {
	mergeWindow        []string
	mergeBotClaims     []string
	approvalCheck      mergewindow.ApprovalCheck
	mergeableReadSince time.Time
	candidatesQuery    string
	batchQuery         string
	resolvedQuery      string
	headQuery          string
	windowQuery        string
	windowClaimsQuery  string
	mergeInRead        headsStatement
	waits              pageClock
	histories          *CommitHistories
}

// NewAttributor is an Attributor with its statements built, whose own reads wait on the real clock.
func NewAttributor() *Attributor {
	return &Attributor{
		candidatesQuery:   attributionCandidatesQuery(),
		batchQuery:        attributionBatchQuery(),
		resolvedQuery:     resolvedCandidatesQuery(),
		headQuery:         headAttributedQuery(),
		windowQuery:       windowPullRequestsQuery("case when h.issue_key is null then merge_bot_linked_issue(h.url) end", false),
		windowClaimsQuery: windowPullRequestsQuery("null::text", true),
		mergeInRead:       mergeInRead(),
		waits:             clock.Real(),
	}
}

// WithMergeWindow gives a the repositories the merge window runs for: the boot's
// DISPATCH_MERGE_WINDOW_REPOS, each `owner/name` lowercased, where the window runs, and none where
// it does not. They are the one list that says which open pull requests a link change owes the
// window a read of (QueueLinkedReads), so the API's Attributor and the process's own are given the
// same list (cmd/dispatch's main, api.NewDeps). It answers a.
func (a *Attributor) WithMergeWindow(repos []string) *Attributor {
	a.mergeWindow = slices.Clone(repos)
	return a
}

// WithMergeBotClaims gives the repositories where the window needs the current pull request body.
func (a *Attributor) WithMergeBotClaims(repos []string) *Attributor {
	a.mergeBotClaims = slices.Clone(repos)
	return a
}

func (a *Attributor) readsMergeBotClaims(repo string) bool {
	return slices.ContainsFunc(a.mergeBotClaims, func(configured string) bool { return strings.EqualFold(configured, repo) })
}

// WithPageWaits makes the reads a caller makes through a itself, which hold no pass's or intake's
// clock (ReadCommitPulls, ReadPullRequestHead, RefreshPullRequestHead and FreshPullRequestHead),
// wait on waits rather than on the real clock NewAttributor gives a. Only a test gives it one, a
// fake (clocktest.Fake) it moves past each wait, so a results read whose GitHub answers 502 spends
// its tries rather than their seconds; the waits themselves are held by delivery's own tests
// (askGitHubPage). waits is a clock, never nil. It answers a.
func (a *Attributor) WithPageWaits(waits pageClock) *Attributor {
	a.waits = waits
	return a
}

// WithCommitHistories gives a the process's memo of whole histories (CommitHistories). With none,
// as NewAttributor leaves it, no memo of whole histories answers a's reads. It answers a.
func (a *Attributor) WithCommitHistories(histories *CommitHistories) *Attributor {
	a.histories = histories
	return a
}

// WithApprovalCheck gives a the merge window's approval check: the boot's
// DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID where the window
// runs, and none where it does not. The window's snapshot reads each pull request's approval by it
// in a repository whose rules require it (LoadWindowSnapshot), and the intake asks the window's
// reconcile for a read of it where a settlement names a run of it (Intake.route,
// recordWindowChecks). It answers a.
func (a *Attributor) WithApprovalCheck(check mergewindow.ApprovalCheck) *Attributor {
	a.approvalCheck = check
	return a
}

// WithMergeableReadSince makes evaluator snapshots require an affirmative mergeability read
// begun at or after this process's database-clock start. Zero leaves ordinary readers unchanged.
func (a *Attributor) WithMergeableReadSince(since time.Time) *Attributor {
	a.mergeableReadSince = since
	return a
}

// attributionCandidate is one issue the first source that names an issue names: the key, the
// source that named it, and whether it resolves to the repository the pull request is in. Only a
// held candidate may be the pull request's issue; the unheld ones above it are what a caller names
// when it reports what it passed over (headAttribution).
type attributionCandidate struct {
	key    string
	source attributionSource
	rank   int
	n      int
	held   bool
}

// resolveAttributionCandidates is every issue the first source that names an issue names, of the
// stored inputs of the pull request at url, in repo, best first, each marked held or not: the
// whole ranked list of that source, so a caller that must skip a candidate can take the next
// rather than make a second read.
func (a *Attributor) resolveAttributionCandidates(ctx context.Context, db store.Queryer, repo, url string, inputs AttributionInputs) ([]attributionCandidate, error) {
	rows, err := db.Query(ctx, a.candidatesQuery,
		url, inputs.TitleKeys, inputs.CitedIssues, inputs.BranchKeys, inputs.CommitKeys, repo,
		inputs.BodyTrailerKeys, inputs.CommitTrailerKeys)
	if err != nil {
		return nil, fmt.Errorf("resolve the issue of %s: %w", url, err)
	}
	defer rows.Close()
	var candidates []attributionCandidate
	for rows.Next() {
		var candidate attributionCandidate
		if err := rows.Scan(&candidate.key, &candidate.source, &candidate.rank, &candidate.n, &candidate.held); err != nil {
			return nil, fmt.Errorf("resolve the issue of %s: %w", url, err)
		}
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("resolve the issue of %s: %w", url, err)
	}
	return candidates, nil
}

// firstHeldCandidate is the index of the first candidate held to the pull request's own
// repository, -1 when none is: the pick made over one pull request's ranked list, which
// headAttribution makes (pull_request_heads.go) and which also names what it passed over. The list
// holds the first source that names an issue alone (attributionCandidates), so a later source is
// never reached.
//
// The pick is made in two places, not one: a whole batch of stored rows is picked for in SQL
// instead, by attributionBatchQuery's `distinct on (pr_repo, pr_number) … order by … n, key`
// over the held candidates of its `judged` term, since resolving a batch row by row would pay for
// a repository walk per row (AttributePullRequests). The two are one rule because they read one
// ranked list and one holding: attributionCandidates ranks and keeps the first source that names
// an issue, attributionHeld holds, attributionSubjects names the keys the walk resolves, and all
// three are spliced into both statements.
func firstHeldCandidate(candidates []attributionCandidate) int {
	return slices.IndexFunc(candidates, func(candidate attributionCandidate) bool { return candidate.held })
}

// AttributionResolveBatch is how many stored rows one reconcile pass resolves again
// (AttributePullRequests): a 28-day population is about 4,000 rows, so a pass costs a bounded
// few milliseconds however large the table grows, and the walk comes round to every row in a
// handful of passes at today's size.
const AttributionResolveBatch = 1000

// PullRequestKey names one stored pull request: its repository and its number.
type PullRequestKey struct {
	Repo   string
	Number int
}

// ResolvedCandidate is one issue a stored pull request's sources name, as ResolvedCandidates
// answers it: the issue's key and its project ("" where no issue row holds the key); the
// repository the issue's own chain names (repo.owned of refs.IssueRepoTerms: itself or the
// nearest ancestor of its project that names one), as it is stored, "" where none does,
// so the issue resolves to its project's default repository; whether that repository is the pull
// request's, as attributionHeld compares them; and whether the chain's walk ran out of depth,
// which every reader of a resolved repository refuses.
type ResolvedCandidate struct {
	Key, Project, Owned string
	OwnedHere, TooDeep  bool
}

// ResolvedCandidates reads through q, from the database alone, the ranked candidates of each of
// pulls whose attribution inputs are stored (resolvedCandidatesQuery), by pull request: every
// candidate the first of its sources that names an issue names, best first, with what its holding
// is made of (ResolvedCandidate). A pull request whose inputs name no issue has no candidate, and
// one whose inputs are not stored, or that no row holds, is not in the answer.
// AttributePullRequests picks an issue using the project's current default repository.
// ResolvedCandidates returns the information a caller needs to make the pick against a different
// set of project defaults, without rewriting stored attribution. A citation and a branch's or a
// mention's key are held before the first source is chosen, by the current defaults
// (attributionCitedHeld, attributionKeysHeld), so that pick is the caller's for the links and the
// trailers' keys alone. One statement, whatever the number of pull requests: one walk resolves
// every candidate's issue together, as the batch's does.
func (a *Attributor) ResolvedCandidates(ctx context.Context, q store.Queryer, pulls []PullRequestKey) (map[PullRequestKey][]ResolvedCandidate, error) {
	resolved := map[PullRequestKey][]ResolvedCandidate{}
	if len(pulls) == 0 {
		return resolved, nil
	}
	repos, numbers := make([]string, 0, len(pulls)), make([]int32, 0, len(pulls))
	named := make(map[PullRequestKey]bool, len(pulls))
	for _, pull := range pulls {
		if !named[pull] {
			named[pull] = true
			repos, numbers = append(repos, pull.Repo), append(numbers, int32(pull.Number))
		}
	}
	rows, err := q.Query(ctx, a.resolvedQuery, repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("read the candidates of %d stored pull requests: %w", len(repos), err)
	}
	defer rows.Close()
	for rows.Next() {
		var pull PullRequestKey
		var key, project *string
		var candidate ResolvedCandidate
		if err := rows.Scan(&pull.Repo, &pull.Number, &key, &project, &candidate.Owned, &candidate.OwnedHere, &candidate.TooDeep); err != nil {
			return nil, fmt.Errorf("read the candidates of %d stored pull requests: %w", len(repos), err)
		}
		if key == nil {
			resolved[pull] = nil
			continue
		}
		candidate.Key = *key
		if project != nil {
			candidate.Project = *project
		}
		resolved[pull] = append(resolved[pull], candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the candidates of %d stored pull requests: %w", len(repos), err)
	}
	return resolved, nil
}
