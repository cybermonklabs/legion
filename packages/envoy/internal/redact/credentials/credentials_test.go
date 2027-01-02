package credentials

import (
	"maps"
	"math/rand/v2"
	"reflect"
	"regexp"
	"regexp/syntax"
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
// assignment, as gitleaks writes it, so no _ goes before that one. Two Azure client secrets with
// one blank between them are both found, also where the first ends in a -, which is hidden with
// it: the mark after the first is the start the second's rule reads. The controls: gitleaks' own
// npm and Azure rules miss the token before a comma and a word, and before a ], so the test can
// fail; and the same marks after ordinary words find nothing.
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
	azure2 := "pQ2" + "7Q~" + "Lm4Nx8Rv1Ty6Bw3" + "Kd5Fh0Jg2Sz9Cq7Ea"
	second := len("used ") + len(azure) + 1
	if got, want := Spans("used "+azure+" "+azure2), [][]int{{len("used "), second - 1}, {second, second + len(azure2)}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Spans = %v in two Azure client secrets with one blank between them, want %v", got, want)
	}
	dashed := azure2[:len(azure2)-1] + "-"
	after := len("used ") + len(dashed) + 1
	if got, want := Spans("used "+dashed+" "+azure2), [][]int{{len("used "), after - 1}, {after, after + len(azure2)}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Spans = %v in two Azure client secrets, the first ending in -, with one blank between them, want both whole, %v", got, want)
	}
	for _, text := range []string{"used the registry, and it failed (twice).", "see [the notes]: **done**!", "ran \u201cmake\u201d \u2014 ok\u2026", "set k_value=1&b=2/next"} {
		if got := Spans(text); got != nil {
			t.Errorf("the control: Spans = %v in %q, want none", got, text)
		}
	}
}

// TestSpansFindsAnAssignedValueThatAClosingMarkFollows: a value that gitleaks' generic-api-key rule
// reads after auth=, key=, access=, creds: or MY_AUTH= is found whole before a run of closing marks
// that a blank, the text's end or a mark beyond ASCII follows, and before a comma or a &
// (auth=…,mode=fast), which leaves the next assignment to its own finding (auth=…,auth=…). The
// control: gitleaks' own rule misses the value before a comma and a blank, so the test can fail.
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
		{"auth=", ",mode=fast"},
		{"set auth=", "&mode=fast"},
	} {
		text := row.before + value + row.after
		if got, want := Spans(text), [][]int{{len(row.before), len(row.before) + len(value)}}; !reflect.DeepEqual(got, want) {
			t.Errorf("Spans = %v in %q, want %v", got, row.before+"…"+row.after, want)
		}
	}
	other := "Qp61" + "Nb9Hs4" + "Xy38Ct"
	second := len("auth=") + len(value) + len(",auth=")
	if got, want := Spans("auth="+value+",auth="+other), [][]int{{len("auth="), len("auth=") + len(value)}, {second, second + len(other)}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Spans = %v in two assigned values a comma parts, want %v", got, want)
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
// and the cookie after it; a value of quoted and unquoted parts, whole, one with a blank after a
// backslash, which a shell keeps in the word, and one with an escaped quote inside double quotes;
// a cluster that holds a digit or a # (-4b, -sS4u); a value attached to the first letter of a
// cluster that takes one, as curl and the broker's reader of an argument vector read it
// (-u<token>:, whose letters may hold b or x); the options on a line that a \ at the end of a curl
// line continues, with either line break; each --cookie of a line with no curl, after a quoted
// one, at the start of a later line of the text, and whole where its value holds the word curl;
// and the options after a curl that a word runs into, as a writer that deletes line breaks leaves
// a command on the line after a word (DENY, a line break, then curl reads DENYcurl). The controls:
// a -b after another command is no cookie, and neither is a -b on the line after a curl line that
// ends in no \.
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
		{"--cookie 'a=1' --cookie sid=c00k1e", []string{"a=1", "sid=c00k1e"}},
		{"curl -s https://h \\\n--cookie sid=c00k1e", []string{"sid=c00k1e"}},
		{"--cookie sid=a1-curl-z9 https://h", []string{"sid=a1-curl-z9"}},
		{"curl -4b sid=c00k1e https://h", []string{"sid=c00k1e"}},
		{"curl -sS4u me:pw1 https://h", []string{"me:pw1"}},
		{"curl -#u me:pw1 https://h", []string{"me:pw1"}},
		{`curl -b a=1\;\ sid=c00k1e https://h`, []string{`a=1\;\ sid=c00k1e`}},
		{"curl -uTbxQm29Lk4Zr81Vw: https://h", []string{"TbxQm29Lk4Zr81Vw:"}},
		{`curl -b "sid=ab\" TailOfCookie73" https://h`, []string{`sid=ab\" TailOfCookie73`}},
		{"curl \\\n-4b sid=c00k1e https://h", []string{"sid=c00k1e"}},
		{"curl -s \\\r\n-u me:pw1 h", []string{"me:pw1"}},
		{`curl -b "sid=a\" bQ81" https://x.test`, []string{`sid=a\" bQ81`}},
		{`curl -b a=1\;\ sid=Zq81LmPw https://x.test`, []string{`a=1\;\ sid=Zq81LmPw`}},
		{"DENYcurl -u me:pw1 https://h", []string{"me:pw1"}},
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
	if got := Spans("curl -s https://h\n-b sid=c00k1e"); got != nil {
		t.Errorf("the control: Spans = %v in a -b on the line after a curl line that ends in no \\, want none", got)
	}
}

