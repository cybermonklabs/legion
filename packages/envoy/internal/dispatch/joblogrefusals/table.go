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
	// statusOther is a status other than 200, 403, 422 or 429 a print names.
	statusOther
	remaining0
	retryAfter
	primaryWords
	secondaryWords
	// permissionWords is a documented message of a 403 that is no rate limit's.
	permissionWords
	tooMany
	// tooManyError is "Too Many Requests" in the message of an entry of a JSON errors array the line
	// quotes: on a 403, it names a limit beside a documented message (excluded).
	tooManyError
	rateLimitedType
	gitTransport
	// nonGitHubHost is a print whose line shows evidence of an answer and names URLs, none of them
	// GitHub's: the request's own URLs. A URL on a line that shows nothing else of an answer (a
	// script's pointer to its own help) names no request (atoms), nor does a line folded into gh's
	// print, which is more of GitHub's message (continues).
	nonGitHubHost
	// status200 and status422 are the statuses besides 403 and 429 that can be a refusal (refused): a
	// query's 200 whose errors name a limit, a 422 with rate evidence.
	status200
	status422
)

// refusalSign is the evidence that a print may be a refusal although its words name no limit.
const refusalSign = status403 | status429 | tooMany | rateLimitedType | remaining0 | retryAfter

// shownStatus is any status a print names.
const shownStatus = status200 | status403 | status422 | status429 | statusOther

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
	secondaryWordsRe  = regexp.MustCompile(`exceeded a secondary rate limit|triggered an abuse detection mechanism|SecondaryRateLimit|was submitted too quickly`)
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
// (the scanner's reading of the line's form): never an entry of a GraphQL answer's errors. The URLs
// a line names are the request's own (nonGitHubHost) only where the line shows other evidence.
func atoms(text, own []byte) evidence {
	var e evidence
	for _, shape := range statusShapes {
		for _, m := range shape.FindAllSubmatch(text, -1) {
			switch string(m[1]) {
			case "403":
				e |= status403
			case "429":
				e |= status429
			case "200":
				e |= status200
			case "422":
				e |= status422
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
		if tooManyInErrors(text) {
			e |= tooManyError
		}
	}
	if rateLimitedWord.Match(text) {
		e |= rateLimitedType
	}
	if gitTransportRefusal(text) {
		e |= gitTransport
	}
	if hosts := urlHost.FindAllSubmatch(text, -1); e != 0 && len(hosts) > 0 {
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
		end := arrayEnd(text, at[1]-1)
		text = append(append([]byte(nil), text[:at[0]]...), text[end:]...)
	}
}

// tooManyInErrors answers whether "Too Many Requests" is in the message of an entry of a JSON
// errors array the line quotes, never in another member (GraphQL data's title) nor out of the
// array.
func tooManyInErrors(text []byte) bool {
	for _, at := range errorsArray.FindAllIndex(text, -1) {
		for _, message := range jsonMessage.FindAllSubmatch(text[at[1]-1:arrayEnd(text, at[1]-1)], -1) {
			if bytes.Contains(message[1], tooManyRequests) {
				return true
			}
		}
	}
	return false
}

// arrayEnd answers the index past the bracket that closes the JSON array that opens at text[open],
// or len(text) where it does not close on the line.
func arrayEnd(text []byte, open int) int {
	depth, quoted, escaped := 0, false, false
	for i := open; i < len(text); i++ {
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
				return i + 1
			}
		}
	}
	return len(text)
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

// refused answers whether the prints show an answer GitHub refused, by its status, as githubrate's
// ruleKind reads one: a 403 or a 429; a 422 only with remaining 0, a Retry-After or a limit's words;
// a query's 200 only where its errors name a limit (RATE_LIMITED or a limit's words); any other
// status never. Where the log shows no status, GraphQL's RATE_LIMITED error.
func refused(e evidence) bool {
	switch {
	case e&(status403|status429) != 0:
		return true
	case e&status422 != 0 && e&(remaining0|retryAfter|primaryWords|secondaryWords) != 0:
		return true
	case e&status200 != 0 && e&(rateLimitedType|primaryWords|secondaryWords) != 0:
		return true
	}
	return e&shownStatus == 0 && e&rateLimitedType != 0
}

// excluded answers rule (A): one of the six documented messages as the answer's own message
// excludes a 403, or an answer whose status the log does not show, unless its prints name a limit
// too: a limit's words or GraphQL's RATE_LIMITED (githubrate's body.said), or, on a 403, "Too Many
// Requests" in the message of an entry of its errors (tooManyError); the phrase anywhere else, or
// with no 403 shown, names none. It never excludes a 429, a 422 or a 200, and headers alone never
// undo it.
func excluded(e evidence) bool {
	return e&permissionWords != 0 && e&status429 == 0 && (e&status403 != 0 || e&shownStatus == 0) &&
		e&(primaryWords|secondaryWords|rateLimitedType) == 0 && (e&status403 == 0 || e&tooManyError == 0)
}

// decide is the one rule of what is a refusal and of which class (testdata/refusal-cases.tsv),
// over the evidence of all the prints of one answer, in this order, with the kind githubrate's
// ruleKind gives on each status path:
//  1. one of GitHub's six documented messages that are no rate limit's ("Resource not accessible
//     by integration", "Must have admin rights", ...) as the answer's own message, never an entry
//     of a GraphQL answer's errors, is no refusal of a 403 (or of an answer whose status the log
//     does not show) where no limit is named (words, RATE_LIMITED, or a 403's error entry that says
//     "Too Many Requests"), whatever its headers (excluded);
//  2. an answer its status does not make a refusal (refused), or the request's own URLs, none of
//     them GitHub's (nonGitHubHost), is no refusal of GitHub's;
//  3. remaining 0 on a refusal is primary;
//  4. Retry-After on a refusal is secondary;
//  5. a secondary limit's words are secondary, the limit's sentence primary;
//  6. git's own words for GitHub's 429 are git_transport;
//  7. a 403, a 429, "Too Many Requests", RATE_LIMITED, or a rate header alone is unclassified: a
//     refusal whose class the prints do not tell, never clean;
//  8. anything else is no refusal.
func decide(e evidence) (string, bool) {
	refusal := refused(e)
	switch {
	case excluded(e):
		return "", false
	case e&shownStatus != 0 && !refusal, e&nonGitHubHost != 0:
		return "", false
	case e&remaining0 != 0 && refusal:
		return Primary, true
	case e&retryAfter != 0 && refusal:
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
