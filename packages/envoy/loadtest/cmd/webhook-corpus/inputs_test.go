package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	recordedDir    = filepath.Join("..", "..", "..", "scripts", "fixtures", "github", "recorded")
	slackDir       = filepath.Join("..", "..", "..", "scripts", "fixtures", "slack")
	provisionalMix = filepath.Join("mix", "provisional-2026-12-07.json")
)

func generate(args ...string) (int, string) {
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"-payloads", recordedDir, "-slack", slackDir, "-schemas", "schemas"}, args...), &stdout, &stderr)
	return code, stderr.String()
}

type plant struct {
	name     string
	slack    bool
	wholeMix bool
	file     string
	old, new string
	names    []string
	never    []string
}

func copyDir(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

func (p plant) in(t *testing.T, github, slack string) {
	t.Helper()
	dir := github
	if p.slack {
		dir = slack
	}
	path := filepath.Join(dir, p.file)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	planted := bytes.Replace(b, []byte(p.old), []byte(p.new), 1)
	if bytes.Equal(planted, b) {
		t.Fatalf("%s holds no %q to replace", p.file, p.old)
	}
	if err := os.WriteFile(path, planted, 0o600); err != nil {
		t.Fatal(err)
	}
}

func mixWith(t *testing.T, change func(*mixFile)) string {
	t.Helper()
	provisional, err := os.ReadFile(provisionalMix)
	if err != nil {
		t.Fatal(err)
	}
	mix, err := parseMix(provisional)
	if err != nil {
		t.Fatal(err)
	}
	change(mix)
	b, err := json.Marshal(mix)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mix.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func directPairsOf(t *testing.T, file string, slack bool) string {
	t.Helper()
	return mixWith(t, func(mix *mixFile) {
		mix.Pairs = slices.DeleteFunc(mix.Pairs, func(p mixPair) bool {
			if slack {
				return p.Route != "slack" || slackBodies[p.Event] != file
			}
			return p.Route != "github" || recordedName(p.Event, p.Action) != file
		})
		if len(mix.Pairs) == 0 {
			t.Fatalf("no pair of %s is recorded in %s", provisionalMix, file)
		}
		for i := range mix.Pairs {
			mix.Pairs[i].Share = 1 / float64(len(mix.Pairs))
		}
	})
}

func requireNoManifest(t *testing.T, out string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(out, manifestName)); !os.IsNotExist(err) {
		t.Errorf("a refused run wrote %s (stat: %v)", manifestName, err)
	}
}

func refuses(t *testing.T, rows []plant) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			github, slack := copyDir(t, recordedDir), copyDir(t, slackDir)
			row.in(t, github, slack)
			mix := provisionalMix
			if !row.wholeMix {
				mix = directPairsOf(t, row.file, row.slack)
			}
			out := filepath.Join(t.TempDir(), "corpus")
			code, stderr := generate("-mix", mix, "-seed", "1", "-out", out, "-payloads", github, "-slack", slack)
			if code != 1 {
				t.Fatalf("exit %d, want 1; stderr:\n%s", code, stderr)
			}
			for _, want := range append([]string{row.file}, row.names...) {
				if !strings.Contains(stderr, want) {
					t.Errorf("the refusal does not name %q:\n%s", want, stderr)
				}
			}
			for _, never := range row.never {
				if strings.Contains(stderr, never) {
					t.Errorf("the refusal prints %q:\n%s", never, stderr)
				}
			}
			requireNoManifest(t, out)
		})
	}
}

func fullDirectory(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kept"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestTheGeneratorRefusesNoScrubbedPayload(t *testing.T) {
	t.Parallel()
	mix := mixWith(t, func(mix *mixFile) {
		mix.Pairs = append(mix.Pairs, mixPair{Route: "slack", Event: "mention", Action: "none"})
	})
	out := fullDirectory(t)
	want := "webhook-corpus: " + out + " holds files already: a corpus is written into a new or empty directory\n"
	if code, stderr := generate("-mix", mix, "-seed", "1", "-out", out); code != 1 || stderr != want {
		t.Fatalf("exit %d, stderr:\n%s\nwant exit 1 for the directory alone, after every scrubbed payload passed:\n%s", code, stderr, want)
	}
}

