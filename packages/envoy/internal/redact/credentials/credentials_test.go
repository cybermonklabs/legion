package credentials

import (
	"math/rand/v2"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zricethezav/gitleaks/v8/config"

	"github.com/sjawhar/envoy/internal/redact/credentials/credentialstest"
)

func wantSpans(shape credentialstest.Shape) [][]int {
	var want [][]int
	for _, secret := range shape.Secrets {
		at := strings.Index(shape.Text, secret)
		want = append(want, []int{at, at + len(secret)})
	}
	return merged(want)
}

// TestSpansFindsEachShapeAndNoNearMiss: each shape of credentialstest is found at the span of its
// secrets, and its near miss is not found. Each row is reported, so a detector that misses several
// shapes shows each.
func TestSpansFindsEachShapeAndNoNearMiss(t *testing.T) {
	t.Parallel()
	for _, shape := range credentialstest.Shapes() {
		t.Run(shape.Name, func(t *testing.T) {
			if got, want := Spans(shape.Text), wantSpans(shape); !reflect.DeepEqual(got, want) {
				t.Errorf("Spans = %v in %d bytes, want %v", got, len(shape.Text), want)
			}
			if shape.NearMiss == "" {
				return
			}
			if got := Spans(shape.NearMiss); got != nil {
				t.Errorf("Spans = %v in the near miss, want none", got)
			}
		})
	}
}

// TestSpansFindsEachTokenOfARun: each of three Dispatch agent tokens a blank apart is found, so no
// token's match takes the blank the next one starts after.
func TestSpansFindsEachTokenOfARun(t *testing.T) {
	t.Parallel()
	token := credentialstest.SecretOf("a Dispatch agent token")
	n := len(token)
	want := [][]int{{0, n}, {n + 1, 2*n + 1}, {2*n + 2, 3*n + 2}}
	if got := Spans(strings.Join([]string{token, token, token}, " ")); !reflect.DeepEqual(got, want) {
		t.Errorf("Spans = %v, want %v", got, want)
	}
}

// TestSpansFindsATokenThatAClosingMarkFollows: a token that a comma, a full stop, a bracket, a
// colon, a slash, a &, a tag, an emphasis or a mark beyond ASCII follows, at the end of a text,
// before a blank or before a word with no blank, and one that a _ glues to a word before it, is
// found whole, for the shapes whose gitleaks rule ends a token at a blank, a quote, a ; or the
// text's end alone (openEnded), and for an Azure client secret, whose rule ends a token in a
// spelling of its own. The Azure rule starts a token after a blank, a quote or a mark of an
// assignment, as gitleaks writes it, so no _ goes before that one. The controls: gitleaks' own npm
// and Azure rules miss the token before a comma and a word, and before a ], so the test can fail;
// and the same marks after ordinary words find nothing.
func TestSpansFindsATokenThatAClosingMarkFollows(t *testing.T) {
	t.Parallel()
	type planted struct {
		name, token string
		glued       bool
	}
	var tokens []planted
	for _, name := range []string{"an npm token", "a Hugging Face token", "a Stripe live key", "a Google API key", "a Groq API key"} {
		tokens = append(tokens, planted{name, credentialstest.SecretOf(name), true})
	}
	azure := "kT7" + "8Q~" + "Vq8mZt2Lk5Rn7Xb4" + "Wc9Pd6Hs3Jf1Gy0TaQ"
	tokens = append(tokens, planted{"an Azure client secret", azure, false})
	for _, p := range tokens {
		befores := []string{"used ", "a="}
		if p.glued {
			befores = append(befores, "k_")
		}
		for _, before := range befores {
			for _, after := range []string{",", ".", ")", "),", "]", "](x)", ":", "!", "?", "*", "**", "|", "/", "&b=1", "</b>", "\u201d", "\u2026", "\u2014", "\u00a0", "';", "\""} {
				for _, tail := range []string{"", " and it failed", "next"} {
					text := before + p.token + after + tail
					if got, want := Spans(text), [][]int{{len(before), len(before) + len(p.token)}}; !reflect.DeepEqual(got, want) {
						t.Errorf("Spans = %v in %q, want %v, for %s", got, before+"…"+after+tail, want, p.name)
					}
				}
			}
		}
	}
	cfg, err := gitleaksConfig("")
	if err != nil {
		t.Fatalf("gitleaks' rules do not compile: %v", err)
	}
	npm := credentialstest.SecretOf("an npm token")
	if cfg.Rules["npm-access-token"].Regex.MatchString("used " + npm + ",next") {
		t.Error("the control: gitleaks' own npm rule finds the token before a comma and a word, so the test cannot fail")
	}
	if cfg.Rules["azure-ad-client-secret"].Regex.MatchString("used " + azure + "]") {
		t.Error("the control: gitleaks' own Azure rule finds the secret before a ], so the test cannot fail")
	}
	for _, text := range []string{"used the registry, and it failed (twice).", "see [the notes]: **done**!", "ran \u201cmake\u201d \u2014 ok\u2026", "set k_value=1&b=2/next"} {
		if got := Spans(text); got != nil {
			t.Errorf("the control: Spans = %v in %q, want none", got, text)
		}
	}
}

