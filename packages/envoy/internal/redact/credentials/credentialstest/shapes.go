// Package credentialstest holds the credentials the tests of the credential detector, of the
// pull-request result line and of the broker's release record each plant, so the three test one
// list.
//
// Each credential is joined from pieces at run time, so no line of this file holds a whole
// credential for a scanner to report, and none is a real one: its random part is a fixed walk
// over an alphabet (noise), as high in entropy as a real credential and issued by nobody.
package credentialstest

import (
	"strings"
	"unicode"
)

// Shape is one credential as a text holds it. Text holds it beside words that are none of it.
// Secrets are the runs of Text the detector hides, each whole, in the order Text holds them.
// NearMiss is a text one step short of the shape, which the detector does not find; it is ""
// where no such step means anything.
type Shape struct {
	Name     string
	Text     string
	Secrets  []string
	NearMiss string
}

// Pieces are the runs of six or more letters and digits in the shape's secrets: a text that hides
// the secrets holds none of them, however it took a secret apart. A shorter run, such as the
// `ghp` of a GitHub token, is too common a string to tell.
func (s Shape) Pieces() []string {
	var pieces []string
	for _, secret := range s.Secrets {
		for _, run := range strings.FieldsFunc(secret, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			if len(run) >= 6 {
				pieces = append(pieces, run)
			}
		}
	}
	return pieces
}

// SecretOf is the first secret of the shape of Shapes named name.
func SecretOf(name string) string {
	for _, shape := range Shapes() {
		if shape.Name == name {
			return shape.Secrets[0]
		}
	}
	panic("credentialstest: no shape is named " + name)
}

const (
	upper     = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	lower     = "abcdefghijklmnopqrstuvwxyz"
	digits    = "0123456789"
	alnum     = upper + lower + digits
	base64    = alnum + "+/"
	base64URL = alnum + "-_"
	base32    = upper + "234567"
	hex       = digits + "abcdef"
)

// noise is n characters of alphabet, from the one at offset on, seven places apart. Seven
// shares no factor with any alphabet's length here, so the first len(alphabet) characters are
// all different.
func noise(alphabet string, n, offset int) string {
	var b strings.Builder
	for i := range n {
		b.WriteByte(alphabet[(offset+7*i)%len(alphabet)])
	}
	return b.String()
}

// join is parts as one string.
func join(parts ...string) string { return strings.Join(parts, "") }

