package main

import (
	"fmt"
	"regexp"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// The scan of an input payload. The corpus holds only scrubbed payloads and padding, so a
// payload holding a host other than example.invalid, a string shaped as a credential or a login
// the scrub did not write is refused, naming the file and the field (scripts/scrub-github-fixture
// says what the scrub writes). The scrub runs this scan too, through the scan command, on each
// body it would write, so one rule refuses a host in both programs.
var (
	// The scheme and authority of a URL whose userinfo the scan already read as git@: an IPv6
	// literal in brackets with an optional :<port>, or every character up to the path, query or
	// fragment, whitespace, a quote, an angle bracket, or [, ], a backtick, {, }, |, \ or ^. The
	// scrub's host grammar never writes those characters into a host, though a URL parser keeps a
	// backtick, { and } in one, so the match ends there and followRE and the bare-host check
	// judge what follows them. A parser keeps a comma, a parenthesis, ', ;, % and _ in the host,
	// so this match does too: a host that runs past the scrub's host grammar, such as
	// example.invalid_site.de or example.invalid,github.com, is compared whole. urlHost drops
	// the sentence punctuation that can follow a pathless URL.
	authorityRE = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://((?:git@)?(?:\[[^\]\s]*\](?::[0-9]+)?|[^/?#\s"<>\[\]` + "`" + `{}|\\^]*))`)
	// The list of what may follow example.invalid in a host position: a URL's authority, or an
	// email's or git address's host. authorityRE ends an authority at a backtick, a ] or a \, and
	// an email's host ends at its last label, so a host that reads as example.invalid can still
	// run on into another name, as in example.invalid`.corp.mycompany.com or
	// example.invalid\.corp.mycompany.com. After example.invalid and an optional :<port>, which
	// may be empty as urlHost reads it, only these may follow, the ways a scrubbed host ends in
	// text:
	//   - a path, query or fragment;
	//   - whitespace or the end of the text;
	//   - a run of the closing characters, then whitespace or the end of the text;
	//   - the ]( that opens a markdown link's target, whose URL the scan reads as its own match.
	// A git address's host may also be followed by the : that starts its path (gitPathRE).
	followRE = regexp.MustCompile(`^(?::[0-9]*)?(?:[/?#]|\]\(|[` + regexp.QuoteMeta(closing) + `]*(?:\s|$))`)
	// The : and first character of a git address's path, after git@<host> or org-<digits>@<host>.
	gitPathRE = regexp.MustCompile(`^:[A-Za-z0-9~/]`)
	// A URL's authority that reads as example.invalid, from its start: the git@ the userinfo mask
	// writes, if any, then example.invalid in any letter case; followRE judges what follows.
	hostStartRE = regexp.MustCompile(`^(?:git@)?(?i:` + regexp.QuoteMeta(testHost) + `)`)
	// The scheme and host of a URL as the scrub writes them, with the git@ and an optional
	// :<port>: the host starts at a letter or digit and runs through letters, digits, `.` and `-`
	// to its last letter or digit, or it is an IPv6 address in brackets. The scan blanks this
	// match out of the string before the bare-host, IPv4 and mention checks, so the scrub's host
	// does not reach them and what follows it, such as the `.` that ends a sentence, a backtick,
	// a closing `)` or `]` or the rest of a longer authority, does.
	urlRE = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://((?:git@)?(?:\[[^\]\s]*\]|[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?)(?::[0-9]+)?)`)
	// The userinfo of a URL, through the last @ before its path, query or fragment, as URL
	// parsers read it: refused except ssh://git@, then read as git@ so no later finding prints a
	// URL's user or password, an email as the user and an @ in the password included. Userinfo
	// can contain punctuation that ends a pathless URL in prose, so its match runs through that
	// punctuation.
	userinfoRE = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/?#\s"<>]*@`)
	// An email address, and the user@host of a git address.
	emailRE = regexp.MustCompile(`([A-Za-z0-9._%+-]+(?:\[bot\])?)@([A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)+)`)
	// A dotted name outside a URL's scheme and authority or an email, wherever it starts in what
	// is left after the scan blanks those (a URL's path, query and fragment stay, and are read as
	// text, since no rewrite of the scrub reaches a host written there), so a name right after a
	// `.`, a `\.`, a `/` or a bare @, as in <name>@github.com, is found too. Its labels
	// (nameLabel) hold letters and digits of any
	// script, so bücher.de is read whole and not as cher.de, and labelSep parts them: `.`, `\.`
	// as in an escaped pattern, or a dot IDNA reads as `.`. A letter, digit or mark of any
	// script, or a `-`, right after a label means the name runs on. labelSepRE finds the
	// separators of a matched name. Emails and git addresses are blanked out of the string
	// before this check, so an @ left in it belongs to none. bareHost says which host the name
	// holds, if any.
	dottedNameRE = regexp.MustCompile(`((?:` + nameLabel + labelSep + `)+` + nameLabel + `)(?:$|[^\p{L}\p{N}\p{M}-])`)
	labelSepRE   = regexp.MustCompile(labelSep)
	ipv4RE       = regexp.MustCompile(`(?:^|[^0-9.])([0-9]{1,3}(?:\.[0-9]{1,3}){3})(?:$|[^0-9.])`)
	// A mention, @login; one followed by a dot and a letter or digit is a host's.
	mentionRE = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.@/-])@([A-Za-z0-9][A-Za-z0-9-]*)(\.[A-Za-z0-9])?`)
	// The logins the scrub writes: scrubbed-login-<n>, a [bot] suffix kept.
	scrubbedLoginRE = regexp.MustCompile(`^scrubbed-login-[0-9]+(\[bot\])?$`)
	// The users of a git address the scrub keeps: git, and GitHub's org-<digits> of an
	// organization's SSH address.
	gitUserRE = regexp.MustCompile(`^(git|org-[0-9]+)$`)
)

// nameLabel is the pattern of a label of a dotted name in text: a run of letters and digits of
// any script, with combining marks and hyphens inside it, from a letter or digit to a letter,
// digit or mark. labelSep is the pattern of what parts two labels: `.`, `\.`, or one of the three
// dots IDNA reads as `.`, U+3002 IDEOGRAPHIC FULL STOP, U+FF0E FULLWIDTH FULL STOP and U+FF61
// HALFWIDTH IDEOGRAPHIC FULL STOP.
const (
	nameLabel = `[\p{L}\p{N}](?:[\p{L}\p{N}\p{M}-]*[\p{L}\p{N}\p{M}])?`
	labelSep  = `(?:[.\x{3002}\x{FF0E}\x{FF61}]|\\\.)`
)

// tokenShapes are the credentials whose issuer marks them with a prefix, as
// packages/envoy/infra/scripts/operator-token-minters.sh's credential_prefix lists them, and a PEM private key.
// The scan names the kind and never the string, and a finding of another kind never prints a value
// that one of these shapes matches (shown).
var tokenShapes = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"a GitHub token", regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(?:gh[pousr]_|github_pat_)[A-Za-z0-9._-]{20,}`)},
	{"a Slack token", regexp.MustCompile(`(?:^|[^A-Za-z0-9_])xox[a-z]-[A-Za-z0-9_-]{20,}`)},
	{"a Google OAuth access token", regexp.MustCompile(`(?:^|[^A-Za-z0-9_])ya29\.[A-Za-z0-9_-]{20,}`)},
	{"a Google API key", regexp.MustCompile(`(?:^|[^A-Za-z0-9_])AIza[A-Za-z0-9_-]{35,}`)},
	{"an AWS access key id", regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(?:AKIA|ASIA)[A-Z0-9]{16}(?:$|[^A-Za-z0-9_])`)},
	{"an OpenAI, Dispatch, Datadog, GitLab or npm token", regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(?:sk-|dsp_|ddsat_|ddpat_|ddapp_|glpat-|npm_)[A-Za-z0-9_-]{20,}`)},
	{"a private key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
}