// TestSpansFindsATelegramTokenWhoseColonIsPercentEncoded: a URL may carry the colon of a Telegram
// bot token as %3A, and the token is found whole.
func TestSpansFindsATelegramTokenWhoseColonIsPercentEncoded(t *testing.T) {
	t.Parallel()
	const bot = "GET https://api.telegram.org/bot"
	token := "7304918265" + "%3A" + "AA" + strings.Repeat("Hk3q_", 6) + "Zr8"
	if got, want := Spans(bot+token+"/getMe"), [][]int{{len(bot), len(bot) + len(token)}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Spans = %v in a Telegram token whose colon is %%3A, want %v", got, want)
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

// TestJoinedSpansFindsATokenAWordRunsInto: a writer that deletes line breaks (the broker's
// record.Sanitize) joins a token on its own line to the word before it, so DENY, a line break,
// then a token is stored as DENY and the token with nothing between. For each shape of
// credentialstest whose one secret starts with a letter or a digit and is found standing alone
// (Spans of the secret covers it, so no words before it are needed), Spans and JoinedSpans
// together find the secret whole after DENY. The controls: Spans alone misses a Stripe live key
// and an OpenAI project key after DENY, as their rules start at a word boundary, so the test can
// fail; and JoinedSpans finds nothing in the texts of credentialstest.Readable.
func TestJoinedSpansFindsATokenAWordRunsInto(t *testing.T) {
	t.Parallel()
	const word = "DENY"
	read := 0
	for _, shape := range credentialstest.Shapes() {
		if len(shape.Secrets) != 1 {
			continue
		}
		secret := shape.Secrets[0]
		if !isLetterOrDigit(secret[0]) || !spansCover(Spans(secret), 0, len(secret)) {
			continue
		}
		read++
		joined := word + secret
		if found := append(Spans(joined), JoinedSpans(joined)...); !spansCover(found, len(word), len(joined)) {
			t.Errorf("Spans and JoinedSpans = %v in %s after %s, want the secret whole", found, shape.Name, word)
		}
	}
	if read < 10 {
		t.Fatalf("%d shapes of credentialstest have a token found standing alone; the test reads too few", read)
	}
	for _, name := range []string{"a Stripe live key", "an OpenAI project key"} {
		joined := word + credentialstest.SecretOf(name)
		if spansCover(Spans(joined), len(word), len(joined)) {
			t.Errorf("the control: Spans finds %s after %s, so the test cannot fail for it", name, word)
		}
		if got := JoinedSpans(joined); !spansCover(got, len(word), len(joined)) {
			t.Errorf("JoinedSpans = %v in %s after %s, want the key whole", got, name, word)
		}
	}
	for _, text := range credentialstest.Readable() {
		if got := JoinedSpans(text); got != nil {
			t.Errorf("JoinedSpans = %v in %q, want none", got, text)
		}
	}
}

// TestJoinedSpansFindsANamedSecretAWordRunsInto: the same deletion joins a whole line that names
// its secret, such as a header (Authorization: Bearer …, Cookie: …) or an assignment, to the word
// before it, where a rule that starts the name at a word boundary of its own no longer finds it.
// For each shape of credentialstest whose text starts with a letter or a digit and whose secrets
// Spans finds in that text, Spans and JoinedSpans together find each secret whole after DENY, so a
// rule that starts its match another way fails here with the shape named. The control: Spans
// alone misses the token of a Bearer Authorization header after DENY, as the header's rule starts
// its name at a word boundary, so the test can fail.
func TestJoinedSpansFindsANamedSecretAWordRunsInto(t *testing.T) {
	t.Parallel()
	const word = "DENY"
	coversEach := func(spans [][]int, text string, secrets []string) bool {
		for _, secret := range secrets {
			at := strings.Index(text, secret)
			if at < 0 || !spansCover(spans, at, at+len(secret)) {
				return false
			}
		}
		return true
	}
	read := 0
	for _, shape := range credentialstest.Shapes() {
		if !isLetterOrDigit(shape.Text[0]) || !coversEach(Spans(shape.Text), shape.Text, shape.Secrets) {
			continue
		}
		read++
		joined := word + shape.Text
		if found := append(Spans(joined), JoinedSpans(joined)...); !coversEach(found, joined, shape.Secrets) {
			t.Errorf("Spans and JoinedSpans = %v in %s after %s (%q), want each secret whole", found, shape.Name, word, joined)
		}
	}
	if read < 20 {
		t.Fatalf("%d shapes of credentialstest have a text that starts with a letter or a digit and whose secrets Spans finds; the test reads too few", read)
	}
	bearer := credentialstest.SecretOf("a Bearer Authorization header")
	joined := word + "Authorization: Bearer " + bearer
	if spansCover(Spans(joined), len(joined)-len(bearer), len(joined)) {
		t.Errorf("the control: Spans finds the token of a Bearer Authorization header after %s, so the test cannot fail for it", word)
	}
}

// TestJoinedSpansFindsACurlOptionADeletedBlankJoined: a writer that deletes tabs and line breaks
// (the broker's record.Sanitize) joins a curl option to the word before it or to its value, and
// JoinedSpans hides the value in each such form: after a shell's \ whose line break the writer
// deleted, for a short and a long option; after the word curl, another option or its value, or an
// address, where a tab stood; and a long option's value (--proxy-user; gitleaks' curl-auth-user
// reads -u and --user with no blank before their value), or a short option's value after another
// option, where a tab stood between them. Spans alone misses these forms. The forms the writer
// left readable to Spans stay hidden: after a \ and the blanks that indented the next line, and a
// short option's value joined to it after a blank. The controls, where JoinedSpans finds nothing:
// curl's options that take no credential and whose names start with the name of one that does,
// addresses with -u, -b or a port in them, headers whose : has a blank after it, and
// credentialstest.Readable. (The values are fixtures.)
func TestJoinedSpansFindsACurlOptionADeletedBlankJoined(t *testing.T) {
	t.Parallel()
	login := strings.Join([]string{"name:", "Vq8mZt2", "Lk5"}, "")
	cookie := strings.Join([]string{"sid=", "Rw4nXc7", "Pq2"}, "")
	covers := func(found [][]int, text, value string) bool {
		at := strings.Index(text, value)
		return at >= 0 && spansCover(found, at, at+len(value))
	}
	for _, c := range []struct {
		name, text, value string
		spans             string
	}{
		{"a short option after a \\ whose line break was deleted", `curl https://x.test/a \-u ` + login, login, "misses"},
		{"a long option after a \\ whose line break was deleted", `curl https://x.test/a \--user ` + login, login, "misses"},
		{"a long option after the word curl", "curl--user " + login + " https://x.test/a", login, "misses"},
		{"a short option after the word curl", "curl-u " + login + " https://x.test/a", login, "misses"},
		{"a short option after another option's value", "curl -X POST-u " + login + " https://x.test/a", login, "misses"},
		{"a long option after another option", "curl -s--user " + login + " https://x.test/a", login, "misses"},
		{"a short option after an address", "curl https://x.test/a-u " + login, login, "misses"},
		{"a cookie after the word curl", "curl-b " + cookie + " https://x.test/a", cookie, ""},
		{"a long option's value", "curl --proxy-user" + login + " https://x.test/a", login, "misses"},
		{"a short option's value after another option", "curl -s-u" + login + " https://x.test/a", login, "misses"},
		{"a short option's value after another option's value", "curl -X POST-u" + login + " https://x.test/a", login, "misses"},
		{"a short option after a \\ and the blanks that indented its line", `curl https://x.test/a \  -u ` + login, login, "hides"},
		{"a short option's value after a blank", "curl -u" + login + " https://x.test/a", login, "hides"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if found := JoinedSpans(c.text); !covers(found, c.text, c.value) {
				t.Errorf("JoinedSpans = %v in %q, want the value whole", found, c.text)
			}
			switch found := Spans(c.text); {
			case c.spans == "misses" && covers(found, c.text, c.value):
				t.Errorf("the control: Spans = %v finds the value in %q, so this form tests nothing of JoinedSpans", found, c.text)
			case c.spans == "hides" && !covers(found, c.text, c.value):
				t.Errorf("Spans = %v in %q, want the value whole, as before", found, c.text)
			}
		})
	}
	for _, text := range append([]string{
		"curl-sS https://x.test/my-url",
		"curl https://app-us1.example:8443/x",
		"curl -sS https://x.test/sub-b -o page.html",
		"curl --user-agent ua/1 --cookie-jar /tmp/j --cert-type pem --proxy-header X-Trace:1 https://x.test/sub-bucket?x=1",
		`curl -H "X-Request-Id: 7" -H "Accept-Encoding: gzip" -H "X-GitHub-Api-Version: 2022" https://x.test/a`,
	}, credentialstest.Readable()...) {
		if found := JoinedSpans(text); found != nil {
			t.Errorf("the control: JoinedSpans = %v in %q, want none", found, text)
		}
	}
}

func isLetterOrDigit(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z'
}

// spansCover reports whether spans, together, cover text[from:to].
func spansCover(spans [][]int, from, to int) bool {
	sorted := slices.Clone(spans)
	slices.SortFunc(sorted, func(a, b []int) int { return a[0] - b[0] })
	for _, span := range sorted {
		if span[0] <= from && span[1] > from {
			from = span[1]
		}
	}
	return from >= to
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

// TestGitleaksDefaultRulesAloneFindTheseShapes: gitleaks' default rule set, with the reader of a
// curl line beside it (curlSpans), finds each shape it has a rule for with no rule of
// credentials.toml beside it, the JWT and the Anthropic API key among them, so neither needs a rule
// of that file. Its generic-api-key rule, which the detector ends before a & too (closingEnd), also
// finds a query parameter that another parameter follows where the parameter's name holds one of
// its words (api_key, token, key, password, secret, credential). It misses the shapes each rule of
// the file is for, which TestEachExtraRuleHasAShapeThatFailsWithoutIt holds rule by rule.
func TestGitleaksDefaultRulesAloneFindTheseShapes(t *testing.T) {
	t.Parallel()
	want := []string{
		"a Google OAuth client secret",
		"a Tailscale auth key",
		"an Azure SAS signature",
		"a password with marks in an ADO.NET connection string",
		"a password in a URL",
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
		"the sig query parameter another parameter follows",
		"the signature query parameter another parameter follows",
		"the X-Amz-Signature query parameter another parameter follows",
		"a PGPASSWORD that starts with true",
		"a --password= flag that holds false",
		"a URL password that ends with null",
		"a password query parameter of low entropy",
		"a token query parameter of low entropy",
		"an access_token query parameter of low entropy",
		"a pwd query parameter",
		"an AWS secret access key that starts with +",
		"an Azure account key that starts with /",
		"an OpenAI project key that ends in -",
		"an Azure client secret of the shortest length that ends in a . before a blank",
		"a client secret of 10 characters",
		"an API token of 12 characters",
		"an API key of 12 characters",
		"a secret key of 16 characters",
		"a client secret of letters alone of low entropy",
		"a private_key_id of low entropy",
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
		"a Telegram bot token in a URL",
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

// keptEdges are the rules of rules, by id, that start a token at a boundary other than openStart,
// and those that end one at a boundary other than openEnd, in any alternative at the top of their
// regex, as regexp/syntax parses it. A boundary is a first or last element that is or holds an
// empty-width assertion (\b, \B, ^, $, \z).
func keptEdges(t *testing.T, rules map[string]config.Rule) (starts, ends []string) {
	t.Helper()
	for id, rule := range rules {
		if rule.Regex == nil {
			continue
		}
		re, err := syntax.Parse(rule.Regex.String(), syntax.Perl)
		if err != nil {
			t.Fatalf("rule %s does not parse: %v", id, err)
		}
		alternatives := []*syntax.Regexp{re}
		if re.Op == syntax.OpAlternate {
			alternatives = re.Sub
		}
		start, end := false, false
		for _, alternative := range alternatives {
			parts := []*syntax.Regexp{alternative}
			if alternative.Op == syntax.OpConcat {
				parts = alternative.Sub
			}
			first, last := parts[0], parts[len(parts)-1]
			start = start || (holdsEmptyWidth(first) && !isOpenStart(first))
			end = end || (holdsEmptyWidth(last) && !isOpenEnd(last))
		}
		if start {
			starts = append(starts, id)
		}
		if end {
			ends = append(ends, id)
		}
	}
	slices.Sort(starts)
	slices.Sort(ends)
	return starts, ends
}

func holdsEmptyWidth(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpWordBoundary, syntax.OpNoWordBoundary, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText:
		return true
	}
	return slices.ContainsFunc(re.Sub, holdsEmptyWidth)
}

// isOpenStart reports whether re is openStart: (?:\b|_).
func isOpenStart(re *syntax.Regexp) bool {
	return re.Op == syntax.OpAlternate && len(re.Sub) == 2 && re.Sub[0].Op == syntax.OpWordBoundary &&
		re.Sub[1].Op == syntax.OpLiteral && string(re.Sub[1].Rune) == "_"
}

// isOpenEnd reports whether re is openEnd: (?:[^0-9A-Za-z]|$), a class that holds no ASCII letter
// or digit and holds the marks, or the text's end. A (?i) before it adds the case folds of k and
// s to the letters the class leaves out.
func isOpenEnd(re *syntax.Regexp) bool {
	if re.Op != syntax.OpAlternate || len(re.Sub) != 2 || re.Sub[0].Op != syntax.OpCharClass || re.Sub[1].Op != syntax.OpEndText {
		return false
	}
	holds := func(r rune) bool {
		class := re.Sub[0].Rune
		for i := 0; i+1 < len(class); i += 2 {
			if class[i] <= r && r <= class[i+1] {
				return true
			}
		}
		return false
	}
	for _, r := range "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz" {
		if holds(r) {
			return false
		}
	}
	for _, r := range " ,.)]_-/&<\"'\u201d" {
		if !holds(r) {
			return false
		}
	}
	return true
}

// TestEachRuleThatKeepsAStartOrAnEndIsListed: each rule of the detector that starts or ends a token
// at a boundary openEnded does not open (keptEdges) is listed here with the reason it keeps it, and
// no other rule does. A gitleaks release that spells a start or an end another way, or adds a rule
// that does, fails this test with its rule named, where it would otherwise print a token. The
// controls: gitleaks' rules as gitleaks writes them keep the end of the npm rule, the end of the
// Azure rule and the start of the Artifactory rule, so the check can see each.
func TestEachRuleThatKeepsAStartOrAnEndIsListed(t *testing.T) {
	t.Parallel()
	keptStarts := map[string]string{
		"azure-ad-client-secret":          "its secret may hold a _, so it starts after a blank, a quote or an assignment's mark alone",
		"azure-ad-client-secret-mark-end": "its secret may hold a _, so it starts after a blank, a quote or an assignment's mark alone",
		"sourcegraph-access-token":        "its bare form of 40 hex digits is a commit SHA's shape (rewritten)",
		"kubernetes-secret-yaml":          "it reads a YAML document's keys, no token",
		"dispatch-agent-token":            "a token may hold _ and -, so no match starts inside a longer one",
		"assigned-secret":                 "it reads a name before an assignment, no token",
		"authorization-header":            "it reads a header's name, no token",
		"cookie-header":                   "it reads a header's name, no token",
	}
	keptEnds := map[string]string{
		"1password-secret-key":                        "\\b: any mark ends the token but a _",
		"airtable-personnal-access-token":             "\\b: any mark ends the token but a _",
		"artifactory-api-key":                         "\\b: any mark ends the token but a _",
		"artifactory-reference-token":                 "\\b: any mark ends the token but a _",
		"aws-access-token":                            "\\b: any mark ends the token but a _",
		"clickhouse-cloud-api-secret-key":             "\\b: any mark ends the token but a _",
		"easypost-api-token":                          "\\b: any mark ends the token but a _",
		"easypost-test-api-token":                     "\\b: any mark ends the token but a _",
		"gitlab-pat-routable":                         "\\b: any mark ends the token but a _",
		"gitlab-runner-authentication-token-routable": "\\b: any mark ends the token but a _",
		"perplexity-api-key":                          "\\b: any mark ends the token but a _",
		"openshift-user-token":                        "its token may hold _ and -, and any other mark ends it",
		"sentry-org-token":                            "its token may hold + and /, and any other mark ends it",
		"sidekiq-sensitive-url":                       "a URL's path, query or port ends its host",
		"curl-auth-header":                            "a header's value ends at a blank or a quote",
		"curl-auth-user":                              "a user and password end at a blank",
		"sourcegraph-access-token":                    "its bare form of 40 hex digits is a commit SHA's shape (rewritten)",
		"publication-api-key":                         "closingEnd: its value may hold . = - + and /",
		"google-oauth-client-secret":                  "its secret may hold _ and -, and any other mark ends it",
		"private-key-cut":                             "a cut key runs to the text's end",
		"assigned-secret":                             "a quoted value ends at its quote or the line's end",
		"azure-ad-client-secret":                      "\\b or a mark that is no blank: a secret leaves the blank after it to the next one's start",
	}
	starts, ends := keptEdges(t, detector().Config.Rules)
	if want := slices.Sorted(maps.Keys(keptStarts)); !reflect.DeepEqual(starts, want) {
		t.Errorf("the rules that keep a start are %q, want %q", starts, want)
	}
	if want := slices.Sorted(maps.Keys(keptEnds)); !reflect.DeepEqual(ends, want) {
		t.Errorf("the rules that keep an end are %q, want %q", ends, want)
	}
	cfg, err := gitleaksConfig(extraRules)
	if err != nil {
		t.Fatalf("the rules do not compile: %v", err)
	}
	starts, ends = keptEdges(t, cfg.Rules)
	if !slices.Contains(starts, "artifactory-api-key") || !slices.Contains(ends, "npm-access-token") || !slices.Contains(ends, "azure-ad-client-secret") {
		t.Errorf("the control: gitleaks' own rules keep the starts %q and the ends %q, want the Artifactory start and the npm and Azure ends among them", starts, ends)
	}
}

// TestSpansFindsACurlValueThatAnEscapedQuoteOpens: a curl command inside another pair of quotes (a
// JSON string, an argument to ssh or to a shell) writes the quotes of its value escaped (\", \' or
// \\\"), and such a quote opens a part of the value that runs to its partner, as a quote does where
// no other pair holds the command, so the value is hidden whole, its blanks and its quotes with it,
// for each option that takes a credential: -b, --cookie, -u and --proxy-user.
func TestSpansFindsACurlValueThatAnEscapedQuoteOpens(t *testing.T) {
	t.Parallel()
	type row struct{ text, secret string }
	rows := []row{
		{`{"command":"curl -b \"a=1; sid=Zq81LmPw\" https://x.test"}`, `\"a=1; sid=Zq81LmPw\"`},
		{`{"command":"curl -u \"joe:my pass\" https://x.test"}`, `\"joe:my pass\"`},
		{`ssh box "curl -u \"joe:my Zq81LmPw\" https://x.test"`, `\"joe:my Zq81LmPw\"`},
		{`run: "curl -b \'a=1; sid=Zq81LmPw\' https://x.test"`, `\'a=1; sid=Zq81LmPw\'`},
		{`curl -b \\\"a=1; sid=Zq81LmPw\\\" x`, `\\\"a=1; sid=Zq81LmPw\\\"`},
	}
	for _, option := range []string{"-b", "--cookie", "-u", "--proxy-user"} {
		value := "a=1; sid=Zq81LmPw"
		if option == "-u" || option == "--proxy-user" {
			value = "joe:my Zq81LmPw"
		}
		for _, quoted := range []struct{ quote, before, after string }{
			{`\"`, `{"command":"curl `, ` https://x.test"}`},
			{`\'`, `run: "curl `, ` https://x.test"`},
			{`\\\"`, `curl `, ` x`},
		} {
			secret := quoted.quote + value + quoted.quote
			rows = append(rows, row{quoted.before + option + " " + secret + quoted.after, secret})
		}
	}
	for _, row := range rows {
		at := strings.Index(row.text, row.secret)
		if got, want := Spans(row.text), [][]int{{at, at + len(row.secret)}}; !reflect.DeepEqual(got, want) {
			t.Errorf("Spans = %v in %q, want %v", got, row.text, want)
		}
	}
}

// TestSpansFindsAnAzureSecretThatEndsInAMarkBeforeABlank: an Azure client secret may end in a -, a .
// or a ~, and where a blank follows that mark the secret is hidden whole, the mark with it: at the
// shortest length gitleaks' rule reads (three characters, a digit, Q~ and 31 more), where no shorter
// secret ends before the mark, and at longer lengths, where one does.
func TestSpansFindsAnAzureSecretThatEndsInAMarkBeforeABlank(t *testing.T) {
	t.Parallel()
	body := "Zk3mTq9WvRb2" + "XyL7PdGh4NcJs6Fu1E"
	for _, mark := range []string{"-", ".", "~"} {
		for _, tail := range []string{"", "a", "a1b"} {
			secret := "abc8" + "Q~" + body + tail + mark
			text := "set " + secret + " ok"
			if got, want := Spans(text), [][]int{{len("set "), len("set ") + len(secret)}}; !reflect.DeepEqual(got, want) {
				t.Errorf("Spans = %v in %q, a secret of %d characters, want %v", got, text, len(secret), want)
			}
		}
	}
}

// TestCurlSpansReadsEachValueOnce: the reader of curl's options reads the value of each option once,
// and reads no option again inside a value it has read, so the bytes of the values it returns are
// at most twice the text's (the reader of --cookie alone and the reader after curl each read a
// value once). A value can run over the rest of its line, where each blank in it is escaped
// (--cookie=-a\ --cookie=-a\ …), and a reader that starts again inside each such value walks the
// rest of the line once for each option on it.
func TestCurlSpansReadsEachValueOnce(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		strings.Repeat(`--cookie=-a\ `, ScanBytes/13),
		"curl " + strings.Repeat(`--cookie=-a\ `, ScanBytes/13),
	} {
		read := 0
		for _, span := range curlSpans(text) {
			read += span[1] - span[0]
		}
		if read > 2*len(text) {
			t.Errorf("curlSpans reads %d bytes of values in %d bytes of %q…, want at most %d", read, len(text), text[:28], 2*len(text))
		}
	}
}

// TestSpansFindsACurlValueOnTheLineAfterItsOption: a curl line that ends in a \ after an option
// leaves that option's value to the next line, which a shell joins to it, after an LF or a CRLF and
// after the blanks that indent it, and the value is found there.
func TestSpansFindsACurlValueOnTheLineAfterItsOption(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ text, secret string }{
		{"curl -b \\\n  sid=c00k1e https://h", "sid=c00k1e"},
		{"curl -s -u \\\r\n\tme:pw1 h", "me:pw1"},
		{"curl --cookie \\\n sid=c00k1e https://h", "sid=c00k1e"},
	} {
		at := strings.Index(row.text, row.secret)
		if got, want := Spans(row.text), [][]int{{at, at + len(row.secret)}}; !reflect.DeepEqual(got, want) {
			t.Errorf("Spans = %v in %q, want %v", got, row.text, want)
		}
	}
}

// TestSpansHidesEachCredentialAfterALoneEscapedQuote: a value may hold an escaped quote that no
// quote after as many backslashes closes (joe:p\"q, where a shell keeps \" as a " in the word), and
// no credential after it shows, whichever option holds it (-u, -4u, --user, -U, --proxy-user) and
// whichever option follows (-b, --cookie, -u).
func TestSpansHidesEachCredentialAfterALoneEscapedQuote(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"-u", "-4u", "--user", "-U", "--proxy-user"} {
		for _, second := range []struct{ option, value, secret string }{
			{"-b", `"a=1; sid=Zq81LmPw"`, "sid=Zq81LmPw"},
			{"--cookie", `"a=1; sid=Zq81LmPw"`, "sid=Zq81LmPw"},
			{"-u", `"joe:my Zq81LmPw"`, "joe:my Zq81LmPw"},
		} {
			text := "curl " + first + ` joe:p\"q ` + second.option + " " + second.value + " https://x.test"
			got := Spans(text)
			for _, secret := range []string{`joe:p\"q`, second.secret} {
				if at := strings.Index(text, secret); !slices.ContainsFunc(got, func(span []int) bool { return span[0] <= at && at+len(secret) <= span[1] }) {
					t.Errorf("Spans = %v in %q shows %q", got, text, secret)
				}
			}
		}
	}
}

