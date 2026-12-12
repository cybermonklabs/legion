package main

import (
	"fmt"
	"regexp"
	"strings"
)

// The scan of an input payload. The corpus holds only scrubbed payloads and padding, so a
// payload holding a host other than example.invalid, a string shaped as a credential or a login
// the scrub did not write is refused, naming the file and the field (scripts/scrub-github-fixture
// says what the scrub writes).
var (
	// The scheme and authority of a URL whose userinfo the scan already read as git@, the
	// authority as a URL parser reads it: an IPv6 literal in brackets with an optional :<port>,
	// or every character up to the path, query or fragment, whitespace, a quote, an angle
	// bracket or a character no authority holds ([, ], a backtick, {, }, |, \ and ^). A parser
	// keeps a comma, a parenthesis, ', ;, % and _ in the host, so this match does too: a host
	// that runs past the scrub's host grammar, such as example.invalid_site.de or
	// example.invalid,github.com, is compared whole. urlHost drops the sentence punctuation that
	// can follow a pathless URL.
	authorityRE = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://((?:git@)?(?:\[[^\]\s]*\](?::[0-9]+)?|[^/?#\s"<>\[\]` + "`" + `{}|\\^]*))`)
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
	// A host outside a URL or an email: a name ending in a suffix the scrub refuses, a name right
	// after a bare @, as in <name>@github.com, included. Emails and git addresses are blanked out
	// of the string before this check, so an @ left in it belongs to none.
	bareHostRE = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9.-])((?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+(?:com|net|org|io|dev|app|ai|co|cloud|me|us|info|biz|edu|gov|xyz|tech|internal|local))(?:$|[^A-Za-z0-9-])`)
	ipv4RE     = regexp.MustCompile(`(?:^|[^0-9.])([0-9]{1,3}(?:\.[0-9]{1,3}){3})(?:$|[^0-9.])`)
	// A mention, @login; one followed by a dot and a letter or digit is a host's.
	mentionRE = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.@/-])@([A-Za-z0-9][A-Za-z0-9-]*)(\.[A-Za-z0-9])?`)
	// The logins the scrub writes: scrubbed-login-<n>, a [bot] suffix kept.
	scrubbedLoginRE = regexp.MustCompile(`^scrubbed-login-[0-9]+(\[bot\])?$`)
	// The users of a git address the scrub keeps: git, and GitHub's org-<digits> of an
	// organization's SSH address.
	gitUserRE = regexp.MustCompile(`^(git|org-[0-9]+)$`)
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

// scan answers each finding in the payload named name, one line each.
func scan(name string, doc any) []string {
	var findings []string
	found := func(path, what string) {
		findings = append(findings, fmt.Sprintf("%s: %s: %s", name, path, what))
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
		for _, m := range authorityRE.FindAllStringSubmatch(s, -1) {
			if host := urlHost(m[1]); host != "" && !strings.EqualFold(host, testHost) {
				found(path, fmt.Sprintf("a host other than %s%s", testHost, shown(host)))
			}
		}
		rest := urlRE.ReplaceAllString(s, " ")
		for _, m := range emailRE.FindAllStringSubmatch(s, -1) {
			if !strings.EqualFold(m[2], testHost) {
				found(path, fmt.Sprintf("a host other than %s%s", testHost, shown(m[2])))
			}
			if local := m[1]; !scrubbedLoginRE.MatchString(local) && !gitUserRE.MatchString(local) {
				found(path, "a login the scrub did not write"+shown(local))
			}
		}
		rest = emailRE.ReplaceAllString(rest, " ")
		for _, m := range bareHostRE.FindAllStringSubmatch(rest, -1) {
			found(path, fmt.Sprintf("a host other than %s%s", testHost, shown(m[1])))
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
