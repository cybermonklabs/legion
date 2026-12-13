package main

//ci:reads packages/envoy/scripts/fixtures/github/recorded/** TestTheGitHubPayloadMatchesItsActionLabel reads and plants action fields in copies of the committed GitHub bodies

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// plant is one change to a copy of one input file, and what the refusal must name.
type plant struct {
	name     string
	slack    bool // the file is a Slack body, not a recorded GitHub payload
	file     string
	old, new string
	names    []string // each must be in the refusal
	never    []string // none may be in the refusal
}

// copyDir copies the files of src, which holds no directory, into a new directory.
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

// refuses plants each row in a copy of the inputs and requires the generator to refuse it with
// exit 1, naming what the row names and writing no manifest; with no plant the copy generates.
func refuses(t *testing.T, rows []plant) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			github, slack := copyDir(t, recordedDir), copyDir(t, slackDir)
			dir := github
			if row.slack {
				dir = slack
			}
			path := filepath.Join(dir, row.file)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			planted := bytes.Replace(b, []byte(row.old), []byte(row.new), 1)
			if bytes.Equal(planted, b) {
				t.Fatalf("%s holds no %q to replace", row.file, row.old)
			}
			if err := os.WriteFile(path, planted, 0o600); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(t.TempDir(), "corpus")
			code, stderr := generate("-mix", provisionalMix, "-seed", "1", "-out", out, "-payloads", github, "-slack", slack)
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
			if _, err := os.Stat(filepath.Join(out, manifestName)); !os.IsNotExist(err) {
				t.Errorf("a refused run wrote %s (stat: %v)", manifestName, err)
			}
		})
	}
}