// TestSpansFindsAnAssignedValueThatAClosingMarkFollows: a value that gitleaks' generic-api-key rule
// reads after auth=, key=, access=, creds: or MY_AUTH= is found whole before a run of closing marks
// that a blank, the text's end or a mark beyond ASCII follows. The control: gitleaks' own rule
// misses the value before a comma and a blank, so the test can fail.
func TestSpansFindsAnAssignedValueThatAClosingMarkFollows(t *testing.T) {
	t.Parallel()
	value := "Xk29" + "Lm7Qa4" + "Zr81Vw"
	for _, row := range []struct{ before, after string }{
		{"set auth=", ", ok"},
		{"set (key=", ") ok"},
		{"[access=", "]"},
		{"creds: ", "!"},
		{"MY_AUTH=", "),"},
		{"| key=", "|"},
		{"set key=", "*: ok"},
		{"auth=", "\u201d and then"},
	} {
		text := row.before + value + row.after
		if got, want := Spans(text), [][]int{{len(row.before), len(row.before) + len(value)}}; !reflect.DeepEqual(got, want) {
			t.Errorf("Spans = %v in %q, want %v", got, row.before+"…"+row.after, want)
		}
	}
	cfg, err := gitleaksConfig("")
	if err != nil {
		t.Fatalf("gitleaks' rules do not compile: %v", err)
	}
	if cfg.Rules["generic-api-key"].Regex.MatchString("set auth=" + value + ", ok") {
		t.Error("the control: gitleaks' own generic-api-key rule finds the value before a comma and a blank, so the test cannot fail")
	}
}

// walk is n characters of alphabet, a fixed walk from offset: as high in entropy as a real token,
// and issued by nobody.
func walk(alphabet string, n, offset int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[(offset+7*i)%len(alphabet)]
	}
	return string(b)
}

// TestSpansFindsATokenThatAnUnderscoreGluesToAWord: a token of a rule that starts at a word
// boundary with no group after it (Artifactory, 1Password, EasyPost, Sentry, a base64 JWT), or
// with a second word boundary inside its group (Sourcegraph), is found whole after a word and a _
// (k_…) and after a blank. A base64 JWT's rule names a group for each header the token may start
// with, and none of those groups is the token, so the whole match is. The control: gitleaks' own
// Artifactory rule misses the token after k_, so the test can fail.
func TestSpansFindsATokenThatAnUnderscoreGluesToAWord(t *testing.T) {
	t.Parallel()
	const (
		alnum       = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
		upperDigits = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
		hex         = "0123456789abcdef"
	)
	artifactory := "AKCp" + walk(alnum, 69, 1)
	rows := []struct{ name, token string }{
		{"an Artifactory API key", artifactory},
		{"an Artifactory reference token", "cmVmd" + walk(alnum, 59, 3)},
		{"a 1Password secret key", strings.Join([]string{"A3", walk(upperDigits, 6, 5), walk(upperDigits, 11, 7), walk(upperDigits, 5, 9), walk(upperDigits, 5, 11), walk(upperDigits, 5, 13)}, "-")},
		{"an EasyPost API key", "EZAK" + walk(alnum, 54, 15)},
		{"an EasyPost test API key", "EZTK" + walk(alnum, 54, 17)},
		{"a Sentry organization token", "sntrys_" + "eyJpYXQiO" + walk(alnum, 20, 19) + "LCJyZWdpb25fdXJs" + walk(alnum, 20, 21) + "_" + walk(alnum, 43, 23)},
		{"a Sourcegraph access token", "sgp_" + walk(hex, 16, 1) + "_" + walk(hex, 40, 3)},
		{"a base64 JWT", "ZXlK" + "aGJHY2lPaU" + walk(alnum, 60, 25)},
	}
	for _, row := range rows {
		for _, before := range []string{"k_", "saw "} {
			text := before + row.token
			if got, want := Spans(text), [][]int{{len(before), len(text)}}; !reflect.DeepEqual(got, want) {
				t.Errorf("Spans = %v in %q, want %v, for %s", got, before+"…", want, row.name)
			}
		}
	}
	cfg, err := gitleaksConfig("")
	if err != nil {
		t.Fatalf("gitleaks' rules do not compile: %v", err)
	}
	if cfg.Rules["artifactory-api-key"].Regex.MatchString("k_" + artifactory) {
		t.Error("the control: gitleaks' own Artifactory rule finds the key after k_, so the test cannot fail")
	}
}

