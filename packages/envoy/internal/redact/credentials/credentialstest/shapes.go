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

// Pieces are the runs of eight or more letters and digits in the shape's secrets: a text that
// hides the secrets holds none of them, however it took a secret apart. A shorter run, such as the
// `ghp` of a GitHub token or the `request` of an AWS credential scope, is too common a string to
// tell; a secret with no longer run, such as a short password, is a piece whole.
func (s Shape) Pieces() []string {
	var pieces []string
	for _, secret := range s.Secrets {
		long := false
		for _, run := range strings.FieldsFunc(secret, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
			if len(run) >= 8 {
				pieces = append(pieces, run)
				long = true
			}
		}
		if !long {
			pieces = append(pieces, secret)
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

	shapes := []Shape{
		{"a Google OAuth client secret", "secret " + googleClientSecret, []string{googleClientSecret},
			"secret " + googleClientSecret[:len(googleClientSecret)-1]},
		{"a Tailscale auth key", "tailscale up --authkey " + tailscale, []string{tailscale},
			"tailscale up --authkey " + tailscale[:len(tailscale)-17]},
		// generic-api-key finds it, once its allowlist, which takes any key_id for no secret, is
		// dropped.
		{"a Google service account key's private_key_id",
			join(`"private_`, `key_id": "`, privateKeyID, `",`), []string{privateKeyID}, ""},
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
	shapes = append(append(shapes, earlierShapes()...), gateShapes()...)
	shapes = append(append(append(shapes, allowlistShapes()...), lowEntropyShapes()...), curlShapes()...)
	return append(shapes, assignedShapes()...)
}

// earlierShapes are the shapes the line and the broker hid before the detector, each a credential:
// the hand table's (GitHub's other token kinds and fine-grained tokens, AWS session key ids,
// Slack's tokens of every xox prefix, its client token and d cookie, plain and URL-encoded, and
// each query parameter it named) and those the line's earlier rule hid by their punctuation alone
// (a --password= flag, a Slack webhook, an Azure storage account key and an OpenSSH private key).
func earlierShapes() []Shape {
	digits10 := noise(digits, 10, 1)
	digits13 := noise(digits, 13, 4)
	slackClient := join("xo", "xc-", digits10, "-", digits13, "-", noise(digits, 13, 7), "-", noise(hex, 64, 5))
	cookie := noise(base64, 96, 17) + "=="
	slackCookie := join("xo", "xd-", cookie)
	encoded := strings.NewReplacer("+", "%2B", "/", "%2F", "=", "%3D").Replace(cookie)
	slackCookieEncoded := join("xo", "xd-", encoded)
	token := func(prefix string, offset int) string { return join(prefix[:2], prefix[2:], noise(alnum, 36, offset)) }
	fineGrained := join("github", "_pat_", noise(alnum, 82, 13))
	sessionKey := join("AS", "IA", noise(base32, 16, 9))
	slackBot := join("xo", "xb-", digits10, "-", digits13, "-", noise(alnum, 24, 15))
	slackUser := join("xo", "xp-", digits10, "-", digits13, "-", noise(digits, 12, 2), "-", noise(alnum, 32, 19))
	slackRefresh := join("xo", "xe-1-", noise(upper+digits, 146, 23))
	slackApp := join("xo", "xa-2-", noise(alnum, 40, 29))
	slackRefreshLegacy := join("xo", "xr-", noise(alnum, 40, 31))
	slackLegacy := join("xo", "xs-", digits10, "-", digits13, "-", noise(digits, 12, 6), "-", noise(hex, 64, 9))
	flagPassword := noise(alnum, 20, 33)
	webhook := join("https://hooks.", "slack.com/services/T", noise(upper+digits, 8, 3), "/B", noise(upper+digits, 10, 11), "/", noise(alnum, 24, 35))
	accountKey := noise(base64, 86, 37) + "=="
	openSSH := join("-----BEGIN OPENSSH ", "PRIVATE KEY-----\n", noise(base64, 70, 39), "\n-----END OPENSSH ", "PRIVATE KEY-----")
	awsCredential := join("AK", "IA", noise(base32, 16, 13), "/20260101/us-east-1/s3/aws4_request")

	shapes := []Shape{
		// Each Slack session credential stands right after a left-out word, where the line prints
		// the start of a word longer than its budget.
		{"a Slack client token", "… " + slackClient, []string{slackClient}, "token " + slackClient[:24]},
		{"a Slack d cookie", "… d=" + slackCookie + " https://app.slack.com/api/auth.test", []string{slackCookie}, "set d=" + slackCookie[:24]},
		{"a URL-encoded Slack d cookie", "… d=" + slackCookieEncoded, []string{slackCookieEncoded}, ""},
		{"a GitHub OAuth token", "token " + token("gho_", 5), []string{token("gho_", 5)}, ""},
		{"a GitHub user-to-server token", "token " + token("ghu_", 7), []string{token("ghu_", 7)}, ""},
		{"a GitHub installation token", "token " + token("ghs_", 9), []string{token("ghs_", 9)}, ""},
		{"a GitHub refresh token", "token " + token("ghr_", 11), []string{token("ghr_", 11)}, ""},
		{"a fine-grained GitHub token", "token " + fineGrained, []string{fineGrained}, ""},
		{"an AWS session key id", "key " + sessionKey, []string{sessionKey}, ""},
		{"a Slack bot token", "token " + slackBot, []string{slackBot}, ""},
		{"a Slack user token", "token " + slackUser, []string{slackUser}, ""},
		{"a Slack refresh token", "token " + slackRefresh, []string{slackRefresh}, ""},
		{"a Slack legacy workspace token", "token " + slackApp, []string{slackApp}, ""},
		{"a Slack legacy refresh token", "token " + slackRefreshLegacy, []string{slackRefreshLegacy}, ""},
		{"a Slack legacy token", "token " + slackLegacy, []string{slackLegacy}, ""},
		{"a --password= flag", join("mysqladmin --pass", "word=", flagPassword, " status"), []string{flagPassword}, ""},
		{"a Slack webhook", "posted to " + webhook, []string{webhook}, ""},
		{"an Azure storage account key",
			join("DefaultEndpointsProtocol=https;AccountName=acct;Account", "Key=", accountKey, ";EndpointSuffix=core.windows.net"), []string{accountKey}, ""},
		{"an OpenSSH private key", openSSH, []string{openSSH}, ""},
		{"an X-Amz-Credential query parameter", join("https://s.example/o?X-Amz-", "Credential=", awsCredential, "&n=1"), []string{awsCredential}, ""},
	}
	for i, name := range []string{"access_token", "token", "key", "sig", "signature", "password", "secret", "X-Amz-Signature", "X-Amz-Security-Token", "X-Goog-Credential"} {
		value := noise(alnum, 24, 41+2*i)
		shapes = append(shapes, Shape{"the " + name + " query parameter another parameter follows",
			"https://s.example/o?" + name + "=" + value + "&n=1", []string{value}, ""})
	}
	return shapes
}

// gateShapes are credentials a gate of the rules let through: a value that starts with true, holds
// false or ends with null, which gitleaks' global allowlist `(?i)^true|false|null$` matches since
// its alternation binds looser than its anchors; a ?password=, ?token= or &access_token= value of
// low entropy, which an entropy gate skips; a ?pwd= value; a cookie a curl -b or --cookie argument
// sends; an AWS secret access key or Azure account key that starts with + or /; and an OpenAI
// project key that ends in -, where gitleaks' rule needs a word boundary.
func gateShapes() []Shape {
	startsTrue := join("True", noise(alnum, 8, 9))
	holdsFalse := join(noise(alnum, 3, 1), "false", noise(alnum, 3, 5))
	endsNull := join(noise(alnum, 6, 3), "null")
	apiKey := join(noise(alnum, 8, 11), "false", noise(alnum, 8, 13))
	pwd := noise(alnum, 12, 17)
	curlCookie := noise(alnum, 26, 19)
	cookieFlag := noise(alnum, 26, 23)
	awsSecret := "+" + noise(base64, 39, 29)
	accountKey := "/" + noise(base64, 85, 31) + "=="
	openAIDash := join("sk-", "proj-", noise(base64URL, 58, 37), "T3Blbk", "FJ", noise(base64URL, 57, 41), "-")
	return []Shape{
		{"a PGPASSWORD that starts with true", join("PGPASS", "WORD=", startsTrue, " psql"), []string{startsTrue}, ""},
		{"a --password= flag that holds false", join("mysqladmin --pass", "word=", holdsFalse, " status"), []string{holdsFalse}, ""},
		{"a URL password that ends with null", join("cloned https://deploy:", endsNull, "@git.example.com/o/r.git"), []string{"deploy:" + endsNull}, ""},
		{"an api_key query parameter that holds false", join("curl https://api.example.com/v1/items?api", "_key=", apiKey), []string{apiKey}, ""},
		{"a password query parameter of low entropy",
			join("login https://x.example/login?user=ops&pass", "word=", "hunter", "2", " ok"), []string{"hunter2"}, "login https://x.example/login?user=ops ok"},
		{"a token query parameter of low entropy", join("called https://x.example/v1?to", "ken=", "abc", "123", " ok"), []string{"abc123"},
			"called https://x.example/v1?page=2 ok"},
		{"an access_token query parameter of low entropy",
			join("fetched https://api.example/v1?page=2&access", "_token=", "NotA", "Secret", " ok"), []string{"NotASecret"}, ""},
		{"a pwd query parameter", join("https://app.example/login?p", "wd=", pwd), []string{pwd}, ""},
		{"a cookie a curl -b argument sends", join("curl -s -b sid=", curlCookie, " https://app.example/api"), []string{"sid=" + curlCookie},
			"git checkout -b fix/session-cookie"},
		{"a cookie a quoted --cookie argument sends", join("curl --cookie 'sid=", cookieFlag, "; theme=dark' https://app.example/api"),
			[]string{"sid=" + cookieFlag + "; theme=dark"}, ""},
		{"an AWS secret access key that starts with +", join("aws_secret_access", "_key=", awsSecret), []string{awsSecret}, ""},
		// After a left-out word, where the line prints the start of a word longer than its budget.
		{"an Azure account key that starts with /", join("… Account", "Key=", accountKey, ";EndpointSuffix=core.windows.net"), []string{accountKey}, ""},
		// After a left-out word, where the line prints the start of a word longer than its budget.
		{"an OpenAI project key that ends in -", "… " + openAIDash + " ok", []string{openAIDash}, ""},
	}
}

// allowlistShapes are credentials one of gitleaks' rule allowlists matches as no secret, though
// each is one: a curl -u password that starts with x, test, token, pass, pwd or changeit, which
// curl-auth-user's allowlist `[^:]+:(?:change(?:it|me)|pass(?:word)?|pwd|test|token|\*+|x+)` reads
// with no anchor after the word; an auth token or client secret that holds Admin, one of
// generic-api-key's stopwords, which it reads as substrings, after a name no other rule reads; and
// a client secret of letters alone, which generic-api-key's allowlist `^[a-zA-Z_.-]+$` reads as a
// name.
func allowlistShapes() []Shape {
	var shapes []Shape
	for i, start := range []string{"x", "test", "token", "pass", "pwd", "changeit"} {
		login := join("deploy:", start, noise(alnum, 16, 3+4*i))
		shapes = append(shapes, Shape{"a curl -u password that starts with " + start,
			join("curl -u ", login, " https://api.example/v1"), []string{login}, "curl -s https://api.example/v1"})
	}
	authToken := join("Admin", noise(alnum, 16, 27))
	adminSecret := join("Admin", noise(alnum, 16, 33))
	letters := noise(upper+lower, 20, 11)
	return append(shapes,
		Shape{"an auth token that holds a stopword", join("auth", "_token=", authToken, " ok"), []string{authToken}, ""},
		Shape{"a client secret that holds a stopword", join("client_sec", "ret=", adminSecret, " ok"), []string{adminSecret}, ""},
		Shape{"a client secret of letters alone", join("client_sec", "ret=", letters, " ok"), []string{letters}, ""},
	)
}

// lowEntropyShapes are assigned secrets of low entropy, which generic-api-key's entropy gate
// skips: a short value of a client secret, an API token, an API key or a secret key, of ten to
// sixteen characters, one of letters alone, and a service account key's private_key_id.
func lowEntropyShapes() []Shape {
	clientSecret := noise(alnum, 10, 21)
	apiToken := join("Kq7m", "Zx2w", "Kq7m")
	apiKey := join("Rt5n", "Hy8c", "Rt5n")
	secretKey := join("Wn4P", "z8Wn", "4Pz8", "LrLr")
	letters := join("QwEr", "QwEr", "TyUi", "TyUi")
	keyID := strings.Repeat(join("dead", "beef"), 5)
	return []Shape{
		{"a client secret of 10 characters", join("client_sec", "ret=", clientSecret, " ok"), []string{clientSecret}, ""},
		{"an API token of 12 characters", join("API_TO", "KEN=", apiToken, " ok"), []string{apiToken}, ""},
		{"an API key of 12 characters", join("api", "_key=", apiKey, " ok"), []string{apiKey}, ""},
		{"a secret key of 16 characters", join("SECRET", "_KEY=", secretKey, " ok"), []string{secretKey}, ""},
		{"a client secret of letters alone of low entropy", join("client_sec", "ret=", letters, " ok"), []string{letters}, ""},
		{"a private_key_id of low entropy", join(`"private_`, `key_id": "`, keyID, `",`), []string{keyID}, ""},
	}
}

// curlShapes are credentials a curl command's option takes, written on one line: a cookie after a
// cluster of short options that ends in b, and one attached to its -b; a client key's passphrase
// after --pass; a certificate and its password after -E; a TLS password after --tlspassword; and a
// bearer token after --oauth2-bearer.
func curlShapes() []Shape {
	cluster := noise(alnum, 26, 29)
	attached := noise(alnum, 26, 31)
	phrase := noise(alnum, 14, 35)
	certPassword := noise(alnum, 14, 43)
	tlsPassword := noise(alnum, 14, 47)
	bearer := noise(alnum, 24, 39)
	proxyPassword := noise(alnum, 14, 45)
	return []Shape{
		{"a cookie after a curl option cluster that ends in b", join("curl -sb sid=", cluster, " https://app.example/api"),
			[]string{"sid=" + cluster}, "curl -s -o out.bin https://app.example/api"},
		{"a cookie attached to a curl -b", join("curl -bsid=", attached, " https://app.example/api"), []string{"sid=" + attached}, ""},
		{"a passphrase after curl --pass", join("curl --key client.key --pa", "ss ", phrase, " https://app.example/api"), []string{phrase},
			"curl --key client.key https://app.example/api"},
		{"a certificate and its password after curl -E", join("curl -E client.pem:", certPassword, " https://app.example/api"),
			[]string{"client.pem:" + certPassword}, "curl -X GET https://app.example/api"},
		{"a TLS password after curl --tlspassword", join("curl --tlsuser deploy --tlspass", "word ", tlsPassword, " https://app.example/api"),
			[]string{tlsPassword}, ""},
		{"a token after curl --oauth2-bearer", join("curl --oauth2-", "bearer ", bearer, " https://app.example/api"), []string{bearer}, ""},
		{"a proxy's user and password after curl -x", join("curl -x deploy:", proxyPassword, "@proxy.example:8080 https://app.example/api"),
			[]string{"deploy:" + proxyPassword + "@proxy.example:8080"}, ""},
		{"a proxy's user and password after curl --proxy", join("curl --proxy deploy:", proxyPassword, "@proxy.example:8080 https://app.example/api"),
			[]string{"deploy:" + proxyPassword + "@proxy.example:8080"}, ""},
		{"a proxy's user and password after curl --preproxy", join("curl --preproxy deploy:", proxyPassword, "@socks.example:1080 https://app.example/api"),
			[]string{"deploy:" + proxyPassword + "@socks.example:1080"}, ""},
		{"a token after curl --oauth2, an abbreviation", join("curl --oauth", "2 ", bearer, " https://app.example/api"), []string{bearer}, ""},
		{"a password after curl --proxy-us, an abbreviation", join("curl --proxy-us deploy:", proxyPassword, " https://app.example/api"),
			[]string{"deploy:" + proxyPassword}, ""},
		{"a password after curl --proxy-u, a shorter abbreviation", join("curl --proxy-u deploy:", proxyPassword, " https://app.example/api"),
			[]string{"deploy:" + proxyPassword}, "curl --proxy-header X-Trace:1 https://app.example/api"},
	}
}

// assignedShapes are secrets assigned to a name that says it holds one, which no length or entropy
// gate may let through: a short value of SECRET, API_KEY and GITHUB_TOKEN; a value of DB_PASS,
// SMTP_PASS and GPG_PASSPHRASE, names no other rule reads; values shaped like a host name after
// api_key, client_secret, SECRET_KEY and token; a short or low-entropy value of a bare token
// assigned with =, and of a name that ends in _key, -key or .key (HMAC_KEY, ACCESS_KEY,
// ENCRYPTION_KEY); passwords and keys shaped like a Dispatch key or a repository, which only a name
// that names an issue's or a project's key, or a repository's key (deploy_key), makes one; and a
// quoted ssh key after deploy_key, which no repository allowlist reads.
func assignedShapes() []Shape {
	shortKey := noise(alnum, 8, 49)
	shortToken := noise(alnum, 9, 51)
	dbPass := noise(alnum, 12, 53)
	smtpPass := noise(alnum, 12, 55)
	gpgPhrase := noise(alnum, 12, 57)
	dotted := join("abc", ".def", ".gh")
	randomHost := join("q6rng93e", ".nqbhtp", ".vk")
	phrase := join("correct", ".horse", ".battery", ".staple")
	lowerLetters := join("mzxwqk", ".plorbt")
	base32Host := join("mzxw6ytb", ".orsxg5a", ".nbswy")
	bareToken := noise(alnum, 9, 59)
	bareTokenLow := join("Rq4w", "Tz8n", "Rq4w")
	hmacKey := noise(alnum, 10, 61)
	accessKey := join("Mk3v", "Lp9s", "Mk3v")
	encryptionKey := join("Dn6b", "Wq2z", "Dn6b", "Wq2z")
	signingKey := noise(alnum, 10, 33)
	appKey := noise(alnum, 10, 41)
	winter := join("WIN", "TER-", "2025")
	admin := join("ADM", "IN-", "1234")
	abcd := join("AB", "CD-", "12345")
	slugPass := join("ab12", "/cd34")
	slugKey := join("xyz", "/abc")
	slugAPI := join("x4BI", "/Pwdk")
	slugHMAC := join("Zx9Q", "/p2Lm7R")
	sshKey := join("ssh-ed", "25519 AAAAC3Nza", "C1lZDI1NTE5AAAAI", noise(base64, 43, 13))
	return []Shape{
		{"a short SECRET", join("SEC", "RET=", "hunter", "2", " ok"), []string{"hunter2"}, "tests pass: 12 of 12"},
		{"a short API_KEY", join("API", "_KEY=", shortKey, " ok"), []string{shortKey}, ""},
		{"a short GITHUB_TOKEN", join("GITHUB_TO", "KEN=", shortToken, " ok"), []string{shortToken}, ""},
		{"a DB_PASS", join("DB_PA", "SS=", dbPass, " ok"), []string{dbPass}, ""},
		{"an SMTP_PASS", join("SMTP_PA", "SS=", smtpPass, " ok"), []string{smtpPass}, ""},
		{"a GPG_PASSPHRASE", join("GPG_PASS", "PHRASE=", gpgPhrase, " ok"), []string{gpgPhrase}, ""},
		{"an api_key shaped like a host name", join("api", "_key=", dotted, " ok"), []string{dotted}, ""},
		{"a random api_key shaped like a host name", join("api", "_key=", randomHost, " ok"), []string{randomHost}, ""},
		{"a dotted passphrase after SECRET_KEY", join("SECRET", "_KEY=", phrase, " ok"), []string{phrase}, ""},
		{"a client secret shaped like a host name", join("client_sec", "ret: ", lowerLetters, " ok"), []string{lowerLetters}, ""},
		{"a base32 token shaped like a host name", join("tok", "en=", base32Host, " ok"), []string{base32Host}, ""},
		{"a short token assigned with =", join("tok", "en=", bareToken, " ok"), []string{bareToken}, "token: theorem-labs/agent-infra"},
		{"a token of 12 of low entropy assigned with =", join("tok", "en = ", bareTokenLow, " ok"), []string{bareTokenLow}, ""},
		{"an HMAC_KEY of 10", join("HMAC", "_KEY=", hmacKey, " ok"), []string{hmacKey}, "issue key: INFRA-4192 shows done"},
		{"an ACCESS_KEY of 12 of low entropy", join("ACCESS", "_KEY=", accessKey, " ok"), []string{accessKey}, ""},
		{"an ENCRYPTION_KEY of 16 of low entropy", join("ENCRYPTION", "_KEY=", encryptionKey, " ok"), []string{encryptionKey}, ""},
		{"a signing-key of 10", join("signing", "-key=", signingKey, " ok"), []string{signingKey}, ""},
		{"an app.key of 10", join("app", ".key: ", appKey, " ok"), []string{appKey}, ""},
		{"a password shaped like a Dispatch key", join("pass", "word=", winter, " ok"), []string{winter}, "issue_key=INFRA-4192"},
		{"a --password flag shaped like a Dispatch key", join("mysql --pass", "word=", admin, " -h db.example"), []string{admin}, ""},
		{"a DB_PASS shaped like a Dispatch key", join("DB_PA", "SS=", abcd, " ok"), []string{abcd}, ""},
		{"a DB_PASS shaped like a repository slug", join("DB_PA", "SS=", slugPass, " ok"), []string{slugPass}, "deploy_key: theorem-labs/agent-infra"},
		{"an ssh key quoted after deploy_key", join("deploy", `_key: "`, sshKey, `"`), []string{sshKey}, ""},
		{"an api_key shaped like a repository slug", join("api", "_key=", slugPass, " ok"), []string{slugPass}, "repo_key: theorem-labs/agent-infra"},
		{"a private_key shaped like a repository slug", join("private", "_key=", slugKey, " ok"), []string{slugKey}, ""},
		{"an API_KEY shaped like a repository slug", join("API", "_KEY=", slugAPI, " ok"), []string{slugAPI}, ""},
		{"an HMAC_KEY shaped like a repository slug", join("HMAC", "_KEY=", slugHMAC, " ok"), []string{slugHMAC}, ""},
	}
}

// Readable are texts that hold no credential and must stay as written: commit SHAs, whole and
// short, where a result line names them; the -b of a command that is not curl; curls whose options
// take no credential; a URL whose query names no credential; links to an issue; Dispatch keys and
// Theorem names after a label that holds a key's word (issue key:, auth:, credentials:); Dispatch
// keys after a name that names an issue's or a project's key (issue_key=, --project-key=); and
// hosts after a label that ends in a host's word (auth host:, api_base=, token_endpoint:,
// secret_manager_host=). A host after a label that names no host (auth: <host>, token=<host>) is
// hidden, which costs a result line a host name and nothing more. A rule of any 40 base64
// characters, which an AWS secret key is, would hide each SHA.
func Readable() []string {
	sha := noise(hex, 40, 2)
	return []string{
		"rebased onto " + sha + " and reran",
		"commit " + sha,
		"HEAD is now at " + sha[:12] + " fix the line",
		"git checkout -b fix/session-cookie",
		"curl -s -o out.bin https://app.example/api",
		"curl --cookie-jar jar.txt https://app.example/api",
		"curl -c jar.txt https://app.example/api",
		"fetched https://api.example/v1?api_version=2&page=3 ok",
		"see https://github.com/cybermonklabs/legion/issues/9740",
		"see dispatch://INFRA-4192 and INFRA-4192",
		"theorem-labs/agent-infra#4173 on dispatch.theorem.dev for sami@theorem.dev",
		"issue key: INFRA-4192 shows done",
		"key=INFRA-4192",
		"api: INFRA-4192",
		"auth: theorem-labs-bot",
		"secret store: theorem-prod-secrets",
		"credentials: theorem-ci",
		"dispatch read --key=INFRA-4192",
		"the Dispatch key: LEGION-551 is done",
		"Author: theorem-labs-bot",
		"access: theorem-labs",
		"api_version=2024-06-01 and page=3",
		"token budget: 1500000000",
		"tokens used: 1234567890",
		"access_level=maintainer",
		"monkey: abcdefghijk",
		"auth host: dispatch.theorem.dev",
		"token audience: dispatch.theorem.dev",
		"api host: agent-infra.theorem.dev answered 200",
		"api_base=dispatch.theorem.dev",
		"token issuer: accounts.google.com",
		"token audience: theorem.dev",
		"gh pr view 4173 -R theorem-labs/agent-infra",
		"dispatch read --issue INFRA-4192 --host dispatch.theorem.dev",
		"tests pass: 12 of 12",
		"token: theorem-labs/agent-infra",
		"issue_key=INFRA-4192",
		`{"issue_key": "INFRA-4192", "max_tokens": 4096}`,
		"dispatch read --key=INFRA-4192 --format json",
		`{"project_key": "INFRA", "parent_key": "INFRA-4192"}`,
		"project_key: INFRA",
		"dispatch issue create --project-key=LEGION",
		"epic-key=LEGION-12",
		"token_audience=dispatch.theorem.dev",
		"TOKEN_HOST=auth.theorem.dev",
		"token_endpoint: oauth2.googleapis.com",
		"secret_manager_host=secretmanager.googleapis.com",
		"deploy_key: theorem-labs/agent-infra",
		"commit " + sha[:12] + " on legion/INFRA-4192",
	}
}
