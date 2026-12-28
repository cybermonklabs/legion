package joblogrefusals

import (
	"bytes"
	"net/url"
	"regexp"
	"strings"
)

// evidence is the set of facts a print of an answer shows: its status, its rate headers, its
// words. A log holds no headers of its own; a print shows them only where a script printed them
// (curl -i, a diagnostic line).
type evidence uint32

const (
	status403 evidence = 1 << iota
	status429
	// statusOther is a status other than 403 or 429 a print names (a 200 among them).
	statusOther
	remaining0
	retryAfter
	primaryWords
	secondaryWords
	// permissionWords is a documented message of a 403 that is no rate limit's.
	permissionWords
	tooMany
	rateLimitedType
	gitTransport
	// nonGitHubHost is a print that names URLs, none of them GitHub's.
	nonGitHubHost
)

// refusalSign is the evidence that a print may be a refusal although its words name no limit.
const refusalSign = status403 | status429 | tooMany | rateLimitedType | remaining0 | retryAfter

// refusalStatus is the evidence of an answer GitHub refuses with: a 403, a 429, or GraphQL's error
// of the type RATE_LIMITED (GraphQL answers its errors with a 200).
const refusalStatus = status403 | status429 | rateLimitedType

var (
	statusShapes = []*regexp.Regexp{
		regexp.MustCompile(`\(HTTP (\d{3})\)`),
		regexp.MustCompile(`(?:^|[\s:])HTTP (\d{3}):`),
		regexp.MustCompile(`(?:^|[\s:])HTTP (\d{3})\s*$`),
		regexp.MustCompile(`^(?:< )?HTTP/[\d.]+ (\d{3})\b`),
		regexp.MustCompile(`returned error: (\d{3})\b`),
		regexp.MustCompile(`\b(\d{3}) (?:Forbidden|Too Many Requests)\b`),
		regexp.MustCompile(`"status":\s*"?(\d{3})\b`),
		regexp.MustCompile(`(?i)\bstatus(?: code)?:? (\d{3})\b`),
	}
	remainingZero     = regexp.MustCompile(`(?i)\bx-ratelimit-remaining:\s*0\b`)
	retryAfterHeader  = regexp.MustCompile(`(?i)\bretry-after:\s*(?:\d+|(?:mon|tue|wed|thu|fri|sat|sun), \d{2} (?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec) \d{4} \d{2}:\d{2}:\d{2} gmt)`)
	limitSentence     = regexp.MustCompile(`API rate limit (?:already )?exceeded`)
	secondaryWordsRe  = regexp.MustCompile(`exceeded a secondary rate limit|triggered an abuse detection mechanism|SecondaryRateLimit`)
	permissionWordsRe = regexp.MustCompile(`Resource not accessible by (?:integration|personal access token)|Must have admin rights|Resource protected by organization SAML enforcement|Although you appear to have the correct authorization credentials|This installation has been suspended`)
	tooManyRequests   = []byte("Too Many Requests")
	// rateLimitedWord is GraphQL's error type, as its JSON ("type": "RATE_LIMITED") and gh's
	// "GraphQL: <message> (RATE_LIMITED)" print it; Dispatch's own API names a code 'RATE_LIMITED'.
	rateLimitedWord = regexp.MustCompile(`"type":\s*"RATE_LIMITED"|\(RATE_LIMITED\)`)
	urlHost         = regexp.MustCompile(`https?://([^/\s'"()<>]+)`)

	gitRefusalMessage = regexp.MustCompile(`The requested URL returned error: 429\b|RPC failed; HTTP 429\b|rate limited, waiting \d+ seconds before retry|rate limited by '[^']*', please try again`)
	gitRefusedURL     = regexp.MustCompile(`(?:unable to access|rate limited by) '([^']*)'`)
	gitOwnRefusal     = regexp.MustCompile(`RPC failed; HTTP 429\b|rate limited, waiting \d+ seconds before retry`)
)