const testHost = "example.invalid"

// hostExemptions are the file-name tokens that the bare-host rule would read as a host, each with
// the committed payloads under scripts/fixtures/github/recorded/ that hold it and the field. A
// file name whose extension is a country code, as README.md's .md is Moldova's, names no host.
// A dotted name is exempt only when the whole of it equals a token here, as written and in its
// letter case, so README.MD, docs.md and notes.md stay hosts; a new token takes a reviewed
// change to this list.
var hostExemptions = map[string][]string{
	"AGENTS.md": {
		"pull_request-dequeued.json .pull_request.body",
		"pull_request-enqueued.json .pull_request.body",
		"pull_request_review-edited.json .review.body",
		"pull_request_review-edited.json .changes.body.from",
	},
	"CLAUDE.md": {
		"pull_request_review-edited.json .review.body",
		"pull_request_review-edited.json .changes.body.from",
	},
	"CONTRIBUTING.md": {
		"pull_request_review-edited.json .review.body",
		"pull_request_review-edited.json .changes.body.from",
	},
	"README.md": {
		"check_suite-completed.json .check_suite.head_commit.message",
		"merge_group-checks_requested.json .merge_group.head_commit.message",
		"pull_request_review_comment-created.json .comment.path",
	},
	"SKILL.md": {
		"pull_request-dequeued.json .pull_request.body",
		"pull_request-enqueued.json .pull_request.body",
	},
	"app-logins.md": {
		"pull_request_review-edited.json .changes.body.from",
	},
	"bazel-go-test-events.py": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"bazel-select.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"c1-teardown-proof.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"census.py": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"census.test.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"check-ci-filters.test.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"check-workflow-files.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"ci-bazel-jobs.test.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"ci.md": {
		"pull_request-edited.json .pull_request.labels[4].description",
		"pull_request-edited.json .pull_request.labels[5].description",
		"pull_request-edited.json .pull_request.labels[6].description",
		"pull_request-edited.json .pull_request.labels[7].description",
		"pull_request-edited.json .pull_request.labels[8].description",
		"pull_request-edited.json .pull_request.labels[10].description",
		"pull_request-edited.json .pull_request.labels[11].description",
		"pull_request-edited.json .pull_request.labels[12].description",
		"pull_request-edited.json .pull_request.labels[13].description",
	},
	"citations.py": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"cost.py": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"cost.test.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"coverage-list.py": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"coverage-list.test.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"database-cost.md": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"database-users.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"database-users.test.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"forced-order.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"go-cpu-exec.py": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"go-cpu.test.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"go-test-step-expansion.test.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"pg-service-readings.py": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"postgres-roundtrips.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"record.py": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"record.test.sh": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"search-baseline-5f38fc74.md": {
		"pull_request-edited.json .pull_request.body",
		"pull_request-edited.json .changes.body.from",
	},
	"testing.md": {
		"pull_request_review-edited.json .review.body",
		"pull_request_review-edited.json .changes.body.from",
	},
	"workflow.md": {
		"pull_request_review-edited.json .pull_request.body",
	},
}