func TestTheGeneratorNamesEveryRefusedPayloadOfTheMix(t *testing.T) {
	t.Parallel()
	github, slack := copyDir(t, recordedDir), copyDir(t, slackDir)
	for _, row := range []plant{
		{file: "check_run-created.json", old: `"login": "scrubbed-login-1"`, new: `"login": "octocat"`},
		{file: "workflow_run-requested.json", old: "scrubbed-login-3@example.invalid", new: "scrubbed-login-3@workflow-run.example.com"},
		{file: "issue_comment-created.json", old: "You are totally right!", new: "https://not-a-real-" + "user@example.invalid/x"},
		{slack: true, file: "event_callback.json", old: `"EC123ABC456"`, new: `"https://slack.example.com"`},
	} {
		row.in(t, github, slack)
	}
	out := fullDirectory(t)
	code, stderr := generate("-mix", provisionalMix, "-seed", "1", "-out", out, "-payloads", github, "-slack", slack)
	if code != 1 {
		t.Fatalf("exit %d, want 1; stderr:\n%s", code, stderr)
	}
	requireNoManifest(t, out)
	for payload, finding := range map[string]string{
		"check_run-created.json":      "a login the scrub did not write",
		"workflow_run-requested.json": "a host other than example.invalid (workflow-run.example.com)",
		"the derived payload workflow_run-in_progress.json (from workflow_run-requested.json)": "a host other than example.invalid (workflow-run.example.com)",
		"issue_comment-created.json": "a URL that carries userinfo",
		"event_callback.json":        "a host other than example.invalid (slack.example.com)",
	} {
		if !regexp.MustCompile("refused: " + regexp.QuoteMeta(payload) + `: \S+: ` + regexp.QuoteMeta(finding)).MatchString(stderr) {
			t.Errorf("the refusal has no finding %q of %s:\n%s", finding, payload, stderr)
		}
	}
}