// atoms answers the evidence text, one line past its time and any annotation, shows. GitHub's six
// documented messages that are no rate limit's (permissionWordsRe, as githubrate's
// permissionMessages names them) count only in own, the answer's own message as the line holds it
// (the scanner's reading of the line's form): never an entry of a GraphQL answer's errors.
func atoms(text, own []byte) evidence {
	var e evidence
	for _, shape := range statusShapes {
		for _, m := range shape.FindAllSubmatch(text, -1) {
			switch string(m[1]) {
			case "403":
				e |= status403
			case "429":
				e |= status429
			default:
				e |= statusOther
			}
		}
	}
	if remainingZero.Match(text) {
		e |= remaining0
	}
	if retryAfterHeader.Match(text) {
		e |= retryAfter
	}
	if limitSentence.Match(text) {
		e |= primaryWords
	}
	if secondaryWordsRe.Match(text) {
		e |= secondaryWords
	}
	if permissionWordsRe.Match(own) {
		e |= permissionWords
	}
	if bytes.Contains(text, tooManyRequests) {
		e |= tooMany
	}
	if rateLimitedWord.Match(text) {
		e |= rateLimitedType
	}
	if gitTransportRefusal(text) {
		e |= gitTransport
	}
	if hosts := urlHost.FindAllSubmatch(text, -1); len(hosts) > 0 {
		github := false
		for _, host := range hosts {
			github = github || gitHubHost(string(host[1]))
		}
		if !github {
			e |= nonGitHubHost
		}
	}
	return e
}

// errorsArray is the start of a JSON errors array: GraphQL's, or a REST body's list of errors.
var errorsArray = regexp.MustCompile(`"errors"\s*:\s*\[`)

// withoutErrorEntries answers a line that is no JSON body of its own with each JSON errors array
// it quotes taken out, so that an entry of a quoted answer's errors is no message of the line's. An
// array that does not close on the line runs to its end.
func withoutErrorEntries(text []byte) []byte {
	for {
		at := errorsArray.FindIndex(text)
		if at == nil {
			return text
		}
		end := len(text)
		depth, quoted, escaped := 0, false, false
	scan:
		for i := at[1] - 1; i < len(text); i++ {
			switch c := text[i]; {
			case escaped:
				escaped = false
			case quoted && c == '\\':
				escaped = true
			case c == '"':
				quoted = !quoted
			case quoted:
			case c == '[':
				depth++
			case c == ']':
				depth--
				if depth == 0 {
					end = i + 1
					break scan
				}
			}
		}
		text = append(append([]byte(nil), text[:at[0]]...), text[end:]...)
	}
}

func gitHubHost(host string) bool {
	host = strings.ToLower(host)
	if h, _, ok := strings.Cut(host, ":"); ok {
		host = h
	}
	return host == "github.com" || strings.HasSuffix(host, ".github.com") || strings.HasSuffix(host, ".githubusercontent.com")
}

// gitTransportRefusal answers whether text is git's own refusal of an HTTP 429 from GitHub: the URL
// it names is on github.com, or it names none and is git's "RPC failed; HTTP 429" or its retry
// wording. curl's "The requested URL returned error: 429" with no URL may come from any host; its
// 429 alone leaves it unclassified.
func gitTransportRefusal(text []byte) bool {
	if !gitRefusalMessage.Match(text) {
		return false
	}
	named := gitRefusedURL.FindSubmatch(text)
	if named == nil {
		return gitOwnRefusal.Match(text)
	}
	parsed, err := url.Parse(string(named[1]))
	return err == nil && strings.EqualFold(parsed.Hostname(), "github.com")
}

// decide is the one rule of what is a refusal and of which class (testdata/refusal-cases.tsv),
// over the evidence of all the prints of one answer, in this order:
//  1. one of GitHub's six documented messages that are no rate limit's ("Resource not accessible
//     by integration", "Must have admin rights", ...) as the answer's own message, never an entry
//     of a GraphQL answer's errors, is no refusal of a 403 (or of an answer whose status the log
//     does not show), whatever else the prints show; a 429 is a refusal whatever its message;
//  2. a status other than 403 or 429 with no GraphQL RATE_LIMITED error, or URLs none of them
//     GitHub's, is no refusal of GitHub's;
//  3. remaining 0 on a refusal's status is primary;
//  4. Retry-After on a refusal's status is secondary;
//  5. a secondary limit's words are secondary, the limit's sentence primary;
//  6. git's own words for GitHub's 429 are git_transport;
//  7. a 403, a 429, "Too Many Requests", RATE_LIMITED, or a rate header alone is unclassified: a
//     refusal whose class the prints do not tell, never clean;
//  8. anything else is no refusal.
func decide(e evidence) (string, bool) {
	switch {
	case e&permissionWords != 0 && e&status429 == 0:
		return "", false
	case e&statusOther != 0 && e&refusalStatus == 0, e&nonGitHubHost != 0:
		return "", false
	case e&remaining0 != 0 && e&refusalStatus != 0:
		return Primary, true
	case e&retryAfter != 0 && e&refusalStatus != 0:
		return Secondary, true
	case e&secondaryWords != 0:
		return Secondary, true
	case e&primaryWords != 0:
		return Primary, true
	case e&gitTransport != 0:
		return GitTransport, true
	case e&refusalSign != 0:
		return Unclassified, true
	}
	return "", false
}
