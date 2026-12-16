package redact

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// shaped joins parts into one fixture credential. Each fixture is written in pieces so no line of
// this file holds a whole credential shape for a scanner to report, and none is a real credential:
// its random-looking part spells NotASecret.
func shaped(parts ...string) string { return strings.Join(parts, "") }

// credentialRow is one shape of the table as the tests below read it: a text holding the whole
// credential, the secret part of it Credentials finds (all of a token, a URL's password alone, a
// query parameter's value alone), and a near miss, a text one step short of the shape that
// Credentials does not find.
type credentialRow struct {
	name, text, found, nearMiss string
}

// credentialRows is a row for every shape of the table, prefixed tokens and whole shapes alike.
func credentialRows() []credentialRow {
	body := strings.Repeat("NotASecret", 10)
	return []credentialRow{
		{"a GitHub token", "token " + shaped("gh", "p_", body[:36]) + " end", shaped("gh", "p_", body[:36]), "token " + shaped("gh", "p_", body[:35]) + " end"},
		{"a fine-grained GitHub token", "token " + shaped("github", "_pat_", body[:22]) + " end", shaped("github", "_pat_", body[:22]), "token " + shaped("github", "_pat_", body[:21]) + " end"},
		{"an AWS access key id", "key " + shaped("AK", "IA", "NOTASECRET000000") + " end", shaped("AK", "IA", "NOTASECRET000000"), "key " + shaped("AK", "IA", "NOTASECRET00000") + " end"},
		{"a Google OAuth access token", "token " + shaped("ya", "29.", "NotASecret-token_0") + " end", shaped("ya", "29.", "NotASecret-token_0"), "token " + shaped("ya", "29.") + " end"},
		{"a Slack d cookie", "d=" + shaped("xo", "xd-", "NotA%2FSecret%3D") + " end", shaped("xo", "xd-", "NotA%2FSecret%3D"), "d=" + shaped("xo", "xd-") + " end"},
		{"a Slack token", "token " + shaped("xo", "xb-", "0000-NotASecret") + " end", shaped("xo", "xb-", "0000-NotASecret"), "token " + shaped("xo", "xb") + " end"},
		{"a Dispatch agent token", "token " + shaped("ds", "p_", strings.Repeat("NotA-Secret_", 4)[:43]) + " end", shaped("ds", "p_", strings.Repeat("NotA-Secret_", 4)[:43]), "token " + shaped("ds", "p_", strings.Repeat("NotA-Secret_", 4)[:42]) + " end"},
		{"an Anthropic key", "key " + shaped("sk-", "ant-api03-", body[:14]) + " end", shaped("sk-", "ant-api03-", body[:14]), "key " + shaped("sk-", "ant-api03-", body[:13]) + " end"},
		{"a PEM private key", "key " + shaped("-----BEGIN ", "RSA PRIVATE KEY-----\nNotASecret\n-----END RSA PRIVATE KEY-----") + " end",
			shaped("-----BEGIN ", "RSA PRIVATE KEY-----\nNotASecret\n-----END RSA PRIVATE KEY-----"),
			"key " + shaped("-----BEGIN ", "PUBLIC KEY-----\nNotASecret\n-----END PUBLIC KEY-----") + " end"},
		{"a password in a URL", "cloned " + shaped("https://deploy:", "hunter2", "@db.example/x") + " end", "hunter2", "cloned " + shaped("https://deploy", "@db.example/x") + " end"},
		{"a password in a URL that holds an unescaped slash", "dial " + shaped("postgres://u:", "ab/cd", "@h/db") + " failed", "ab/cd", "dial postgres://db.example:5432/app failed"},
		{"a password in a URL that holds an unescaped @", "dial " + shaped("postgres://u:", "p@ss", "@h/db") + " failed", "p@ss", "dial postgres://db.example:5432/app as ops@db.example failed"},
		{"a credential query parameter, in any case", "fetched https://storage.example/o" + shaped("?X-Goog-", "Signature=", "NotASecret") + " end", "NotASecret", "fetched https://storage.example/o?X-Goog-Expires=600 end"},
		{"an access token query parameter", "fetched https://api.example/v1?page=2" + shaped("&access", "_token=", "NotASecret") + " end", "NotASecret", "fetched https://api.example/v1?page=2&page_token=NotASecret end"},
		{"a JWT", "bearer " + shaped("eyJ", "hbGciOiJIUzI1NiJ9.", "eyJ", "zdWIiOiJOb3RBU2VjcmV0In0.", "Not_A-SecretSig") + " end", shaped("eyJ", "hbGciOiJIUzI1NiJ9.", "eyJ", "zdWIiOiJOb3RBU2VjcmV0In0.", "Not_A-SecretSig"), "bearer " + shaped("eyJ", "hbGciOiJIUzI1NiJ9.", "eyJ", "zdWIiOiJOb3RBU2VjcmV0In0") + " end"},
	}
}

