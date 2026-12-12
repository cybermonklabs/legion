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
// the field and the host.
func TestTheGeneratorRefusesARealHost(t *testing.T) {
	t.Parallel()
	refuses(t, []plant{
		{name: "a URL's host", file: "check_run-created.json", old: "https://example.invalid/", new: "https://api.github.com/", names: []string{"api.github.com", ".check_run"}},
		{name: "an email's host", file: "workflow_run-requested.json", old: "scrubbed-login-3@example.invalid", new: "scrubbed-login-3@github.com", names: []string{"github.com", ".workflow_run.head_commit"}},
		{name: "a bot noreply email's host", file: "check_run-created.json", old: `"text": null`, new: `"text": "1000001+example[bot]@users.noreply.github.com"`, names: []string{"users.noreply.github.com", "1000001+example[bot]", ".check_run.output.text"}},
		{name: "a host in a text", file: "issue_comment-created.json", old: "You are totally right!", new: "You are totally right! See github.com/docs.", names: []string{"github.com", ".comment.body"}},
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
// that holds an @, is never printed either.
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
		{name: "a URL's password in a login field", file: "check_run-created.json", old: `"login": "scrubbed-login-1"`, new: `"login": "https://` + user("login") + `:` + password + `@example.invalid/x"`, names: login, never: []string{user("login"), password}},
		{name: "a URL's punctuated password in a login field", file: "check_run-created.json", old: `"login": "scrubbed-login-1"`, new: `"login": "https://` + user("punct") + `:` + password + `),;'tail@example.invalid/x"`, names: login, never: []string{user("punct"), password}},
	})
}

// The scrub's URLs in text pass the scan: in parentheses, brackets or backticks, or followed by a
// comma, a semicolon or a sentence's period. So do its SSH URLs and git addresses.
func TestTheScanPassesTheScrubsURLsInText(t *testing.T) {
	t.Parallel()
	doc, err := decodeJSON([]byte(`{"text":"See (https://example.invalid), then https://example.invalid; and https://example.invalid, too",` +
		`"sentence":"See https://example.invalid. Use ` + "`https://example.invalid`" + ` now","link":"[https://example.invalid]",` +
		`"ssh":"ssh://git@example.invalid:22/o/r.git","git":"git@example.invalid:o/r"}`))
	if err != nil {
		t.Fatal(err)
	}
	if findings := scan("scrubbed.json", doc); len(findings) != 0 {
		t.Fatalf("the scrub's URLs fail their safety scan: %v", findings)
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