func TestTheGeneratorRefusesARealHost(t *testing.T) {
	t.Parallel()
	refuses(t, []plant{
		{name: "a URL's host", file: "check_run-created.json", old: "https://example.invalid/", new: "https://api.github.com/", names: []string{"api.github.com", ".check_run"}},
		{name: "an email's host", file: "workflow_run-requested.json", old: "scrubbed-login-3@example.invalid", new: "scrubbed-login-3@github.com", names: []string{"github.com", ".workflow_run.head_commit"}},
		{name: "a bot noreply email's host", file: "check_run-created.json", old: `"text": null`, new: `"text": "1000001+example[bot]@users.noreply.github.com"`, names: []string{"users.noreply.github.com", "1000001+example[bot]", ".check_run.output.text"}},
		{name: "a host in a text", wholeMix: true, file: "issue_comment-created.json", old: "You are totally right!", new: "You are totally right! See github.com/docs.", names: []string{"github.com", ".comment.body"}},
		{name: "an underscore in a URL's host", file: "issue_comment-created.json", old: "You are totally right!", new: "https://example.invalid_site.de/x", names: []string{".comment.body", "(example.invalid_site.de)"}},
		{name: "a percent-encoded dot in a URL's host", file: "issue_comment-created.json", old: "You are totally right!", new: "https://example.invalid%2Ebar.de/x", names: []string{".comment.body", "(example.invalid%2Ebar.de)"}},
		{name: "a URL's host that starts with a hyphen", file: "issue_comment-created.json", old: "You are totally right!", new: "https://-x.github.com/x", names: []string{".comment.body", "(-x.github.com)"}},
		{name: "a URL's host that starts with a dot", file: "issue_comment-created.json", old: "You are totally right!", new: "https://.github.com/x", names: []string{".comment.body", "(.github.com)"}},
		{name: "a comma inside a URL's host", file: "issue_comment-created.json", old: "You are totally right!", new: "see https://example.invalid,github.com/x", names: []string{".comment.body", "(example.invalid,github.com)"}},
		{name: "a URL's host under example.invalid's name", file: "issue_comment-created.json", old: "You are totally right!", new: "https://example.invalid.example.com/x", names: []string{".comment.body", "(example.invalid.example.com)"}},
		{name: "a URL's IPv4 host", file: "issue_comment-created.json", old: "You are totally right!", new: "https://192.0.2.10/x", names: []string{".comment.body", "(192.0.2.10)"}},
		{name: "a URL's IPv6 host with a port", file: "issue_comment-created.json", old: "You are totally right!", new: "https://[2001:db8::1]:8443/x", names: []string{".comment.body", "(2001:db8::1)"}},
		{name: "a URL's host in parentheses", file: "issue_comment-created.json", old: "You are totally right!", new: "see https://(github.com)/x", names: []string{".comment.body", "(github.com)"}},
		{name: "a URL's host before a sentence's period", file: "issue_comment-created.json", old: "You are totally right!", new: "see https://example.invalid.github.com. now", names: []string{".comment.body", "(example.invalid.github.com)"}},
		{name: "a URL's host before a backtick", file: "issue_comment-created.json", old: "You are totally right!", new: "use `https://api.github.com` now", names: []string{".comment.body", "(api.github.com)"}},
		{name: "a host after a URL's host and a space", file: "issue_comment-created.json", old: "You are totally right!", new: "see https://example.invalid.and github.com/x", names: []string{".comment.body", "(github.com)"}},
		{name: "a host after a URL's colon", file: "issue_comment-created.json", old: "You are totally right!", new: "see https://example.invalid:evil.com/x", names: []string{".comment.body", "(evil.com)", "(example.invalid:evil.com)"}},
		{name: "a host after a URL's port", file: "issue_comment-created.json", old: "You are totally right!", new: "see https://example.invalid:8443.evil.com/x", names: []string{".comment.body", "(example.invalid:8443.evil.com)"}},
		{name: "a host after a bare @", file: "issue_comment-created.json", old: "You are totally right!", new: "write to <name>@github.com or @api.github.com", names: []string{".comment.body", "(github.com)", "(api.github.com)"}},
		{name: "a host after a URL's host and a backtick", file: "issue_comment-created.json", old: "You are totally right!", new: "use `https://example.invalid`.corp.mycompany.com/x", names: []string{".comment.body", "(example.invalid`.corp.mycompany.com)", "(corp.mycompany.com)"}},
		{name: "a host after a URL's host and a ]", file: "issue_comment-created.json", old: "You are totally right!", new: "[https://example.invalid].internal.mycorp.io/y", names: []string{".comment.body", "(example.invalid].internal.mycorp.io)", "(internal.mycorp.io)"}},
		{name: "a host after a URL's host and an escaped dot", file: "issue_comment-created.json", old: "You are totally right!", new: `^https://example.invalid\\.corp-internal\\.mycompany\\.com/`, names: []string{".comment.body", `(example.invalid\.corp-internal\.mycompany\.com)`, `(corp-internal\.mycompany\.com)`}},
		{name: "a host after a URL's host and a |", file: "issue_comment-created.json", old: "You are totally right!", new: "https://example.invalid|corp.example.com/x", names: []string{".comment.body", "(example.invalid|corp.example.com)", "(corp.example.com)"}},
		{name: "a host after a URL's host and a quote", file: "issue_comment-created.json", old: "You are totally right!", new: `https://example.invalid\"s-site.example.com/x`, names: []string{".comment.body", `(example.invalid"s-site.example.com)`, "(s-site.example.com)"}},
		{name: "a host after a URL's port and a }", file: "issue_comment-created.json", old: "You are totally right!", new: "see ssh://git@example.invalid:8443}/x", names: []string{".comment.body", "(example.invalid:8443})"}},
		{name: "a host after an email's host and a }", file: "issue_comment-created.json", old: "You are totally right!", new: "mail scrubbed-login-1@example.invalid}x now", names: []string{".comment.body", "(example.invalid}x)"}},
		{name: "a git address's host that runs on in a -", file: "issue_comment-created.json", old: "You are totally right!", new: "clone git@example.invalid-.corp.mycompany.com now", names: []string{".comment.body", "(example.invalid-.corp.mycompany.com)", "(corp.mycompany.com)"}},
		{name: "a bare host under a country suffix", file: "issue_comment-created.json", old: "You are totally right!", new: "see mycompany.de for details", names: []string{".comment.body", "mycompany.de"}},
		{name: "a www host under a country suffix after a URL", file: "issue_comment-created.json", old: "You are totally right!", new: "see https://example.invalid/x then www.evil.de", names: []string{".comment.body", "evil.de"}},
		{name: "a scheme-relative URL's host under a country suffix", file: "issue_comment-created.json", old: "You are totally right!", new: "//evil.de/x", names: []string{".comment.body", "evil.de"}},
		{name: "a host under a country suffix after a URL and a newline", file: "issue_comment-created.json", old: "You are totally right!", new: `see https://example.invalid/x\n.corp.mycompany.de`, names: []string{".comment.body", "corp.mycompany.de"}},
		{name: "a file name under a public suffix that no exemption names", file: "issue_comment-created.json", old: "You are totally right!", new: "see notes.md", names: []string{".comment.body", "notes.md"}},
		{name: "a file name under a public suffix in a URL's path", file: "issue_comment-created.json", old: "You are totally right!", new: "see https://example.invalid/o/r/blob/main/notes.md", names: []string{".comment.body", "(notes.md)"}},
		{name: "an exempt file name in other letters", file: "issue_comment-created.json", old: "You are totally right!", new: "see README.MD", names: []string{".comment.body", "(README.MD)"}},
		{name: "a file name under an exempt one's suffix", file: "issue_comment-created.json", old: "You are totally right!", new: "see docs.md", names: []string{".comment.body", "(docs.md)"}},
		{name: "a bare host under .internal", file: "issue_comment-created.json", old: "You are totally right!", new: "see build.corp.internal now", names: []string{".comment.body", "(build.corp.internal)"}},
		{name: "a bare host under .local", file: "issue_comment-created.json", old: "You are totally right!", new: "see printer.local now", names: []string{".comment.body", "(printer.local)"}},
		{name: "a bare host under a Cyrillic country code", file: "issue_comment-created.json", old: "You are totally right!", new: "see evil.рф now", names: []string{".comment.body", "(evil.рф)"}},
		{name: "a Cyrillic bare host under a Cyrillic country code", file: "issue_comment-created.json", old: "You are totally right!", new: "see пример.рф", names: []string{".comment.body", "(пример.рф)"}},
		{name: "a bare host under a Chinese country code", file: "issue_comment-created.json", old: "You are totally right!", new: "see evil.中国 now", names: []string{".comment.body", "(evil.中国)"}},
		{name: "a bare host parted by an ideographic full stop", file: "issue_comment-created.json", old: "You are totally right!", new: "see evil。de now", names: []string{".comment.body", "(evil。de)"}},
		{name: "a bare host parted by a fullwidth full stop", file: "issue_comment-created.json", old: "You are totally right!", new: "see evil．de now", names: []string{".comment.body", "(evil．de)"}},
		{name: "a bare host with a Latin letter outside ASCII", file: "issue_comment-created.json", old: "You are totally right!", new: "see bücher.de", names: []string{".comment.body", "(bücher.de)"}, never: []string{"(cher.de)"}},
		{name: "a name IDNA cannot convert, its label ab--cd having -- in its third and fourth places", file: "issue_comment-created.json", old: "You are totally right!", new: "see ab--cd.zz now", names: []string{".comment.body", "(ab--cd.zz)"}},
	})
}