// TestSpansHidesTheRestOfATextAfterAValueWithNoClosingQuote: a terminal may wrap a quoted value
// over lines, and a cut may take its closing quote away, so a value whose quote no quote closes
// is hidden to the text's end, the rest of the value on the next line with it, whether a quote
// opens it or an escaped one (\", \', \\\").
func TestSpansHidesTheRestOfATextAfterAValueWithNoClosingQuote(t *testing.T) {
	t.Parallel()
	for _, quoted := range []struct{ quote, before string }{
		{`"`, `curl `},
		{`\"`, `{"command":"curl `},
		{`\'`, `run: "curl `},
		{`\\\"`, `curl `},
	} {
		for _, option := range []string{"-b", "--cookie"} {
			text := quoted.before + option + " " + quoted.quote + "a=1; sid=Zq81" + "\n" + "LmPw; b=2; c=3"
			at := len(quoted.before + option + " ")
			if got, want := Spans(text), [][]int{{at, len(text)}}; !reflect.DeepEqual(got, want) {
				t.Errorf("Spans = %v in %q, want %v", got, text, want)
			}
		}
	}
}

// TestSpansFindsACurlValueWhoseEscapedQuotesHoldDeeperOnes: a value in escaped quotes may hold quotes
// of a deeper level, after more backslashes (\"a=1; x=\\\"q r\\\"; sid=…\"), which close nothing, so
// the value is hidden whole, with the blank inside the deeper quotes, for each option that takes a
// credential and each escaped quote.
func TestSpansFindsACurlValueWhoseEscapedQuotesHoldDeeperOnes(t *testing.T) {
	t.Parallel()
	for _, option := range []string{"-b", "--cookie", "-u", "--proxy-user"} {
		for _, quoted := range []struct{ quote, inner, before, after string }{
			{`\"`, `\\\"`, `{"command":"curl `, ` https://x.test"}`},
			{`\'`, `\\\'`, `run: "curl `, ` https://x.test"`},
			{`\\\"`, `\\\\\\\"`, `curl `, ` x`},
		} {
			value := "a=1; x=" + quoted.inner + "q r" + quoted.inner + "; sid=Zq81LmPw"
			if option == "-u" || option == "--proxy-user" {
				value = "joe:my x=" + quoted.inner + "q r" + quoted.inner + " Zq81LmPw"
			}
			secret := quoted.quote + value + quoted.quote
			text := quoted.before + option + " " + secret + quoted.after
			at := strings.Index(text, secret)
			if got, want := Spans(text), [][]int{{at, at + len(secret)}}; !reflect.DeepEqual(got, want) {
				t.Errorf("Spans = %v in %q, want %v", got, text, want)
			}
		}
	}
}