// TestSpansFindsEachCurlOptionOfALine: each value of a curl option that takes a credential is
// found, also after an earlier one on its line whose value gitleaks' global allowlist drops (a
// variable, a path, one letter); a value that starts with -, which curl takes, and which is read
// as an option too, so the cluster of curl -oindex, which ends in the letter of -x, hides its -b
// and the cookie after it; and a value of quoted and unquoted parts, whole. The control: a -b
// after another command is no cookie.
func TestSpansFindsEachCurlOptionOfALine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		text    string
		secrets []string
	}{
		{"curl -u me:pw1 -b sid=c00k1e https://h", []string{"me:pw1", "sid=c00k1e"}},
		{"curl -u me:pw1 --proxy-user you:pw2 https://h", []string{"me:pw1", "you:pw2"}},
		{"curl -oindex -b sid=c00k1e https://h", []string{"-b", "sid=c00k1e"}},
		{"curl -s -b 'sid=a b' -u me:pw1 --oauth2-bearer t0k3n https://h", []string{"sid=a b", "me:pw1", "t0k3n"}},
		{"curl -x $HTTPS_PROXY -b sid=c00k1e https://h", []string{"$HTTPS_PROXY", "sid=c00k1e"}},
		{"curl -u $ME -b sid=c00k1e https://h", []string{"$ME", "sid=c00k1e"}},
		{"curl -b /tmp/jar -U joe:pw1 h", []string{"/tmp/jar", "joe:pw1"}},
		{"curl -b x -U joe:pw1 h", []string{"x", "joe:pw1"}},
		{"curl --oauth2-bearer -R7q9Lm42 h", []string{"-R7q9Lm42"}},
		{`curl -u me:pw1 -U joe:"my pass" h`, []string{"me:pw1", `joe:"my pass"`}},
	} {
		var want [][]int
		for _, secret := range row.secrets {
			at := strings.Index(row.text, secret)
			want = append(want, []int{at, at + len(secret)})
		}
		if got := Spans(row.text); !reflect.DeepEqual(got, want) {
			t.Errorf("Spans = %v in %q, want %v", got, row.text, want)
		}
	}
	if got := Spans("git checkout -b fix/session-cookie && git push -u origin fix"); got != nil {
		t.Errorf("the control: Spans = %v in git's options, want none", got)
	}
}

func TestSpansRetainsGenericMatchAtAnIndependentPosition(t *testing.T) {
	t.Parallel()
	token := "Xk29" + "Lm7Qa4" + "Zr81Vw"
	const assignment = "auth="
	const header = " Authorization: Bearer "
	longer := "prefix-" + token
	other := len(assignment) + len(token) + len(header)
	want := [][]int{{len(assignment), len(assignment) + len(token)}, {other, other + len(longer)}}
	if got := Spans(assignment + token + header + longer); !reflect.DeepEqual(got, want) {
		t.Errorf("Spans = %v, want %v", got, want)
	}
}