func TestTheGeneratorRefusesATokenShapedString(t *testing.T) {
	t.Parallel()
	slackToken := "xoxb-" + "0000000000-0000000000-plantedplantedplanted"
	githubToken := "ghp_" + strings.Repeat("Pl4nted", 6)
	refuses(t, []plant{
		{name: "a Slack token in a Slack body", slack: true, wholeMix: true, file: "event_callback.json", old: `"EC123ABC456"`, new: `"` + slackToken + `"`, names: []string{".event_context", "a Slack token"}, never: []string{slackToken}},
		{name: "a GitHub token in a comment", file: "issue_comment-created.json", old: "You are totally right!", new: "You are totally right! " + githubToken, names: []string{".comment.body", "a GitHub token"}, never: []string{githubToken}},
		{name: "a GitHub token as an email's local part", file: "issue_comment-created.json", old: "You are totally right!", new: githubToken + "@example.invalid", names: []string{".comment.body", "a GitHub token"}, never: []string{githubToken}},
		{name: "a GitHub token as a URL's userinfo", file: "issue_comment-created.json", old: "You are totally right!", new: "https://" + githubToken + "@example.invalid/x", names: []string{".comment.body", "a GitHub token", "a URL that carries userinfo"}, never: []string{githubToken}},
	})
}