// TestSpansFindsATelegramTokenInEachSpellingOfItsURL: a URL may write /bot in capitals, and the colon
// of a Telegram bot token percent-encoded once or more (%3A, %253A, %25253A), and the token is found
// whole. The control: the same URL with a token one character short stays as written.
func TestSpansFindsATelegramTokenInEachSpellingOfItsURL(t *testing.T) {
	t.Parallel()
	const host = "GET https://api.telegram.org/"
	for _, row := range []struct{ bot, colon string }{
		{"BOT", ":"},
		{"Bot", "%3A"},
		{"bot", "%253A"},
		{"BOT", "%253a"},
		{"bot", "%25253A"},
	} {
		token := "7304918265" + row.colon + "AA" + strings.Repeat("Hk3q_", 6) + "Zr8"
		before := host + row.bot
		if got, want := Spans(before+token+"/getMe"), [][]int{{len(before), len(before) + len(token)}}; !reflect.DeepEqual(got, want) {
			t.Errorf("Spans = %v in a Telegram token after /%s with its colon written %s, want %v", got, row.bot, row.colon, want)
		}
	}
	short := host + "BOT" + "7304918265" + "%253A" + "AA" + strings.Repeat("Hk3q_", 6) + "Zr"
	if got := Spans(short + "/getMe"); got != nil {
		t.Errorf("the control: Spans = %v in a Telegram URL whose token is one character short, want none", got)
	}
}
