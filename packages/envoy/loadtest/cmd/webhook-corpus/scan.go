package main

import (
	"fmt"
	"regexp"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

var (
	authorityRE     = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://((?:git@)?(?:\[[^\]\s]*\](?::[0-9]+)?|[^/?#\s"<>\[\]` + "`" + `{}|\\^]*))`)
	followRE        = regexp.MustCompile(`^(?::[0-9]*)?(?:[/?#]|\]\(|[` + regexp.QuoteMeta(closing) + `]*(?:\s|$))`)
	gitPathRE       = regexp.MustCompile(`^:[A-Za-z0-9~/]`)
	hostStartRE     = regexp.MustCompile(`^(?:git@)?(?i:` + regexp.QuoteMeta(testHost) + `)`)
	urlRE           = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://((?:git@)?(?:\[[^\]\s]*\]|[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?)(?::[0-9]+)?)`)
	userinfoRE      = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/?#\s"<>]*@`)
	emailRE         = regexp.MustCompile(`([A-Za-z0-9._%+-]+(?:\[bot\])?)@([A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)+)`)
	dottedNameRE    = regexp.MustCompile(`((?:` + nameLabel + labelSep + `)+` + nameLabel + `)(?:$|[^\p{L}\p{N}\p{M}-])`)
	labelSepRE      = regexp.MustCompile(labelSep)
	ipv4RE          = regexp.MustCompile(`(?:^|[^0-9.])([0-9]{1,3}(?:\.[0-9]{1,3}){3})(?:$|[^0-9.])`)
	mentionRE       = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.@/-])@([A-Za-z0-9][A-Za-z0-9-]*)(\.[A-Za-z0-9])?`)
	scrubbedLoginRE = regexp.MustCompile(`^scrubbed-login-[0-9]+(\[bot\])?$`)
	gitUserRE       = regexp.MustCompile(`^(git|org-[0-9]+)$`)
)

const (
	nameLabel = `[\p{L}\p{N}](?:[\p{L}\p{N}\p{M}-]*[\p{L}\p{N}\p{M}])?`
	labelSep  = `(?:[.\x{3002}\x{FF0E}\x{FF61}]|\\\.)`
)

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

var hostExemptions = map[string][]string{
	"README.md": {
		"check_suite-completed.json .check_suite.head_commit.message",
		"merge_group-checks_requested.json .merge_group.head_commit.message",
		"pull_request_review_comment-created.json .comment.path",
	},
	"github.run": {
		"suite-full-rerun-136214116973.json .latest.check_runs[].name .all.check_runs[].name",
		"suite-failed-rerun-136210303757.json .latest.check_runs[].name .all.check_runs[].name",
		"suite-partial-rerun-136193127280.json .latest.check_runs[].name .all.check_runs[].name",
		"suite-cancelled-skipped-136221886086.json .latest.check_runs[].name .all.check_runs[].name",
	},
	"gate.sh":         {"legion-workflow_job-completed.json .workflow_job.steps[].name"},
	"host-go.test.sh": {"suite-partial-rerun-136193127280.json .suite.head_commit.message"},
	"test-lib.sh":     {"suite-partial-rerun-136193127280.json .suite.head_commit.message"},
}

func bareHost(name string) string {
	if _, ok := hostExemptions[name]; ok {
		return ""
	}
	ascii, err := idna.Lookup.ToASCII(strings.ReplaceAll(name, `\.`, "."))
	labels := strings.Split(ascii, ".")
	seps := labelSepRE.FindAllStringIndex(name, -1)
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

func topLevelDomain(label string) bool {
	if label == "internal" || label == "local" {
		return true
	}
	_, icann := publicsuffix.PublicSuffix("x." + label)
	return icann
}

func scan(name string, doc any) []string {
	findings := scanFields(doc)
	for i, f := range findings {
		findings[i] = name + ": " + f
	}
	return findings
}

func scanFields(doc any) []string {
	var findings []string
	found := func(path, what string) {
		findings = append(findings, path+": "+what)
	}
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
			from := s[m[2]:]
			host := urlHost(s[m[2]:m[3]])
			start := hostStartRE.FindString(from)
			switch {
			case host == "":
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

const sentenceEnd = ".,;:!)'*"

const closing = ".,:;)]>`*'\"!?"

func hostRun(from string) string {
	run := strings.TrimPrefix(from, "git@")
	if i := strings.IndexAny(run, "/?#\t\n\f\r "); i >= 0 {
		run = run[:i]
	}
	return run
}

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
