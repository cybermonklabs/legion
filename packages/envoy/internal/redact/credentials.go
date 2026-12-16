package redact

import (
	"regexp"
	"strconv"
	"strings"
)

// credentialToken is one token shape whose issuer marks it: the prefix that names it, the
// characters of its body, and the fewest of them a whole token holds. Both patterns are built from
// this one table, so a shape added here is matched whole and at an end alike.
type credentialToken struct {
	prefix, body string
	least        int
}

// credentialTokens are the token shapes the common secret scanners name, and Dispatch's own.
var credentialTokens = []credentialToken{
	{`gh[pousr]_`, `[A-Za-z0-9]`, 36},   // GitHub personal, OAuth, user-to-server, installation and refresh tokens
	{`github_pat_`, `[A-Za-z0-9_]`, 22}, // GitHub fine-grained personal tokens
	{`(?:AKIA|ASIA)`, `[A-Z0-9]`, 16},   // AWS access key ids, long-term and temporary
	{`ya29\.`, `[A-Za-z0-9_.\-]`, 1},    // Google OAuth access tokens
	{`xoxd-`, `[A-Za-z0-9%/+=-]`, 1},    // Slack d cookies, whose base64 body a -b d=… argument often carries URL-encoded
	{`xox[a-z]-`, `[A-Za-z0-9-]`, 1},    // Slack tokens, every xox prefix: xoxa, xoxb, xoxc, xoxd, xoxe, xoxp, xoxr, xoxs
	{`dsp_`, `[A-Za-z0-9_-]`, 43},       // Dispatch personal agent tokens: 32 random bytes in unpadded URL-safe base64 (internal/dispatch/api/agent_tokens.go)
	{`sk-ant-`, `[A-Za-z0-9_-]`, 20},    // Anthropic API keys and OAuth tokens, such as sk-ant-api03-… and sk-ant-oat01-…
}

// credentialShape is one credential of a known shape that is no prefix and body: the pattern of the
// whole credential, and the pattern of its start running to an end, "" where the whole runs to an
// end itself. Each holds one capturing group, the part that is secret, which is what Credentials
// and CredentialAtEnd answer: a URL's password and a query parameter's value, so that a writer that
// replaces the span keeps the scheme, the user and the parameter's name.
type credentialShape struct {
	whole, start string
}

// credentialQueryNames are the query parameters, in any case, whose value is a credential: a bearer
// token, a key or a password, and the signature and credential of a signed AWS or Google URL.
const credentialQueryNames = `(?i:access_token|token|key|sig|signature|password|secret|x-amz-signature|x-amz-credential|x-amz-security-token|x-goog-signature|x-goog-credential)`

// credentialShapes are the credentials of a known shape that are no prefixed token:
//   - a PEM private key, to its END line or, where the text ends first, to the text's end;
//   - the password of a URL's userinfo, scheme://user:password@, which runs to the last @ before a
//     blank: a password holding an unescaped / or @ is malformed but still a secret, and the cost
//     is that a host:port URL with an @ later in the same word is taken for one too;
//   - the value of a credential query parameter, ?name=value or &name=value;
//   - a JSON Web Token: a header and a payload that are each base64url JSON, so each begins eyJ,
//     and a signature, joined by full stops.
var credentialShapes = []credentialShape{
	{`(-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----(?s:.*?)(?:-----END (?:[A-Z0-9]+ )*PRIVATE KEY-----|\z))`, ""},
	{`[A-Za-z][A-Za-z0-9+.-]*://[^\s/?#@:]*:(\S+)@`, `[A-Za-z][A-Za-z0-9+.-]*://[^\s/?#@:]*:(\S+)`},
	{`[?&]` + credentialQueryNames + `=([^&#\s]+)`, `[?&]` + credentialQueryNames + `=([^&#\s]+)`},
	{`(eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+)`, `(eyJ[A-Za-z0-9_.-]*)`},
}

// knownCredential matches each whole credential of a known shape. knownCredentialAtEnd matches the
// start of a credential running to the text's end, which is what a cut leaves of one that crossed
// it: too short for the credential's own length, and still its first bytes. Each alternative of
// either captures one group, the secret part (credentialSpans).
var knownCredential, knownCredentialAtEnd = credentialPatterns(credentialTokens, credentialShapes)

// credentialPatterns builds both patterns from tokens and shapes, so a test can build them with one
// shape left out.
func credentialPatterns(tokens []credentialToken, shapes []credentialShape) (whole, atEnd *regexp.Regexp) {
	wholes := make([]string, 0, len(shapes)+len(tokens))
	starts := make([]string, 0, len(shapes)+len(tokens))
	for _, shape := range shapes {
		wholes = append(wholes, shape.whole)
		if shape.start != "" {
			starts = append(starts, shape.start)
		}
	}
	for _, token := range tokens {
		wholes = append(wholes, "("+token.prefix+token.body+"{"+strconv.Itoa(token.least)+",})")
		starts = append(starts, "("+token.prefix+token.body+"*)")
	}
	return regexp.MustCompile(strings.Join(wholes, "|")), regexp.MustCompile(`(?:` + strings.Join(starts, "|") + `)\z`)
}

// credentialSpans is the span of the group the matching alternative of re captures, for at most n
// matches of re in text (every match where n is negative), in order, and nil where re matches none.
func credentialSpans(re *regexp.Regexp, text string, n int) [][]int {
	var spans [][]int
	for _, match := range re.FindAllStringSubmatchIndex(text, n) {
		for group := 2; group < len(match); group += 2 {
			if match[group] >= 0 {
				spans = append(spans, match[group:group+2])
				break
			}
		}
	}
	return spans
}

// Credentials is the byte span, [start, end), of each credential of a known shape in text, in
// order: a token whose issuer marks it with a prefix (credentialTokens) at its full length, or the
// secret part of a shape of credentialShapes. A secret of no such shape is not found.
func Credentials(text string) [][]int {
	return credentialSpans(knownCredential, text, -1)
}

// CredentialAtEnd is the byte span, [start, end), of the secret start of a credential that runs to
// text's end, whatever its length, and nil where text ends in none: what a cut that ran through a
// credential leaves of it.
func CredentialAtEnd(text string) []int {
	if spans := credentialSpans(knownCredentialAtEnd, text, 1); spans != nil {
		return spans[0]
	}
	return nil
}