// bareHost answers the host that a name dottedNameRE matched holds, or "" when it holds none. A
// name that equals a token of hostExemptions, whole and as written, holds none. Any other name is
// converted as a resolver converts a name before it looks it up: idna.Lookup's ToASCII, with each
// `\.` read as `.`, maps letter case and the three IDNA dots and writes a label in another script
// as xn--<punycode>, so evil.рф is read as evil.xn--p1ai. A name it cannot convert, such as one
// with a label whose third and fourth characters are `--`, is answered whole: the scan cannot
// judge its suffix, so it refuses it. Otherwise the host is the name as the text writes it, its
// own separators kept, through its last label but its first whose converted label is a
// top-level domain (topLevelDomain), so a name that runs on past a top-level domain, such as
// github.com.x, is still read up to it.
func bareHost(name string) string {
	if _, ok := hostExemptions[name]; ok {
		return ""
	}
	ascii, err := idna.Lookup.ToASCII(strings.ReplaceAll(name, `\.`, "."))
	labels := strings.Split(ascii, ".")
	seps := labelSepRE.FindAllStringIndex(name, -1)
	// A conversion that made or dropped a dot would leave a converted label no label of the name
	// matches, so that name is answered whole too.
	if err != nil || len(labels) != len(seps)+1 {
		return name
	}
	end := len(name)
	for i := len(seps) - 1; i >= 0; i-- {
		if topLevelDomain(labels[i+1]) {
			return name[:end]
		}
		end = seps[i][0]
	}
	return ""
}

// topLevelDomain reports whether label, a label as idna.Lookup's ToASCII writes it (in lower case,
// a label in another script as xn--<punycode>), is a top-level domain in the public suffix list's
// ICANN section, or internal or local, which name private networks and which the list does not
// hold. It looks up "x.<label>" because eight ccTLDs are listed only as a "*.<tld>" rule, which a
// bare label does not match, and it looks up the label alone, so a private-section suffix cannot
// decide (internal/weborigin's tldOnPublicSuffixList reads a top-level domain the same way).
func topLevelDomain(label string) bool {
	if label == "internal" || label == "local" {
		return true
	}
	_, icann := publicsuffix.PublicSuffix("x." + label)
	return icann
}

// scan answers each finding in the payload named name, one line each, as
// <name>: <field>: <what>.
func scan(name string, doc any) []string {
	findings := scanFields(doc)
	for i, f := range findings {
		findings[i] = name + ": " + f
	}
	return findings
}