func TestTheGeneratorRefusesAURLThatCarriesUserinfo(t *testing.T) {
	t.Parallel()
	user := func(row string) string { return "not-a-real-" + "user-" + row }
	password := "not-a-real-" + "password"
	tail := "not-a-real-" + "tail"
	body := []string{".comment.body", "a URL that carries userinfo"}
	login := []string{".login", "a login the scrub did not write", "a URL that carries userinfo"}
	refuses(t, []plant{
		{name: "a URL's user", file: "issue_comment-created.json", old: "You are totally right!", new: "https://" + user("alone") + "@example.invalid/x", names: body, never: []string{user("alone")}},
		{name: "a URL's password", file: "issue_comment-created.json", old: "You are totally right!", new: "https://" + user("pair") + ":" + password + "@example.invalid/x", names: body, never: []string{user("pair"), password}},
		{name: "a URL's password with a port", file: "issue_comment-created.json", old: "You are totally right!", new: "https://" + user("port") + ":" + password + "@example.invalid:8443/x", names: body, never: []string{user("port"), password}},
		{name: "a URL's email user", file: "issue_comment-created.json", old: "You are totally right!", new: "https://" + user("email") + "@corp.example:" + password + "@example.invalid/x", names: body, never: []string{user("email"), "corp.example", password}},
		{name: "a URL's password with a raw @", file: "issue_comment-created.json", old: "You are totally right!", new: "https://" + user("rawat") + ":" + password + "@" + tail + "@example.invalid/x", names: body, never: []string{user("rawat"), password, tail}},
		{name: "a URL's punctuated user before a real host", file: "issue_comment-created.json", old: "You are totally right!", new: "see https://" + user("prose") + ");@github.com/x", names: []string{".comment.body", "a URL that carries userinfo", "(github.com)"}, never: []string{user("prose")}},
		{name: "an upper-case URL's password with a port", file: "issue_comment-created.json", old: "You are totally right!", new: "HTTPS://" + user("upper") + ":" + password + "@GITHUB.COM:8443/x", names: []string{".comment.body", "a URL that carries userinfo", "(GITHUB.COM)"}, never: []string{user("upper"), password}},
		{name: "a URL's password in a login field", file: "check_run-created.json", old: `"login": "scrubbed-login-1"`, new: `"login": "https://` + user("login") + `:` + password + `@example.invalid/x"`, names: login, never: []string{user("login"), password}},
		{name: "a URL's punctuated password in a login field", file: "check_run-created.json", old: `"login": "scrubbed-login-1"`, new: `"login": "https://` + user("punct") + `:` + password + `),;'tail@example.invalid/x"`, names: login, never: []string{user("punct"), password}},
	})
}