// Shapes is each credential the detector must find: the review's list (a password assigned on a
// command line or in a connection string, an API key, refresh token and client secret in a URL's
// query, a Go database DSN's user and password, Stripe, OpenAI, npm, Google API and Hugging Face
// keys, a Basic Authorization header, a Cookie header, an AWS secret access key, a token as a URL's
// user name, a GitHub token split across two lines, a token and a password as a URL's user and
// password, and a PGP private key block); the classes the shared leak check's rules hold beside
// gitleaks' (a Google OAuth client secret and access token, a Tailscale key, a Google service
// account key's private_key_id, an Azure SAS signature, a Basic or Bearer Authorization header, a
// password in a URL and in a connection string); the credentials Dispatch and the broker issue;
// and the other shapes the line and the broker named before.
func Shapes() []Shape {
	github := join("gh", "p_", noise(alnum, 36, 3))
	password := noise(alnum, 20, 5)
	pgPassword := noise(alnum, 20, 11)
	apiKey := noise(alnum, 24, 17)
	midKey := noise(alnum, 24, 23)
	refresh := noise(alnum, 30, 29)
	clientSecret := noise(alnum, 28, 31)
	dsnPassword := noise(alnum, 18, 37)
	stripe := join("sk", "_live_", noise(alnum, 24, 41))
	openAI := join("sk-", "proj-", noise(base64URL, 58, 43), "T3Blbk", "FJ", noise(base64URL, 58, 46))
	npm := join("npm", "_", noise(lower+digits, 36, 2))
	googleKey := join("AI", "za", noise(base64URL, 35, 53))
	huggingFace := join("hf", "_", noise(upper+lower, 34, 13))
	basic := noise(base64, 28, 59) + "=="
	session := noise(alnum, 26, 61)
	awsSecret := noise(base64, 40, 19)
	urlUser := noise(alnum, 21, 7)
	pgpBody := noise(base64, 64, 1) + "\n" + noise(base64, 40, 9) + "\n=" + noise(base64, 4, 15)
	pgp := join("-----BEGIN PGP ", "PRIVATE KEY BLOCK-----\n\n", pgpBody, "\n-----END PGP ", "PRIVATE KEY BLOCK-----")
	dispatch := join("ds", "p_", noise(base64URL, 43, 27))
	anthropicOAuth := join("sk-ant-", "oat01-", noise(base64URL, 60, 33))
	googleAccess := join("ya", "29.", noise(base64URL, 60, 39))
	bearer := noise(base64URL, 32, 45)
	signature := noise(hex, 64, 3)
	aws := join("AK", "IA", noise(base32, 16, 5))
	pemBody := noise(base64, 64, 21) + "\n" + noise(base64, 40, 25)
	pem := join("-----BEGIN RSA ", "PRIVATE KEY-----\n", pemBody, "\n-----END RSA ", "PRIVATE KEY-----")
	jwtHead := join("eyJ", "hbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9")
	jwtBody := join("eyJ", "zdWIiOiJ", noise(alnum, 20, 49))
	jwt := join(jwtHead, ".", jwtBody, ".", noise(base64URL, 43, 51))
	anthropicKey := join("sk-ant-", "api03-", noise(base64URL, 93, 55), "AA")
	googleClientSecret := join("GOC", "SPX-", noise(base64URL, 28, 57))
	tailscale := join("tskey", "-auth-", noise(alnum, 12, 21), "-", noise(alnum, 32, 9))
	privateKeyID := noise(hex, 40, 7)
	sasSignature := noise(base64, 43, 35) + "%3D"
	connPassword := noise(alnum, 10, 3) + "&3!"
	urlPassword := "hunter2" + noise(alnum, 6, 1)

	return []Shape{
		{"a Google OAuth client secret", "secret " + googleClientSecret, []string{googleClientSecret},
			"secret " + googleClientSecret[:len(googleClientSecret)-1]},
		{"a Tailscale auth key", "tailscale up --authkey " + tailscale, []string{tailscale},
			"tailscale up --authkey " + tailscale[:len(tailscale)-17]},
		{"a Google service account key's private_key_id",
			join(`"private_`, `key_id": "`, privateKeyID, `",`), []string{privateKeyID},
			join(`"private_`, `key_id": "`, privateKeyID[:39], `",`)},
		{"an Azure SAS signature",
			join("https://acct.blob.core.windows.net/c/b?sv=2022-11-02&sp=r&se=2026-01-01T00:00:00Z&s", "ig=", sasSignature), []string{sasSignature},
			"https://acct.blob.core.windows.net/c/b?sv=2022-11-02&sp=r&se=2026-01-01T00:00:00Z"},
		{"a password with marks in an ADO.NET connection string",
			join("conn Server=db.example;User ID=app;Pass", "word=", connPassword, ";Encrypt=true"), []string{connPassword},
			"the Password field of the string is empty"},
		{"a password in a URL", join("cloned https://deploy:", urlPassword, "@git.example.com/o/r.git"), []string{"deploy:" + urlPassword}, ""},
		{"a password assigned in a connection string",
			join(`psql "host=db.example user=app pass`, "word=", password, `"`), []string{password},
			"the password field is required"},
		{"PGPASSWORD", join("PGPASS", "WORD=", pgPassword, " psql -h db.example"), []string{pgPassword}, "PGPASSWORD is unset"},
		{"an api_key query parameter",
			join("curl https://api.example.com/v1/items?api", "_key=", apiKey), []string{apiKey},
			"curl https://api.example.com/v1/items?api_version=2"},
		{"an api_key query parameter another parameter follows",
			join("curl https://api.example.com/v1/items?api", "_key=", midKey, "&page=2"), []string{midKey},
			"curl https://api.example.com/v1/items?api_version=2&page=2"},
		{"a refresh_token query parameter", join("got https://oauth.example/cb?refresh", "_token=", refresh), []string{refresh}, ""},
		{"a client_secret query parameter",
			join("https://oauth.example/t?client_id=web&client", "_secret=", clientSecret), []string{clientSecret}, ""},
		{"a Go database DSN's user and password",
			join("dial app:", dsnPassword, "@tcp(db.example:3306)/app failed"), []string{"app:" + dsnPassword},
			"dial app@tcp(db.example:3306)/app failed"},
		{"a Stripe live key", "key " + stripe, []string{stripe}, "key " + stripe[:17]},
		// After a left-out word, where the line prints the start of a word longer than its budget.
		{"an OpenAI project key", "… " + openAI, []string{openAI}, "key " + strings.Replace(openAI, "T3Blbk"+"FJ", "", 1)},
		{"an npm token", "token " + npm, []string{npm}, "token " + npm[:len(npm)-1]},
		{"a Google API key", "key " + googleKey, []string{googleKey}, "key " + googleKey[:len(googleKey)-1]},
		{"a Hugging Face token", "token " + huggingFace, []string{huggingFace}, "token " + huggingFace[:len(huggingFace)-1]},
		{"a Basic Authorization header", "Authorization: Basic " + basic, []string{basic}, "the Authorization header was missing"},
		{"a Cookie header", join("Cookie: sid=", session, "; theme=dark"), []string{"sid=" + session + "; theme=dark"},
			"the cookie jar was empty"},
		{"an AWS secret access key", join("aws_secret_access", "_key=", awsSecret), []string{awsSecret}, "aws_secret_access_key is unset"},
		{"a token as a URL's user name", join("cloned https://", urlUser, "@git.example.com/o/r.git"), []string{urlUser},
			"cloned https://git.example.com/o/r.git"},
		{"a GitHub token split across two lines", "token " + github[:20] + "\n" + github[20:], []string{github[:20] + "\n" + github[20:]},
			"token " + github[:20] + "\n" + github[20:len(github)-1]},
		{"a GitHub token and a password as a URL's user and password",
			join("https://", github, ":x-oauth-basic@github.com/o/r.git"), []string{github + ":x-oauth-basic"},
			"https://github.com/o/r.git"},
		{"a PGP private key block", pgp, []string{pgp}, strings.ReplaceAll(pgp, "PRIVATE", "PUBLIC")},
		{"a Dispatch agent token", "token " + dispatch, []string{dispatch}, "token " + dispatch[:len(dispatch)-1]},
		{"an Anthropic OAuth access token", "token " + anthropicOAuth, []string{anthropicOAuth}, "token " + anthropicOAuth[:32]},
		{"a Google OAuth access token", "token " + googleAccess, []string{googleAccess}, "token " + googleAccess[:24]},
		{"a Bearer Authorization header", "Authorization: Bearer " + bearer, []string{bearer}, ""},
		{"a signed URL's signature",
			join("https://storage.example/o?X-Goog-", "Signature=", signature, "&X-Goog-Expires=600"), []string{signature},
			"https://storage.example/o?X-Goog-Expires=600"},
		{"a GitHub token", "token " + github, []string{github}, "token " + github[:len(github)-1]},
		{"an AWS access key id", "key " + aws, []string{aws}, "key " + aws[:len(aws)-1]},
		{"a PEM private key", pem, []string{pem}, strings.ReplaceAll(pem, "RSA PRIVATE", "PUBLIC")},
		{"a private key a cut ended before its END line", "key " + pem[:100], []string{pem[:100]}, ""},
		{"a JWT", "bearer " + jwt, []string{jwt}, "bearer " + jwtHead + "." + jwtBody},
		{"an Anthropic API key", "key " + anthropicKey, []string{anthropicKey}, "key " + anthropicKey[:len(anthropicKey)-3] + "AA"},
	}
}
