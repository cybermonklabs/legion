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
}

// pemPrivateKey matches a PEM private key block to its END line or, where the text ends first, to
// the text's end, so a key cut short needs no form of its own at an end.
const pemPrivateKey = `-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----(?s:.*?)(?:-----END (?:[A-Z0-9]+ )*PRIVATE KEY-----|\z)`

// knownCredential matches each whole credential of a known shape. knownCredentialAtEnd matches the
// start of a token shape running to the text's end, which is what a cut leaves of a token that
// crossed it: too short for the token's own length, and still its first bytes.
var knownCredential, knownCredentialAtEnd = credentialPatterns()

func credentialPatterns() (whole, atEnd *regexp.Regexp) {
	wholes := []string{pemPrivateKey}
	starts := make([]string, 0, len(credentialTokens))
	for _, token := range credentialTokens {
		wholes = append(wholes, token.prefix+token.body+"{"+strconv.Itoa(token.least)+",}")
		starts = append(starts, token.prefix+token.body+"*")
	}
	return regexp.MustCompile(strings.Join(wholes, "|")), regexp.MustCompile(`(?:` + strings.Join(starts, "|") + `)\z`)
}

// Credentials is the byte span, [start, end), of each credential of a known shape in text, in
// order: a token whose issuer marks it with a prefix (credentialTokens) at its full length, or a
// PEM private key. A secret of no such shape is not found.
func Credentials(text string) [][]int {
	return knownCredential.FindAllStringIndex(text, -1)
}

// CredentialAtEnd is the byte span, [start, end), of the start of a token shape that runs to
// text's end, whatever its length, and nil where text ends in none: what a cut that ran through a
// token leaves of it.
func CredentialAtEnd(text string) []int {
	return knownCredentialAtEnd.FindStringIndex(text)
}