// TestCredentialsFindsEachShapeAndNoNearMiss: each shape of the table is found, at the span of its
// secret part, and its near miss is not found. Each row is reported, so a table that misses several
// shapes shows each.
func TestCredentialsFindsEachShapeAndNoNearMiss(t *testing.T) {
	t.Parallel()
	for _, row := range credentialRows() {
		t.Run(row.name, func(t *testing.T) {
			at := strings.Index(row.text, row.found)
			if want := [][]int{{at, at + len(row.found)}}; !reflect.DeepEqual(Credentials(row.text), want) {
				t.Errorf("Credentials found %v in the text, want %v, %d bytes", Credentials(row.text), want, len(row.found))
			}
			if got := Credentials(row.nearMiss); got != nil {
				t.Errorf("Credentials found %v in the near miss, want none", got)
			}
		})
	}
}

// TestEachShapeHasARowThatFailsWithoutIt: for each shape of the table, the patterns built with that
// shape left out miss the found part of at least one row of credentialRows, so that row fails were
// the shape taken out of the table. The control runs the same check over the table with a token
// shape no row holds added to it, and the check must name that shape.
func TestEachShapeHasARowThatFailsWithoutIt(t *testing.T) {
	t.Parallel()
	missed := func(tokens []credentialToken, shapes []credentialShape) int {
		whole, _ := credentialPatterns(tokens, shapes)
		count := 0
		for _, row := range credentialRows() {
			at := strings.Index(row.text, row.found)
			if !reflect.DeepEqual(credentialSpans(whole, row.text, -1), [][]int{{at, at + len(row.found)}}) {
				count++
			}
		}
		return count
	}
	// unrowed is every shape of tokens and shapes whose removal misses no row: a token by its
	// prefix, a shape by its pattern.
	unrowed := func(tokens []credentialToken, shapes []credentialShape) []string {
		var names []string
		for index, token := range tokens {
			if missed(slices.Delete(slices.Clone(tokens), index, index+1), shapes) == 0 {
				names = append(names, token.prefix)
			}
		}
		for index, shape := range shapes {
			if missed(tokens, slices.Delete(slices.Clone(shapes), index, index+1)) == 0 {
				names = append(names, shape.whole)
			}
		}
		return names
	}
	if count := missed(credentialTokens, credentialShapes); count != 0 {
		t.Fatalf("the whole table misses %d rows", count)
	}
	if names := unrowed(credentialTokens, credentialShapes); names != nil {
		t.Errorf("no row fails without %q", names)
	}
	control := append(slices.Clone(credentialTokens), credentialToken{`zz_`, `[a-z]`, 30})
	if names := unrowed(control, credentialShapes); !reflect.DeepEqual(names, []string{`zz_`}) {
		t.Errorf("the control: with a token shape no row holds added, the check names %q, want [zz_]", names)
	}
}

// TestCredentialAtEndFindsTheStartOfEachShape: the start of a credential that runs to the text's
// end, what a cut through it leaves, is found at the end for each shape whose start can be told:
// a prefixed token, a password in a URL, a credential query parameter and a JWT. The controls are
// the same starts followed by more text, which are not found at the end.
func TestCredentialAtEndFindsTheStartOfEachShape(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, start, found string }{
		{"a Dispatch agent token", shaped("ds", "p_", "NotA-S"), shaped("ds", "p_", "NotA-S")},
		{"an Anthropic key", shaped("sk-", "ant-api0"), shaped("sk-", "ant-api0")},
		{"a password in a URL", shaped("https://deploy:", "hunt"), "hunt"},
		{"a password in a URL that holds a slash", shaped("postgres://u:", "ab/c"), "ab/c"},
		{"a password in a URL that holds an @", shaped("postgres://u:", "p@s"), "p@s"},
		{"a credential query parameter", shaped("https://s.example/o?X-Amz-", "Signature=Not"), "Not"},
		{"a JWT", shaped("eyJ", "hbGciOiJIUzI1NiJ9.", "eyJz"), shaped("eyJ", "hbGciOiJIUzI1NiJ9.", "eyJz")},
	} {
		t.Run(row.name, func(t *testing.T) {
			text := "cut " + row.start
			if got, want := CredentialAtEnd(text), []int{len(text) - len(row.found), len(text)}; !reflect.DeepEqual(got, want) {
				t.Errorf("CredentialAtEnd = %v for a start cut at the end, want %v", got, want)
			}
			if got := CredentialAtEnd(text + " more"); got != nil {
				t.Errorf("CredentialAtEnd = %v for a start that does not run to the end, want none", got)
			}
		})
	}
}