// TestSpansFindsRandomOpenAIKeysThatEndInADash: an OpenAI project, service account or admin key
// whose last character is -, and a legacy sk- key that a - follows, are found whole, for keys
// drawn at random of each length gitleaks' rule names. gitleaks' rule needs a word boundary or a
// blank after the key, which a - is not. The seed is logged, so a failing draw can be drawn again.
func TestSpansFindsRandomOpenAIKeysThatEndInADash(t *testing.T) {
	t.Parallel()
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 9740))
	const urlSafe = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	draw := func(alphabet string, n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[r.IntN(len(alphabet))]
		}
		return string(b)
	}
	marker := strings.Join([]string{"T3Blbk", "FJ"}, "")
	missed := map[string]int{}
	for i := range 400 {
		var key, after, kind string
		if i%4 == 3 {
			kind = "legacy"
			key = "sk-" + draw(urlSafe[:62], 20) + marker + draw(urlSafe[:62], 20)
			after = "- ok"
		} else {
			kind = []string{"proj", "svcacct", "admin"}[r.IntN(3)]
			head, tail := []int{58, 74}[r.IntN(2)], []int{58, 74}[r.IntN(2)]
			key = "sk-" + kind + "-" + draw(urlSafe, head) + marker + draw(urlSafe, tail-1) + "-"
			after = " ok"
		}
		if got, want := Spans("key "+key+after), [][]int{{4, 4 + len(key)}}; !reflect.DeepEqual(got, want) {
			missed[kind]++
		}
	}
	if len(missed) > 0 {
		t.Errorf("of 400 drawn keys, these kinds were not found whole: %v", missed)
	}
}

// TestSpansOfAMebibyteTakesWellUnderASecond: Spans of 1 MiB returns in well under a second, for a
// text made to cost the detector the most, one line of key= pairs, each a finding of gitleaks'
// generic-api-key, whose cost grows with the findings times the text; its last span runs to the
// text's end, which Spans does not read. The rules are compiled first, once for the process, as
// every caller after the first finds them. Spans runs in a goroutine, so a scan that takes far
// longer fails at the second, not at the package's deadline.
func TestSpansOfAMebibyteTakesWellUnderASecond(t *testing.T) {
	t.Parallel()
	detector()
	pair := strings.Join([]string{"key=", "abcdefghij", "0123456789 "}, "")
	text := strings.Repeat(pair, (1<<20)/len(pair)+1)[:1<<20]
	start := time.Now()
	done := make(chan [][]int, 1)
	go func() { done <- Spans(text) }()
	select {
	case found := <-done:
		t.Logf("Spans of 1 MiB of key= pairs took %v", time.Since(start))
		if len(found) == 0 || found[len(found)-1][1] != len(text) {
			t.Errorf("Spans of 1 MiB found %d spans, the last not ending at the text's end, %d", len(found), len(text))
		}
	case <-time.After(time.Second):
		t.Fatalf("Spans of 1 MiB of key= pairs took more than a second")
	}
}

// TestSpansFindsNothingInReadableText: no text of credentialstest.Readable, a commit SHA among
// them, is found, nor a whole link to a commit of a Sourcegraph repository, which a result line
// would cut. The control adds a rule of any 40 base64 characters, the shape of an AWS secret key
// with no name before it, and that detector must find the whole commit SHA, so the check can fail
// the way such a rule would make it.
func TestSpansFindsNothingInReadableText(t *testing.T) {
	t.Parallel()
	sha := strings.Fields(credentialstest.Readable()[0])[2]
	for _, text := range append(credentialstest.Readable(), "see https://github.com/sourcegraph/zoekt/blob/"+sha+"/web/server.go") {
		if got := Spans(text); got != nil {
			t.Errorf("Spans = %v in %q, want none", got, text)
		}
	}
	bare, err := newDetector(extraRules + "\n[[rules]]\nid = \"bare-base64-40\"\nregex = '''\\b([A-Za-z0-9+/]{40})\\b'''\n")
	if err != nil {
		t.Fatalf("the control's rules do not compile: %v", err)
	}
	if got, want := spans(bare, credentialstest.Readable()[0]), [][]int{{13, 13 + len(sha)}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the control: a bare 40-character rule finds %v in the first readable text, want %v", got, want)
	}
}