func TestTheScanPassesTheScrubsURLsInText(t *testing.T) {
	t.Parallel()
	doc, err := decodeJSON([]byte(`{"text":"See (https://example.invalid), then https://example.invalid; and https://example.invalid, too",` +
		`"sentence":"See https://example.invalid. Use ` + "`https://example.invalid`" + ` now","link":"[https://example.invalid]",` +
		`"ssh":"ssh://git@example.invalid:22/o/r.git","git":"git@example.invalid:o/r",` +
		`"cased":"See (https://example.invalid), then https://EXAMPLE.INVALID/x; and https://example.invalid, too.",` +
		`"exclaimed":"Done: https://example.invalid! ok? https://example.invalid:8443.","path":"(https://example.invalid/x)",` +
		`"autolink":"[https://example.invalid](https://example.invalid)",` +
		`"angled":"<https://example.invalid>","quoted":"\"https://example.invalid\"","asked":"https://example.invalid?",` +
		`"closed":"(https://example.invalid).","ported":"https://example.invalid:8443/x",` +
		`"org":"org-1000001@example.invalid:o/r.git","mailto":"see https://example.invalid/o/r/commits?author=scrubbed-login-1@example.invalid.",` +
		`"file":"Update README.md, then README.md.","filepath":"see https://example.invalid/o/r/blob/main/README.md",` +
		`"chinese":"这是测试。这是第二句。","russian":"Откройте файл.текст сейчас."}`))
	if err != nil {
		t.Fatal(err)
	}
	if findings := scan("scrubbed.json", doc); len(findings) != 0 {
		t.Fatalf("the scrub's URLs fail their safety scan: %v", findings)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheScanCommandPrintsTheFindingsOfOneBody(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
		code       int
		stdout     string
	}{
		{name: "a clean body", body: `{"comment":{"body":"see https://example.invalid/x"}}`, code: 0, stdout: ""},
		{name: "a bare host", body: `{"comment":{"body":"see mycompany.de"}}`, code: 1, stdout: ".comment.body: a host other than example.invalid (mycompany.de)\n"},
		{name: "a body that is not JSON", body: `not json`, code: 2, stdout: ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "body.json")
			if err := os.WriteFile(path, []byte(row.body), 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			if code := run([]string{"scan", path}, &stdout, &stderr); code != row.code || stdout.String() != row.stdout {
				t.Errorf("exit %d, stdout %q, want exit %d, stdout %q; stderr:\n%s", code, stdout.String(), row.code, row.stdout, stderr.String())
			}
		})
	}
}

func TestTheGeneratorRefusesAnUnscrubbedLogin(t *testing.T) {
	t.Parallel()
	refuses(t, []plant{
		{name: "a login", file: "check_run-created.json", old: `"login": "scrubbed-login-1"`, new: `"login": "octocat"`, names: []string{"octocat", ".login"}},
		{name: "an email's local part", file: "workflow_run-requested.json", old: "scrubbed-login-3@example.invalid", new: "octocat@example.invalid", names: []string{"octocat", ".workflow_run.head_commit"}},
		{name: "a bot email's local part", file: "check_run-created.json", old: `"text": null`, new: `"text": "1000001+example[bot]@example.invalid"`, names: []string{"1000001+example[bot]", ".check_run.output.text"}},
		{name: "a mention", file: "issue_comment-created.json", old: "You are totally right!", new: "You are totally right, @octocat!", names: []string{"octocat", ".comment.body"}},
	})
}

func TestEachWebhookCorpusCommandsHelpDescribesEachFlagOnStdout(t *testing.T) {
	t.Parallel()
	mix, _, _, _ := mixFlags()
	for _, c := range []struct {
		args  []string
		usage string
		flags *flag.FlagSet
	}{
		{nil, "Usage: webhook-corpus -mix ", generateFlags(new(generateConfig))},
		{[]string{"mix"}, "Usage: webhook-corpus mix ", mix},
		{[]string{"scan"}, "Usage: webhook-corpus scan ", scanFlags()},
	} {
		for _, help := range []string{"-h", "--help"} {
			args := append(slices.Clone(c.args), help)
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != 0 || stderr.Len() != 0 || !strings.HasPrefix(stdout.String(), c.usage) {
				t.Errorf("webhook-corpus %q: exit %d, stdout %q, stderr %q; want exit 0 and the usage on stdout alone", args, code, &stdout, &stderr)
				continue
			}
			header, _, _ := strings.Cut(stdout.String(), "\n  -")
			if _, description, _ := strings.Cut(header, "\n"); strings.TrimSpace(description) == "" {
				t.Errorf("webhook-corpus %q: no description under the first line: %q", args, header)
			}
			stanzas := strings.Split(stdout.String(), "\n  -")[1:]
			c.flags.VisitAll(func(f *flag.Flag) {
				if strings.TrimSpace(f.Usage) == "" {
					t.Errorf("webhook-corpus %q: -%s has no description", args, f.Name)
					return
				}
				_, usage := flag.UnquoteUsage(f)
				want := strings.Join(strings.Fields(usage), " ")
				for _, stanza := range stanzas {
					words := strings.Fields(stanza)
					if len(words) > 0 && words[0] == f.Name && strings.Contains(strings.Join(words[1:], " "), want) {
						return
					}
				}
				t.Errorf("webhook-corpus %q: -%s and its description %q are not in the usage: %q", args, f.Name, usage, &stdout)
			})
		}
	}
}