// scanFields answers each finding in a JSON value, one line each, as <field>: <what>, the field
// its jq path: the lines the scan command prints.
func scanFields(doc any) []string {
	var findings []string
	found := func(path, what string) {
		findings = append(findings, path+": "+what)
	}
	// shown is " (value)" for a finding that names its value, or nothing where the value is
	// shaped as a credential or holds URL userinfo: its own finding already names its kind.
	shown := func(value string) string {
		if userinfoRE.MatchString(value) {
			return ""
		}
		for _, shape := range tokenShapes {
			if shape.re.MatchString(value) {
				return ""
			}
		}
		return " (" + value + ")"
	}
	walkStrings(doc, "", func(path, key, s string) {
		if (key == "login" || key == "username") && s != "" && !scrubbedLoginRE.MatchString(s) {
			found(path, "a login the scrub did not write"+shown(s))
		}
		for _, shape := range tokenShapes {
			if shape.re.MatchString(s) {
				found(path, shape.kind)
			}
		}
		if userinfo := userinfoRE.FindAllString(s, -1); len(userinfo) != 0 {
			for _, value := range userinfo {
				if value != "ssh://git@" {
					found(path, "a URL that carries userinfo")
				}
			}
			s = userinfoRE.ReplaceAllString(s, "${1}git@")
		}
		for _, m := range authorityRE.FindAllStringSubmatchIndex(s, -1) {
			// The text from the start of the authority to the end of the string.
			from := s[m[2]:]
			host := urlHost(s[m[2]:m[3]])
			start := hostStartRE.FindString(from)
			switch {
			case host == "":
				// An empty authority, as in file:///x, holds no host.
			case !strings.EqualFold(host, testHost):
				found(path, fmt.Sprintf("a host other than %s%s", testHost, shown(host)))
			case start == "" || !followRE.MatchString(from[len(start):]):
				found(path, fmt.Sprintf("a host other than %s%s", testHost, shown(hostRun(from))))
			}
		}
		rest := urlRE.ReplaceAllString(s, " ")
		for _, m := range emailRE.FindAllStringSubmatchIndex(s, -1) {
			local, host, after := s[m[2]:m[3]], s[m[4]:m[5]], s[m[5]:]
			if !strings.EqualFold(host, testHost) {
				found(path, fmt.Sprintf("a host other than %s%s", testHost, shown(host)))
			} else if !followRE.MatchString(after) && !(gitUserRE.MatchString(local) && gitPathRE.MatchString(after)) {
				found(path, fmt.Sprintf("a host other than %s%s", testHost, shown(hostRun(s[m[4]:]))))
			}
			if !scrubbedLoginRE.MatchString(local) && !gitUserRE.MatchString(local) {
				found(path, "a login the scrub did not write"+shown(local))
			}
		}
		rest = emailRE.ReplaceAllString(rest, " ")
		for _, m := range dottedNameRE.FindAllStringSubmatch(rest, -1) {
			if host := bareHost(m[1]); host != "" {
				found(path, fmt.Sprintf("a host other than %s%s", testHost, shown(host)))
			}
		}
		for _, m := range ipv4RE.FindAllStringSubmatch(rest, -1) {
			found(path, fmt.Sprintf("a host other than %s%s", testHost, shown(m[1])))
		}
		for _, m := range mentionRE.FindAllStringSubmatch(rest, -1) {
			if m[2] == "" && !scrubbedLoginRE.MatchString(m[1]) {
				found(path, "a login the scrub did not write"+shown("@"+m[1]))
			}
		}
	})
	return findings
}

// sentenceEnd is the punctuation that can follow a pathless URL in prose, which urlHost drops
// from the end of an authority. It holds no ], so an IPv6 literal keeps its brackets.
const sentenceEnd = ".,;:!)'*"

// closing is the punctuation that can close a URL in prose or markdown: a sentence's, a closing
// parenthesis, bracket or angle bracket, a code span's backtick, emphasis and a quote. A run of
// it may follow example.invalid when whitespace or the end of the text follows the run.
const closing = ".,:;)]>`*'\"!?"

// hostRun is the name a URL whose host runs on past example.invalid is refused by. from is the
// text from the start of the URL's authority; the name is the text from the start of its host,
// after the git@ the userinfo mask writes, up to its first path, query or fragment or
// whitespace, with whatever punctuation runs on past example.invalid kept, so the refusal shows
// what follows it.
func hostRun(from string) string {
	run := strings.TrimPrefix(from, "git@")
	if i := strings.IndexAny(run, "/?#\t\n\f\r "); i >= 0 {
		run = run[:i]
	}
	return run
}

// urlHost is the host of an authority that authorityRE matched: its trailing sentence
// punctuation and its userinfo through the last @ taken off, then the address inside an IPv6
// literal's brackets, or the rest without a :<port> whose port is all digits, an empty one
// included. A parser reads no other text after a colon as a port, so example.invalid:evil.com
// and example.invalid:8443.evil.com stay whole.
func urlHost(authority string) string {
	authority = strings.TrimRight(authority, sentenceEnd)
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		authority = authority[i+1:]
	}
	if strings.HasPrefix(authority, "[") {
		if i := strings.Index(authority, "]"); i >= 0 {
			return authority[1:i]
		}
	}
	if i := strings.LastIndex(authority, ":"); i >= 0 && strings.Trim(authority[i+1:], "0123456789") == "" {
		authority = authority[:i]
	}
	return authority
}