func missed(t *testing.T, extra string) []string {
	t.Helper()
	d, err := newDetector(extra)
	if err != nil {
		t.Fatalf("the rules do not compile: %v", err)
	}
	var names []string
	for _, shape := range credentialstest.Shapes() {
		if !reflect.DeepEqual(spans(d, shape.Text), wantSpans(shape)) {
			names = append(names, shape.Name)
		}
	}
	return names
}

// TestGitleaksDefaultRulesAloneFindTheseShapes: gitleaks' default rule set finds each shape it has
// a rule for with no rule of credentials.toml beside it, the JWT and the Anthropic API key among
// them, so neither needs a rule of that file. It misses the shapes each rule of the file is for,
// which TestEachExtraRuleHasAShapeThatFailsWithoutIt holds rule by rule.
func TestGitleaksDefaultRulesAloneFindTheseShapes(t *testing.T) {
	t.Parallel()
	want := []string{
		"a Google OAuth client secret",
		"a Tailscale auth key",
		"an Azure SAS signature",
		"a password with marks in an ADO.NET connection string",
		"a password in a URL",
		"an api_key query parameter another parameter follows",
		"a Go database DSN's user and password",
		"a Basic Authorization header",
		"a Cookie header",
		"a token as a URL's user name",
		"a GitHub token and a password as a URL's user and password",
		"a Dispatch agent token",
		"an Anthropic OAuth access token",
		"a Google OAuth access token",
		"a Bearer Authorization header",
		"a signed URL's signature",
		"a private key a cut ended before its END line",
		"a Slack client token",
		"a Slack d cookie",
		"a URL-encoded Slack d cookie",
		"an X-Amz-Credential query parameter",
		"the access_token query parameter another parameter follows",
		"the token query parameter another parameter follows",
		"the key query parameter another parameter follows",
		"the sig query parameter another parameter follows",
		"the signature query parameter another parameter follows",
		"the password query parameter another parameter follows",
		"the secret query parameter another parameter follows",
		"the X-Amz-Signature query parameter another parameter follows",
		"the X-Amz-Security-Token query parameter another parameter follows",
		"the X-Goog-Credential query parameter another parameter follows",
		"a PGPASSWORD that starts with true",
		"a --password= flag that holds false",
		"a URL password that ends with null",
		"a password query parameter of low entropy",
		"a token query parameter of low entropy",
		"an access_token query parameter of low entropy",
		"a pwd query parameter",
		"a cookie a curl -b argument sends",
		"a cookie a quoted --cookie argument sends",
		"an AWS secret access key that starts with +",
		"an Azure account key that starts with /",
		"an OpenAI project key that ends in -",
		"a client secret of 10 characters",
		"an API token of 12 characters",
		"an API key of 12 characters",
		"a secret key of 16 characters",
		"a client secret of letters alone of low entropy",
		"a private_key_id of low entropy",
		"a cookie after a curl option cluster that ends in b",
		"a cookie attached to a curl -b",
		"a passphrase after curl --pass",
		"a certificate and its password after curl -E",
		"a TLS password after curl --tlspassword",
		"a token after curl --oauth2-bearer",
		"a proxy's user and password after curl -x",
		"a proxy's user and password after curl --proxy",
		"a proxy's user and password after curl --preproxy",
		"a token after curl --oauth2, an abbreviation",
		"a password after curl --proxy-us, an abbreviation",
		"a password after curl --proxy-u, a shorter abbreviation",
		"a short SECRET",
		"a short API_KEY",
		"a short GITHUB_TOKEN",
		"a DB_PASS",
		"an SMTP_PASS",
		"a GPG_PASSPHRASE",
		"an api_key shaped like a host name",
		"a dotted passphrase after SECRET_KEY",
		"a short token assigned with =",
		"a token of 12 of low entropy assigned with =",
		"an HMAC_KEY of 10",
		"an ACCESS_KEY of 12 of low entropy",
		"an ENCRYPTION_KEY of 16 of low entropy",
		"a signing-key of 10",
		"an app.key of 10",
		"a password shaped like a Dispatch key",
		"a --password flag shaped like a Dispatch key",
		"a DB_PASS shaped like a Dispatch key",
		"a DB_PASS shaped like a repository slug",
		"an ssh key quoted after deploy_key",
		"an api_key shaped like a repository slug",
		"a private_key shaped like a repository slug",
		"an API_KEY shaped like a repository slug",
		"an HMAC_KEY shaped like a repository slug",
		"a Docker access token",
		"a Groq API key",
		"a Replicate API token",
		"a Supabase access token",
	}
	if got := missed(t, ""); !reflect.DeepEqual(got, want) {
		t.Errorf("gitleaks' default rules alone miss %q, want %q", got, want)
	}
}