// A host other than example.invalid, in a URL, an email or a text, is refused, naming the file,
// the field and the host. A URL's host is its authority as the scan reads it. A URL, email or git
// address whose host reads as example.invalid is refused when anything follows that host but what
// followRE lists, naming the text that runs on from the host. A name right after a bare @, a `.`
// or a `\.` is a host too. A bare dotted name is a host when its last label is a top-level domain
// or internal or local, and a file name is one unless the exemption list holds it as written, also
// in a URL's path, query or fragment, which the scan reads as text. A label may hold letters of any
// script, and U+3002, U+FF0E and U+FF61 part labels as `.` does: the name is refused as the text
// writes it, judged by its IDNA form, and a name IDNA cannot convert is refused whole.
func TestTheGeneratorRefusesARealHost(t *testing.T) {
	t.Parallel()
	refuses(t, []plant{
		{name: "a URL's host", file: "check_run-created.json", old: "https://example.invalid/", new: "https://api.github.com/", names: []string{"api.github.com", ".check_run"}},
		{name: "an email's host", file: "workflow_run-requested.json", old: "scrubbed-login-3@example.invalid", new: "scrubbed-login-3@github.com", names: []string{"github.com", ".workflow_run.head_commit"}},
		{name: "a bot noreply email's host", file: "check_run-created.json", old: `"text": null`, new: `"text": "1000001+example[bot]@users.noreply.github.com"`, names: []string{"users.noreply.github.com", "1000001+example[bot]", ".check_run.output.text"}},
		{name: "a host in a text", file: "issue_comment-created.json", old: "You are totally right!", new: "You are totally right! See github.com/docs.", names: []string{"github.com", ".comment.body"}},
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

// A string shaped as a credential its issuer marks is refused, naming the file, the field and the
// kind, never the string.
func TestTheGeneratorRefusesATokenShapedString(t *testing.T) {
	t.Parallel()
	slackToken := "xoxb-" + "0000000000-0000000000-plantedplantedplanted"
	githubToken := "ghp_" + strings.Repeat("Pl4nted", 6)
	refuses(t, []plant{
		{name: "a Slack token in a Slack body", slack: true, file: "event_callback.json", old: `"EC123ABC456"`, new: `"` + slackToken + `"`, names: []string{".event_context", "a Slack token"}, never: []string{slackToken}},
		{name: "a GitHub token in a comment", file: "issue_comment-created.json", old: "You are totally right!", new: "You are totally right! " + githubToken, names: []string{".comment.body", "a GitHub token"}, never: []string{githubToken}},
		{name: "a GitHub token as an email's local part", file: "issue_comment-created.json", old: "You are totally right!", new: githubToken + "@example.invalid", names: []string{".comment.body", "a GitHub token"}, never: []string{githubToken}},
		{name: "a GitHub token as a URL's userinfo", file: "issue_comment-created.json", old: "You are totally right!", new: "https://" + githubToken + "@example.invalid/x", names: []string{".comment.body", "a GitHub token", "a URL that carries userinfo"}, never: []string{githubToken}},
	})
}

// A URL that carries userinfo is refused, naming the file, the field and the kind, never the
// URL's user or password. Each row's user is its own, and a user that is an email, or a password
// that holds an @, is never printed either. The host after the userinfo is still judged, after
// punctuation before the @ and in an upper-case URL too.
func TestTheGeneratorRefusesAURLThatCarriesUserinfo(t *testing.T) {
	t.Parallel()
	user := func(row string) string { return "not-a-real-" + "user-" + row }
	password := "not-a-real-" + "password"
	// The part of a password after a raw @ in it, a marker that holds no other marker.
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

// The scrub's URLs in text pass the scan: in parentheses, brackets, angle brackets, quotes or
// backticks, as a markdown autolink, in upper case, with a path, a port or both, or followed by a
// comma, a semicolon, an exclamation mark, a question mark or a sentence's period, a closing
// parenthesis before the period included. So do its SSH URLs and git addresses, README.md, the
// file name the exemption list holds, in a text and in a URL's path, and prose in Chinese, with an
// ideographic full stop between its sentences, or in Russian, with a dotted name, whose last label
// is no top-level domain.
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

// The scan command prints each finding of one body as <field>: <what>, with no file name in
// front, and exits 0 when it finds nothing, 1 when it finds something and 2 on a body that is
// not JSON.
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

// A login the scrub did not write, as a login, an email's local part or a mention, is refused,
// naming the file, the field and the login.
func TestTheGeneratorRefusesAnUnscrubbedLogin(t *testing.T) {
	t.Parallel()
	refuses(t, []plant{
		{name: "a login", file: "check_run-created.json", old: `"login": "scrubbed-login-1"`, new: `"login": "octocat"`, names: []string{"octocat", ".login"}},
		{name: "an email's local part", file: "workflow_run-requested.json", old: "scrubbed-login-3@example.invalid", new: "octocat@example.invalid", names: []string{"octocat", ".workflow_run.head_commit"}},
		{name: "a bot email's local part", file: "check_run-created.json", old: `"text": null`, new: `"text": "1000001+example[bot]@example.invalid"`, names: []string{"1000001+example[bot]", ".check_run.output.text"}},
		{name: "a mention", file: "issue_comment-created.json", old: "You are totally right!", new: "You are totally right, @octocat!", names: []string{"octocat", ".comment.body"}},
	})
}

// The action none requires an absent payload action, not an empty, null or literal none value.
// Every other action label must equal the payload action. The committed sources satisfy both.
func TestTheGitHubPayloadMatchesItsActionLabel(t *testing.T) {
	t.Parallel()
	for _, key := range []pairKey{{"github", "push", "none"}, {"github", "check_run", "created"}} {
		if p, findings, err := loadPayload(generateConfig{payloads: recordedDir}, nil, key); err != nil || p == nil || len(findings) != 0 {
			t.Fatalf("the committed %s: payload %v, error %v, scan %v", key, p, err, findings)
		}
	}
	for _, row := range []struct {
		name, event, action string
		value               any
		remove              bool
		want                string
	}{
		{name: "none is not a payload action", event: "push", action: "none", value: "none", want: "requires no action field"},
		{name: "empty is not an absent action", event: "push", action: "none", value: "", want: "requires no action field"},
		{name: "null is not an absent action", event: "push", action: "none", value: nil, want: "requires no action field"},
		{name: "different action", event: "check_run", action: "created", value: "completed", want: "not created"},
		{name: "missing action", event: "check_run", action: "created", remove: true, want: "not created"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := copyDir(t, recordedDir)
			name := recordedName(row.event, row.action)
			path := filepath.Join(dir, name)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := decodeJSON(b)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case row.remove:
				err = removeField(doc, "action")
			case row.action == "none":
				err = addField(doc, "action", row.value)
			default:
				err = setField(doc, "action", row.value)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, compact(doc), 0o600); err != nil {
				t.Fatal(err)
			}
			key := pairKey{"github", row.event, row.action}
			if p, _, err := loadPayload(generateConfig{payloads: dir}, nil, key); err == nil || p != nil ||
				!strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), row.want) {
				t.Errorf("%s: payload %v, error %v, want a refusal naming %s and %q", key, p, err, name, row.want)
			}
		})
	}
}