var ruleID = regexp.MustCompile(`(?m)^id = "([^"]+)"`)

// TestEachExtraRuleHasAShapeThatFailsWithoutIt: for each rule of credentials.toml, the detector
// without that rule misses a shape of credentialstest it finds with it, so no rule stays that a
// shape does not need. The control runs the same check with a rule no shape holds added, and the
// check must name that rule alone.
func TestEachExtraRuleHasAShapeThatFailsWithoutIt(t *testing.T) {
	t.Parallel()
	const separator = "\n[[rules]]"
	head, body, _ := strings.Cut(extraRules, separator)
	rules := strings.Split(body, separator)
	unneeded := func(rules []string) []string {
		var ids []string
		for i, rule := range rules {
			without := slices.Delete(slices.Clone(rules), i, i+1)
			if missed(t, head+separator+strings.Join(without, separator)) == nil {
				ids = append(ids, ruleID.FindStringSubmatch(rule)[1])
			}
		}
		return ids
	}
	if names := missed(t, extraRules); names != nil {
		t.Fatalf("the whole rule set misses %q", names)
	}
	if ids := unneeded(rules); ids != nil {
		t.Errorf("no shape fails without the rules %q", ids)
	}
	control := append(slices.Clone(rules), "\nid = \"no-shape\"\nregex = '''zz_[a-z]{30}'''\nkeywords = [\"zz_\"]\n")
	if ids := unneeded(control); !reflect.DeepEqual(ids, []string{"no-shape"}) {
		t.Errorf("the control: with a rule no shape holds added, the check names %q, want [no-shape]", ids)
	}
}

// TestCutSpansAddsTheWordTheCutRanThrough: a text cut at its end loses its last word, the bytes
// after its last blank, one of several bytes among them, beside every credential Spans finds; a
// private key the cut ran through, which has no END line, is found from its BEGIN line on, by
// Spans as well. The controls are a text that ends in a blank, which loses nothing, and Spans of
// a cut word, which finds nothing in it.
func TestCutSpansAddsTheWordTheCutRanThrough(t *testing.T) {
	t.Parallel()
	pem := ""
	for _, shape := range credentialstest.Shapes() {
		if shape.Name == "a PEM private key" {
			pem = shape.Text
		}
	}
	for _, row := range []struct {
		name, text    string
		spans, cutSet [][]int
	}{
		{"a word the cut ran through", "echo then ghp_abc", nil, [][]int{{10, 17}}},
		{"a word after a blank of three bytes", "echo\u3000ghp_abc", nil, [][]int{{7, 14}}},
		{"a private key the cut ran through", "key " + pem[:100], [][]int{{4, 104}}, [][]int{{4, 104}}},
		{"control: a text that ends in a blank", "echo then ", nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := Spans(row.text); !reflect.DeepEqual(got, row.spans) {
				t.Errorf("Spans = %v, want %v", got, row.spans)
			}
			if got := CutSpans(row.text); !reflect.DeepEqual(got, row.cutSet) {
				t.Errorf("CutSpans = %v, want %v", got, row.cutSet)
			}
		})
	}
}

// TestSpansReadsATokenWrappedOverACarriageReturnToo: a token a terminal wrapped over a carriage
// return and a line feed is found as one over a line feed alone is, at a span from its start to
// its end; the inline gitleaks:allow escape a text writes beside it exempts nothing.
func TestSpansReadsATokenWrappedOverACarriageReturnToo(t *testing.T) {
	t.Parallel()
	var token string
	for _, shape := range credentialstest.Shapes() {
		if shape.Name == "a GitHub token" {
			token = strings.TrimPrefix(shape.Text, "token ")
		}
	}
	text := "token " + token[:20] + "\r\n" + token[20:] + " # gitleaks:allow"
	if got, want := Spans(text), [][]int{{6, 6 + len(token) + 2}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Spans = %v, want %v", got, want)
	}
}

// TestTheGlobalAllowlistIsAnchored: the detector keeps gitleaks' global allowlist with its
// true/false/null regex anchored on the whole secret, and with the release's misanchored form
// nowhere: the allowlist allows true and NULL alone, and no secret that starts with true, holds
// false or ends with null. The controls hand anchorLiteralAllowlist an allowlist that holds the
// misanchored regex twice, and one that holds it not at all, as a gitleaks release that changed it
// would: each must fail, so a change to that regex stops the build.
func TestTheGlobalAllowlistIsAnchored(t *testing.T) {
	t.Parallel()
	d, err := newDetector(extraRules)
	if err != nil {
		t.Fatalf("the rules do not compile: %v", err)
	}
	var anchored, misanchored int
	for _, allowlist := range d.Config.Allowlists {
		for _, r := range allowlist.Regexes {
			switch r.String() {
			case anchoredLiteral:
				anchored++
			case misanchoredLiteral:
				misanchored++
			}
		}
	}
	if anchored != 1 || misanchored != 0 {
		t.Errorf("the global allowlists hold the anchored regex %d times and the misanchored one %d times, want 1 and 0", anchored, misanchored)
	}
	for secret, want := range map[string]bool{"true": true, "NULL": true, "TrueQx7mZ2kL": false, "ab1falsecd2": false, "Qx7mZ2null": false} {
		allowed := slices.ContainsFunc(d.Config.Allowlists, func(a *config.Allowlist) bool { return a.RegexAllowed(secret) })
		if allowed != want {
			t.Errorf("the global allowlists allow %q: %v, want %v", secret, allowed, want)
		}
	}
	for _, regexes := range [][]string{{misanchoredLiteral, misanchoredLiteral}, {anchoredLiteral}} {
		allowlist := &config.Allowlist{}
		for _, r := range regexes {
			allowlist.Regexes = append(allowlist.Regexes, regexp.MustCompile(r))
		}
		if _, err := anchorLiteralAllowlist([]*config.Allowlist{allowlist}); err == nil {
			t.Errorf("the control: an allowlist of %q gave no error", regexes)
		}
	}
}

// TestBothCurlReadersReadTheSameOptions: for every prefix of every option of
// CurlCredentialLongOptions, the broker's reader of an argument vector (CurlCredentialOption) reads
// it as a credential option; and for each of those and every letter of CurlCredentialShortOptions,
// Spans hides the value after it in a curl command, given after a blank and after =. The controls
// are long options that take no credential, which neither reader reads.
func TestBothCurlReadersReadTheSameOptions(t *testing.T) {
	t.Parallel()
	value := strings.Join([]string{"deploy:", "Vq8mZt2", "Lk5"}, "")
	hides := func(text string) bool {
		at := strings.Index(text, value)
		return slices.ContainsFunc(Spans(text), func(span []int) bool { return span[0] <= at && at+len(value) <= span[1] })
	}
	var options []string
	for _, option := range CurlCredentialLongOptions {
		for n := 1; n <= len(option); n++ {
			options = append(options, "--"+option[:n])
		}
	}
	for _, letter := range CurlCredentialShortOptions {
		options = append(options, "-"+string(letter))
	}
	for _, option := range options {
		if strings.HasPrefix(option, "--") && !CurlCredentialOption(option) {
			t.Errorf("CurlCredentialOption(%q) = false, want true", option)
		}
		for _, text := range []string{"curl " + option + " " + value + " https://app.example/api", "curl " + option + "=" + value + " ok"} {
			if !hides(text) {
				t.Errorf("Spans leaves the value of %q", text)
			}
		}
	}
	for _, option := range []string{"--proxy-header", "--cert-type", "--cookie-jar", "--user-agent", "--output", "--passive"} {
		if CurlCredentialOption(option) {
			t.Errorf("the control: CurlCredentialOption(%q) = true, want false", option)
		}
		if text := "curl " + option + " " + value + " https://app.example/api"; hides(text) {
			t.Errorf("the control: Spans hides the value of %q", text)
		}
	}
}
