package routes

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// caller_header_test.go holds the Dispatch-Caller header (dispatch://INFRA-7293, R2): every answer
// to a request whose credential resolved names that request's caller, in the members GET
// /api/v2/me answers the same credential, and no answer to a request with no credential or a
// refused one names anyone. The header is named here as a string, and read with a parser of
// RFC 9651's Dictionary written in this file, so the test holds the server's header to the
// standard rather than to whatever the server's own serializer writes.

// callerHeader is the header an answer names its caller in.
const callerHeader = "Dispatch-Caller"

// sfKind is the type of one bare item of a Structured Field (RFC 9651, section 3.3).
type sfKind int

const (
	sfInteger sfKind = iota
	sfDecimal
	sfString
	sfToken
	sfByteSequence
	sfBoolean
	sfDate
	sfDisplayString
)

func (kind sfKind) String() string {
	return [...]string{"integer", "decimal", "string", "token", "byte sequence", "boolean", "date", "display string"}[kind]
}

// sfBare is one bare item: its kind, and the value of that kind. An integer and a date are
// integer, a string, a token and a display string text (a display string's decoded), a byte
// sequence bytes and a boolean boolean.
type sfBare struct {
	kind    sfKind
	integer int64
	decimal float64
	text    string
	bytes   []byte
	boolean bool
}

// sfParameter is one parameter of an item or an inner list, in the order the field wrote them.
type sfParameter struct {
	key   string
	value sfBare
}

// sfItem is one item: a bare item and its parameters.
type sfItem struct {
	bare       sfBare
	parameters []sfParameter
}

// sfMember is one member's value of a Dictionary: an item, or an inner list of items (inner),
// with the parameters of the item or of the list.
type sfMember struct {
	inner      bool
	item       sfBare
	items      []sfItem
	parameters []sfParameter
}

// sfEntry is one member of a Dictionary, under its key, in the order the field wrote them. A key
// written twice is two entries here: RFC 9651 keeps the last, and the test refuses the field.
type sfEntry struct {
	key    string
	member sfMember
}

// sfParser reads one field value from field[at:].
type sfParser struct {
	field string
	at    int
}

// parseSFDictionary parses field as an RFC 9651 Dictionary (sections 4.2 and 4.2.2), failing on
// anything the RFC fails parsing on.
func parseSFDictionary(field string) ([]sfEntry, error) {
	p := &sfParser{field: field}
	p.skipSpaces()
	var entries []sfEntry
	for !p.done() {
		key, err := p.key()
		if err != nil {
			return nil, err
		}
		var member sfMember
		if p.peek() == '=' {
			p.at++
			if member, err = p.itemOrInnerList(); err != nil {
				return nil, fmt.Errorf("member %q: %w", key, err)
			}
		} else {
			member.item = sfBare{kind: sfBoolean, boolean: true}
			if member.parameters, err = p.parameters(); err != nil {
				return nil, fmt.Errorf("member %q: %w", key, err)
			}
		}
		entries = append(entries, sfEntry{key: key, member: member})
		p.skipWhitespace()
		if p.done() {
			return entries, nil
		}
		if p.peek() != ',' {
			return nil, fmt.Errorf("after member %q, %q where a comma or the end belongs", key, p.rest())
		}
		p.at++
		p.skipWhitespace()
		if p.done() {
			return nil, errors.New("a comma ends the dictionary")
		}
	}
	return entries, nil
}

func (p *sfParser) done() bool   { return p.at >= len(p.field) }
func (p *sfParser) rest() string { return p.field[p.at:] }

// peek is the byte at the parser's place, 0 at the end.
func (p *sfParser) peek() byte {
	if p.done() {
		return 0
	}
	return p.field[p.at]
}

func (p *sfParser) skipSpaces() {
	for p.peek() == ' ' {
		p.at++
	}
}

// skipWhitespace skips OWS, spaces and tabs, as a list or dictionary does between members.
func (p *sfParser) skipWhitespace() {
	for p.peek() == ' ' || p.peek() == '\t' {
		p.at++
	}
}

func sfLowerAlpha(c byte) bool { return c >= 'a' && c <= 'z' }
func sfAlpha(c byte) bool      { return sfLowerAlpha(c) || c >= 'A' && c <= 'Z' }
func sfDigit(c byte) bool      { return c >= '0' && c <= '9' }

// sfTokenChar is tchar (RFC 9110), and ':' and '/', the characters of a token past its first.
func sfTokenChar(c byte) bool {
	return sfAlpha(c) || sfDigit(c) || strings.IndexByte("!#$%&'*+-.^_`|~:/", c) >= 0
}

// key parses a key (section 4.2.3.3).
func (p *sfParser) key() (string, error) {
	start := p.at
	if c := p.peek(); !sfLowerAlpha(c) && c != '*' {
		return "", fmt.Errorf("%q where a key belongs", p.rest())
	}
	for c := p.peek(); sfLowerAlpha(c) || sfDigit(c) || strings.IndexByte("_-.*", c) >= 0; c = p.peek() {
		p.at++
	}
	return p.field[start:p.at], nil
}

// itemOrInnerList parses a member's value (section 4.2.1.1).
func (p *sfParser) itemOrInnerList() (sfMember, error) {
	if p.peek() == '(' {
		return p.innerList()
	}
	item, err := p.item()
	return sfMember{item: item.bare, parameters: item.parameters}, err
}

// innerList parses an Inner List (section 4.2.1.2).
func (p *sfParser) innerList() (sfMember, error) {
	p.at++
	member := sfMember{inner: true, items: []sfItem{}}
	for !p.done() {
		p.skipSpaces()
		if p.peek() == ')' {
			p.at++
			parameters, err := p.parameters()
			member.parameters = parameters
			return member, err
		}
		item, err := p.item()
		if err != nil {
			return member, err
		}
		member.items = append(member.items, item)
		if c := p.peek(); c != ' ' && c != ')' {
			return member, fmt.Errorf("%q where a space or the inner list's end belongs", p.rest())
		}
	}
	return member, errors.New("an inner list with no end")
}

// item parses an Item (section 4.2.3).
func (p *sfParser) item() (sfItem, error) {
	bare, err := p.bareItem()
	if err != nil {
		return sfItem{}, err
	}
	parameters, err := p.parameters()
	return sfItem{bare: bare, parameters: parameters}, err
}

// parameters parses Parameters (section 4.2.3.2).
func (p *sfParser) parameters() ([]sfParameter, error) {
	var parameters []sfParameter
	for p.peek() == ';' {
		p.at++
		p.skipSpaces()
		key, err := p.key()
		if err != nil {
			return nil, err
		}
		value := sfBare{kind: sfBoolean, boolean: true}
		if p.peek() == '=' {
			p.at++
			if value, err = p.bareItem(); err != nil {
				return nil, fmt.Errorf("parameter %q: %w", key, err)
			}
		}
		parameters = append(parameters, sfParameter{key: key, value: value})
	}
	return parameters, nil
}

// bareItem parses a Bare Item (section 4.2.3.1).
func (p *sfParser) bareItem() (sfBare, error) {
	switch c := p.peek(); {
	case c == '-' || sfDigit(c):
		return p.number()
	case c == '"':
		text, err := p.quoted()
		return sfBare{kind: sfString, text: text}, err
	case c == '*' || sfAlpha(c):
		start := p.at
		for p.at++; sfTokenChar(p.peek()); p.at++ {
		}
		return sfBare{kind: sfToken, text: p.field[start:p.at]}, nil
	case c == ':':
		return p.byteSequence()
	case c == '?':
		return p.boolean()
	case c == '@':
		p.at++
		date, err := p.number()
		if err == nil && date.kind != sfInteger {
			err = errors.New("a date that is no integer")
		}
		return sfBare{kind: sfDate, integer: date.integer}, err
	case c == '%':
		return p.displayString()
	}
	return sfBare{}, fmt.Errorf("%q where a bare item belongs", p.rest())
}

// number parses an Integer or a Decimal (section 4.2.4).
func (p *sfParser) number() (sfBare, error) {
	start := p.at
	if p.peek() == '-' {
		p.at++
	}
	if !sfDigit(p.peek()) {
		return sfBare{}, fmt.Errorf("%q where a number's digits belong", p.rest())
	}
	digits, point := 0, -1
	for ; sfDigit(p.peek()) || (p.peek() == '.' && point < 0); p.at++ {
		if p.peek() == '.' {
			if digits > 12 {
				return sfBare{}, errors.New("a decimal of more than 12 integer digits")
			}
			point = digits
			continue
		}
		digits++
		if point < 0 && digits > 15 {
			return sfBare{}, errors.New("an integer of more than 15 digits")
		}
	}
	text := p.field[start:p.at]
	if point < 0 {
		integer, err := strconv.ParseInt(text, 10, 64)
		return sfBare{kind: sfInteger, integer: integer}, err
	}
	if fraction := digits - point; fraction == 0 || fraction > 3 {
		return sfBare{}, fmt.Errorf("the decimal %q has %d fraction digits, want 1 to 3", text, fraction)
	}
	decimal, err := strconv.ParseFloat(text, 64)
	return sfBare{kind: sfDecimal, decimal: decimal}, err
}

// quoted parses a String (section 4.2.5): printable ASCII between double quotes, a backslash
// escaping only a double quote or a backslash.
func (p *sfParser) quoted() (string, error) {
	p.at++
	var text strings.Builder
	for !p.done() {
		c := p.field[p.at]
		p.at++
		switch {
		case c == '\\':
			if next := p.peek(); next != '"' && next != '\\' {
				return "", fmt.Errorf("a backslash before %q in a string", next)
			}
			text.WriteByte(p.field[p.at])
			p.at++
		case c == '"':
			return text.String(), nil
		case c < 0x20 || c > 0x7e:
			return "", fmt.Errorf("the byte %#x in a string", c)
		default:
			text.WriteByte(c)
		}
	}
	return "", errors.New("a string with no closing quote")
}

// byteSequence parses a Byte Sequence (section 4.2.7).
func (p *sfParser) byteSequence() (sfBare, error) {
	p.at++
	end := strings.IndexByte(p.rest(), ':')
	if end < 0 {
		return sfBare{}, errors.New("a byte sequence with no closing colon")
	}
	encoded := p.rest()[:end]
	p.at += end + 1
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	return sfBare{kind: sfByteSequence, bytes: decoded}, err
}

// boolean parses a Boolean (section 4.2.8).
func (p *sfParser) boolean() (sfBare, error) {
	p.at++
	switch p.peek() {
	case '1', '0':
		value := p.peek() == '1'
		p.at++
		return sfBare{kind: sfBoolean, boolean: value}, nil
	}
	return sfBare{}, fmt.Errorf("%q where a boolean's 0 or 1 belongs", p.rest())
}

// displayString parses a Display String (section 4.2.10): %"…" holding printable ASCII but '%'
// and '"', and each other byte as '%' and two lower-case hex digits, the whole UTF-8.
func (p *sfParser) displayString() (sfBare, error) {
	p.at++
	if p.peek() != '"' {
		return sfBare{}, fmt.Errorf("%q where a display string's opening quote belongs", p.rest())
	}
	p.at++
	var decoded []byte
	for !p.done() {
		c := p.field[p.at]
		p.at++
		switch {
		case c == '"':
			if !utf8.Valid(decoded) {
				return sfBare{}, errors.New("a display string that is not UTF-8")
			}
			return sfBare{kind: sfDisplayString, text: string(decoded)}, nil
		case c == '%':
			if p.at+2 > len(p.field) || strings.Trim(p.field[p.at:p.at+2], "0123456789abcdef") != "" {
				return sfBare{}, fmt.Errorf("%q where a display string's two lower-case hex digits belong", p.rest())
			}
			octet, _ := strconv.ParseUint(p.field[p.at:p.at+2], 16, 8)
			decoded = append(decoded, byte(octet))
			p.at += 2
		case c < 0x20 || c > 0x7e:
			return sfBare{}, fmt.Errorf("the byte %#x in a display string", c)
		default:
			decoded = append(decoded, c)
		}
	}
	return sfBare{}, errors.New("a display string with no closing quote")
}

// asciiPrintable is whether text is printable ASCII alone, which an sf-string carries; any other
// text the header writes as a Display String.
func asciiPrintable(text string) bool {
	for index := range len(text) {
		if text[index] < 0x20 || text[index] > 0x7e {
			return false
		}
	}
	return true
}

// sfStringDifference says how bare fails to be the text value of a member of GET /api/v2/me's
// answer: an sf-string where value is printable ASCII, a Display String otherwise, holding value.
func sfStringDifference(bare sfBare, value string) string {
	want := sfString
	if !asciiPrintable(value) {
		want = sfDisplayString
	}
	if bare.kind != want || bare.text != value {
		return fmt.Sprintf("is the %s %q, want the %s %q", bare.kind, bare.text, want, value)
	}
	return ""
}

// callerHeaderDifference says how the Dispatch-Caller values of header fail to name the caller
// GET /api/v2/me answered as me, its JSON decoded, and "" where they name it. The field is one
// line holding an RFC 9651 Dictionary whose members are me's, each key once and with no
// parameter: a member whose JSON value is null or absent is left out, a string is an sf-string or,
// where it is not printable ASCII, a Display String, an array of strings an Inner List of them (()
// for an empty one), and a boolean a Boolean.
func callerHeaderDifference(values []string, me map[string]any) string {
	if len(values) != 1 {
		return fmt.Sprintf("the answer carries %d %s lines %q, want one", len(values), callerHeader, values)
	}
	entries, err := parseSFDictionary(values[0])
	if err != nil {
		return fmt.Sprintf("%s %q is no RFC 9651 Dictionary: %v", callerHeader, values[0], err)
	}
	var problems []string
	seen := map[string]bool{}
	for _, entry := range entries {
		if seen[entry.key] {
			problems = append(problems, fmt.Sprintf("names %q twice", entry.key))
			continue
		}
		seen[entry.key] = true
		if problem := callerMemberDifference(entry.member, me[entry.key]); problem != "" {
			problems = append(problems, fmt.Sprintf("member %q %s", entry.key, problem))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(me)) {
		if value := me[key]; value != nil && !seen[key] {
			problems = append(problems, fmt.Sprintf("leaves out %q, which GET /api/v2/me answers %v", key, value))
		}
	}
	if len(problems) == 0 {
		return ""
	}
	return fmt.Sprintf("%s %q %s", callerHeader, values[0], strings.Join(problems, "; "))
}

// callerMemberDifference says how member fails to be value, the JSON value GET /api/v2/me answers
// under the member's key, as callerHeaderDifference reads them.
func callerMemberDifference(member sfMember, value any) string {
	if len(member.parameters) > 0 {
		return fmt.Sprintf("carries %d parameters, want none", len(member.parameters))
	}
	switch value := value.(type) {
	case nil:
		return "is no member of GET /api/v2/me's answer, or one it answers null"
	case string:
		if member.inner {
			return fmt.Sprintf("is an inner list, want the text %q", value)
		}
		return sfStringDifference(member.item, value)
	case bool:
		if member.inner || member.item.kind != sfBoolean || member.item.boolean != value {
			return fmt.Sprintf("is not the boolean %t", value)
		}
		return ""
	case []any:
		if !member.inner || len(member.items) != len(value) {
			return fmt.Sprintf("is not an inner list of the %d items %v", len(value), value)
		}
		for index, want := range value {
			text, ok := want.(string)
			if !ok {
				return fmt.Sprintf("GET /api/v2/me answers the item %v, which is no text", want)
			}
			item := member.items[index]
			if len(item.parameters) > 0 {
				return fmt.Sprintf("item %d carries parameters", index)
			}
			if problem := sfStringDifference(item.bare, text); problem != "" {
				return fmt.Sprintf("item %d %s", index, problem)
			}
		}
		return ""
	}
	return fmt.Sprintf("GET /api/v2/me answers %v (%T), which this test writes no member for", value, value)
}

// The people the rig signs in: alice presents every credential of the walk, bob is the second
// person of the kept comment list, and carol signs out on POST /auth/logout's row, which ends
// her sessions and so would end alice's cookie were it hers.
const (
	callerAlice = "alice@d.example"
	callerBob   = "bob@d.example"
	callerCarol = "carol@d.example"
)

const (
	// callerSharedToken is the deployment's shared agent token (DISPATCH_AGENT_TOKEN) of the
	// rig's server.
	callerSharedToken = "caller-header-shared-token"
	// callerSession is the session the rig's broker says its tokens act for, and callerProject
	// the project a session's token is held to and the rig's own project.
	callerSession = "ses_caller_header"
	callerProject = "CALL"
)

// The names of the credentials a request presents. The five a route may resolve are each a
// different caller of GET /api/v2/me: a person at a browser, a person's agent, the deployment's
// token, which is nobody's, a session's read-only token at a cut, and a session's own token.
const (
	credentialCookie   = "a signed-in person's cookie"
	credentialPersonal = "a personal token"
	credentialShared   = "the shared token"
	credentialCut      = "a broker token with a cut"
	credentialSession  = "a session's broker token"
)

// callerCredential is one credential a request presents: present puts it on a request (a broker
// token with a fresh proof of the rig's key, signed for the request's method and target), and me
// is GET /api/v2/me's answer to it, its JSON decoded, nil for a credential no route resolves.
type callerCredential struct {
	name    string
	present func(t *testing.T, request *http.Request)
	me      map[string]any
}

// callerRig is the server production mounts (mount, on a recordingMux) over a database of its
// own, with every credential a caller can present configured: a dev sign-in server's cookie
// identity, the shared token, personal tokens and a secrets broker's tokens under DPoP. Its
// origin is the dev sign-in server's loopback one, so GET /auth/_dev/signin is mounted too.
type callerRig struct {
	mux      *recordingMux
	database *store.Store
	sessions *store.PgSessionStore
	broker   *ciphertokentest.StubBroker
	// holder is the key every broker token of the rig is bound to.
	holder *ciphertokentest.Caller
	// sent counts the requests the rig built, which names each its own User-Agent and
	// Idempotency-Key.
	sent int
}

func newCallerRig(t *testing.T) *callerRig {
	t.Helper()
	database := storetest.Open(t)
	sessions := store.NewPgSessionStore(database.Pool)
	people := store.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	broker := ciphertokentest.NewStubBroker(t)
	accountToken := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(accountToken, []byte("caller-header-account-token\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's account token at the broker: %v", err)
	}
	// What cmd/dispatch passes (brokerTokenVerifier), as the api package's own rig does.
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL:         broker.Server.URL,
		Account:           ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountToken),
		Origins:           []string{devSignInOrigin},
		Replay:            store.NewDPoPProofs(database.Pool),
		Address:           auth.ForwardedAddress,
		ServesReadOnly:    true,
		ServesResults:     true,
		ServesApproveOnly: true,
	})
	if err != nil {
		t.Fatalf("build the broker token verifier: %v", err)
	}
	ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey:   testSigningKey,
		People:       people,
		Sessions:     sessions,
		Identity:     identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions},
		Store:        database,
		ServerURL:    devSignInOrigin,
		DevSignIn:    true,
		AgentTokens:  sharedAgentTokens(t, callerSharedToken),
		BrokerTokens: verifier,
		Lifetime:     t.Context(),
	}))
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	mux := &recordingMux{}
	_, background := mount(ctx, mux)
	cleanupRouterBackground(t, background)
	for _, login := range []string{callerAlice, callerBob, callerCarol} {
		if err := people.Record(t.Context(), login); err != nil {
			t.Fatalf("record %s as signed in: %v", login, err)
		}
	}
	return &callerRig{mux: mux, database: database, sessions: sessions, broker: broker, holder: ciphertokentest.NewCaller(t)}
}

// request is a request for path at the rig's origin, from a loopback peer, with body as JSON where
// it is not empty, and a User-Agent and an Idempotency-Key of its own, so its access-log line is
// found by its User-Agent and no keyed write replays another's.
func (rig *callerRig) request(method, path, body string) *http.Request {
	rig.sent++
	var reader io.Reader = http.NoBody
	if body != "" {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, devSignInOrigin+path, reader)
	request.RemoteAddr = "127.0.0.1:40000"
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("User-Agent", fmt.Sprintf("caller-header/%d", rig.sent))
	if method != http.MethodGet {
		request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("caller-header-%d", rig.sent))
	}
	return request
}

// serve answers request as the rig's mounting does.
func (rig *callerRig) serve(request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	rig.mux.ServeHTTP(response, request)
	return response
}

// send serves method on path, with body, as credential presents it, failing the test unless it
// is answered want, and answers the response.
func (rig *callerRig) send(t *testing.T, credential callerCredential, method, path, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	request := rig.request(method, path, body)
	credential.present(t, request)
	response := rig.serve(request)
	if response.Code != want {
		t.Fatalf("%s %s with %s answered %d %s, want %d", method, path, credential.name, response.Code, response.Body.String(), want)
	}
	return response
}

// cookie is a credential of login's session cookie, signed under keys at login's current session
// generation.
func (rig *callerRig) cookie(t *testing.T, name, login string, keys auth.SigningKeys) callerCredential {
	t.Helper()
	generation, err := rig.sessions.EnsureSession(t.Context(), login)
	if err != nil {
		t.Fatalf("ensure %s's session: %v", login, err)
	}
	cookie := signedInCookie(t, login, generation, keys)
	return callerCredential{name: name, present: func(_ *testing.T, request *http.Request) { request.AddCookie(cookie) }}
}

// bearer is a credential of token under the Bearer scheme.
func bearer(name, token string) callerCredential {
	return callerCredential{name: name, present: func(_ *testing.T, request *http.Request) {
		request.Header.Set("Authorization", "Bearer "+token)
	}}
}

// brokerToken is a credential of token, which the rig's broker answers as answer, under the DPoP
// scheme with a fresh proof of the rig's key for each request it is put on.
func (rig *callerRig) brokerToken(name, token string, answer ciphertoken.Introspection) callerCredential {
	rig.broker.Says(token, answer)
	return callerCredential{name: name, present: func(t *testing.T, request *http.Request) {
		t.Helper()
		signed := rig.holder.Signed(t, request.Method, devSignInOrigin+request.URL.Path, token)
		request.Header.Set("Authorization", signed.Header.Get("Authorization"))
		request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	}}
}

// personalToken mints a personal token of the person whose cookie owner is, holding scopes, and
// answers its plaintext.
func (rig *callerRig) personalToken(t *testing.T, owner callerCredential, name string, scopes ...string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"name": name, "scopes": scopes})
	if err != nil {
		t.Fatalf("encode the token's request: %v", err)
	}
	var minted struct {
		Token string `json:"token"`
	}
	response := rig.send(t, owner, http.MethodPost, "/api/v1/me/agent-tokens", string(body), http.StatusCreated)
	if err := json.Unmarshal(response.Body.Bytes(), &minted); err != nil || minted.Token == "" {
		t.Fatalf("the minted token %s answers no plaintext (%v)", response.Body.String(), err)
	}
	return minted.Token
}

// withMe is credential with me, GET /api/v2/me's answer to it, decoded.
func (rig *callerRig) withMe(t *testing.T, credential callerCredential) callerCredential {
	t.Helper()
	response := rig.send(t, credential, http.MethodGet, "/api/v2/me", "", http.StatusOK)
	if err := json.Unmarshal(response.Body.Bytes(), &credential.me); err != nil || credential.me == nil {
		t.Fatalf("GET /api/v2/me with %s answered %s, which is no JSON object (%v)", credential.name, response.Body.String(), err)
	}
	return credential
}

// callerCredentials are the credentials the walk presents. resolved are the five a route may
// resolve, alice's each, with GET /api/v2/me's answer to each; refused are a personal token nobody
// minted and alice's cookie signed under a key the server does not hold, each refused wherever it
// is read; signOut is carol's cookie, which stands for alice's on POST /auth/logout.
type callerCredentials struct {
	resolved []callerCredential
	refused  []callerCredential
	signOut  callerCredential
}

func (rig *callerRig) credentials(t *testing.T) callerCredentials {
	t.Helper()
	cookie := rig.withMe(t, rig.cookie(t, credentialCookie, callerAlice, testSigningKey))
	personal := rig.withMe(t, bearer(credentialPersonal, rig.personalToken(t, cookie, "caller-header", "person", "approve")))
	shared := rig.withMe(t, bearer(credentialShared, callerSharedToken))
	expires := time.Now().Add(time.Hour)
	// The machine login's read token with a cut, as the broker's own test holds its answer to the
	// golden file, cut an hour back and naming alice (as the api package's cutTokenAnswer).
	cutAnswer := ciphertokentest.NarrowedAnswers(t, rig.holder.JKT(), callerSession, expires.Unix())["machine-login-with-a-cut"]
	if cutAnswer.AsOf == "" {
		t.Fatal("the golden machine-login-with-a-cut answer names no cut")
	}
	cutAnswer.AsOf = time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	cutAnswer.Person = callerAlice
	cut := rig.withMe(t, rig.brokerToken(credentialCut, "caller-header-cut-token", cutAnswer))
	session := rig.withMe(t, rig.brokerToken(credentialSession, "caller-header-session-token", ciphertoken.Introspection{
		Active:       true,
		Session:      callerSession,
		Person:       callerAlice,
		ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects:     []string{callerProject},
		Scope:        "dispatch.write",
		ExpiresAt:    expires.Unix(),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   rig.holder.JKT(),
	}))
	resolved := []callerCredential{cookie, personal, shared, cut, session}
	// Each names a caller of its own, so a header naming another credential's caller fails the
	// comparison rather than passing for this one's.
	for index, one := range resolved {
		for _, other := range resolved[index+1:] {
			if reflect.DeepEqual(one.me, other.me) {
				t.Fatalf("GET /api/v2/me answers %s and %s alike, %v: the walk could not tell their headers apart", one.name, other.name, one.me)
			}
		}
	}
	return callerCredentials{
		resolved: resolved,
		refused: []callerCredential{
			bearer("a personal token nobody minted", "dsp_callerheadernobodyminted0000000000"),
			rig.cookie(t, "a cookie signed under a key the server does not hold", callerAlice, auth.SingleSigningKey("another-signing-key")),
		},
		signOut: rig.withMe(t, rig.cookie(t, credentialCookie, callerCarol, testSigningKey)),
	}
}

// callerProbe is one request the walk sends a row, once with each credential and once with none:
// its method, its path and query, and its body, "" for none.
type callerProbe struct {
	method, path, body string
}

// callerRow is what one mounted pattern resolves, and how the walk reaches it.
type callerRow struct {
	// noCaller says why the row resolves no caller, "" for a row that resolves one. A row that
	// resolves none answers no request with the header, whatever it presents.
	noCaller string
	// takes names the credentials the row resolves, each of which its probes must reach the
	// resolution of: the walk fails a probe that answers before it, since its answer then says
	// nothing of the header. Every other credential the row is sent is judged by what its
	// access-log line names: a request whose line names a caller carries that caller's header,
	// and one whose line names none carries none.
	takes  []string
	probes []callerProbe
	// socket rows are dialed as a websocket upgrade on a server of the rig's own, so the walk
	// reads the upgrade's own answer, written on the connection the socket takes.
	socket bool
	// signsOut is POST /auth/logout's row, which ends the sessions of the person whose cookie it
	// resolves: carol's cookie stands for alice's there (callerCredentials.signOut).
	signsOut bool
}

// The credentials a row of the API's table takes, by its declared auth (the index's auth): any
// resolves a person's cookie and every bearer, bearer every bearer alone, and public none of them
// for certain. A public row's requests are each judged by their access-log lines: a personal
// token and a broker token resolve on every row, before the row's own handler.
var tableRowTakes = map[string][]string{
	"any":    {credentialCookie, credentialPersonal, credentialShared, credentialCut, credentialSession},
	"bearer": {credentialPersonal, credentialShared, credentialCut, credentialSession},
	"public": nil,
}

// callerRowsBesideTheTable is every pattern mount mounts beside the API's table, with what it
// resolves. room is a document's id, which GET /ws/doc/{room} upgrades a person's socket for.
func callerRowsBesideTheTable(room string) map[string]callerRow {
	get := func(path string) []callerProbe { return []callerProbe{{method: http.MethodGet, path: path}} }
	cookieOnly := []string{credentialCookie}
	return map[string]callerRow{
		"GET /auth/whoami":  {takes: cookieOnly, probes: get("/auth/whoami")},
		"POST /auth/logout": {takes: cookieOnly, signsOut: true, probes: []callerProbe{{method: http.MethodPost, path: "/auth/logout"}}},
		githubapi.Prefix:    {takes: cookieOnly, probes: get(githubapi.Prefix + "repos/o/r/pulls/1")},
		// The document socket admits a person's cookie alone (docs' requestActor).
		"GET /ws/doc/{room}": {takes: cookieOnly, socket: true, probes: get("/ws/doc/" + room)},
		"GET /ws/live":       {takes: tableRowTakes["any"], socket: true, probes: get("/ws/live")},
		"GET /auth/start": {
			noCaller: "it sends a browser to the sign-in issuer before anyone has signed in, reading no credential",
			probes:   get("/auth/start?next=/"),
		},
		"GET /auth/callback": {
			noCaller: "it signs a person in from the issuer's answer, reading no credential the request presents",
			probes:   get("/auth/callback?code=c&state=s"),
		},
		"GET /auth/_dev/signin": {
			noCaller: "it issues the cookie of the person it names on the loopback dev server, reading no credential the request presents",
			probes:   get("/auth/_dev/signin?login=dave@d.example&next=/"),
		},
		"/": {
			noCaller: "the dashboard's files, and the JSON 404 of a path no route answers, read no credential",
			probes:   []callerProbe{{method: http.MethodGet, path: "/"}, {method: http.MethodGet, path: "/api/v1/no-such-route"}},
		},
	}
}

// probeWildcard is one wildcard of a route pattern.
var probeWildcard = regexp.MustCompile(`\{([a-z_]+)(?:\.\.\.)?\}`)

// stateProbeBodies are the bodies of the rows whose decoder reads the body before the row
// resolves its caller: each a state union, whose state names the arm that decodes the rest, so
// an empty object is refused before the caller is read.
var stateProbeBodies = map[string]string{
	"PUT /api/v2/asks/{id}/state":                          `{"state":"resolved"}`,
	"PUT /api/v2/comments/{id}/state":                      `{"state":"open"}`,
	"PUT /api/v2/messages/{id}/deliveries/{attempt}/state": `{"state":"accepted"}`,
	"PUT /api/v2/results/{id}/state":                       `{"state":"retracted","reason":"a probe"}`,
}

// tableRow is the row of the API's table pattern, declared auth: one request of the pattern's
// method on its path with every wildcard filled ("x", a whole id, or 1 for a number), a write
// carrying an empty JSON object, or a state union's state (stateProbeBodies), which the row reads
// only once its caller has resolved.
func tableRow(pattern, auth string) (callerRow, bool) {
	takes, known := tableRowTakes[auth]
	method, path, _ := strings.Cut(pattern, " ")
	path = probeWildcard.ReplaceAllStringFunc(path, func(wildcard string) string {
		switch probeWildcard.FindStringSubmatch(wildcard)[1] {
		case "number", "attempt":
			return "1"
		case "id":
			// A whole id, which the id-prefix layer passes through rather than refusing as a
			// prefix too short to resolve, before the row resolves its caller.
			return "00000000-0000-4000-8000-000000000000"
		}
		return "x"
	})
	body := ""
	if method != http.MethodGet {
		body = cmp.Or(stateProbeBodies[pattern], "{}")
	}
	return callerRow{takes: takes, probes: []callerProbe{{method: method, path: path, body: body}}}, known
}

// routeTable is every row of the API's table, "<method> <pattern>", with its declared auth, as GET
// /api/v1 and GET /api/v2 list them.
func (rig *callerRig) routeTable(t *testing.T) map[string]string {
	t.Helper()
	type indexEntry struct {
		Method string `json:"method"`
		Path   string `json:"path"`
		Auth   string `json:"auth"`
	}
	var v1 struct {
		Routes []indexEntry `json:"routes"`
	}
	var v2 struct {
		Items []indexEntry `json:"items"`
	}
	table := map[string]string{}
	for path, index := range map[string]any{"/api/v1": &v1, "/api/v2": &v2} {
		response := rig.serve(rig.request(http.MethodGet, path, ""))
		if err := json.Unmarshal(response.Body.Bytes(), index); err != nil || response.Code != http.StatusOK {
			t.Fatalf("GET %s answered %d %s (%v), want the table's index", path, response.Code, response.Body.String(), err)
		}
	}
	for _, entry := range slices.Concat(v1.Routes, v2.Items) {
		table[entry.Method+" "+entry.Path] = entry.Auth
	}
	if len(v1.Routes) == 0 || len(v2.Items) == 0 {
		t.Fatalf("the indexes list %d routes of /api/v1 and %d of /api/v2, want both versions' tables", len(v1.Routes), len(v2.Items))
	}
	return table
}

// document creates the rig's project and one document of it as owner, and answers the
// document's id: the room its socket opens.
func (rig *callerRig) document(t *testing.T, owner callerCredential) string {
	t.Helper()
	rig.send(t, owner, http.MethodPost, "/api/v1/projects", `{"key":"`+callerProject+`","name":"Caller header"}`, http.StatusCreated)
	response := rig.send(t, owner, http.MethodPost, "/api/v1/projects/"+callerProject+"/artifacts", `{"name":"caller.md","content":"# Caller\n"}`, http.StatusCreated)
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil || created.Artifact.ID == "" {
		t.Fatalf("the document's create answered %s, naming no id (%v)", response.Body.String(), err)
	}
	return created.Artifact.ID
}

// callerAnswer is what one request of the walk was answered: its status and headers, its body
// where the walk read one (counted, false for a socket's upgrade, whose answer is no body of the
// route's), and the User-Agent its access-log line is found by.
type callerAnswer struct {
	status  int
	header  http.Header
	body    []byte
	counted bool
	agent   string
}

// callerWalk sends every row its probes and keeps what fails.
type callerWalk struct {
	rig         *callerRig
	logged      *logBuffer
	credentials callerCredentials
	// server serves the rig's mounting to the socket rows' dials, made at the first.
	server   *httptest.Server
	requests int
	failures []string
}

func (walk *callerWalk) fail(at, format string, args ...any) {
	walk.failures = append(walk.failures, at+": "+fmt.Sprintf(format, args...))
}

// row sends each of row's probes once with each credential and once with none.
func (walk *callerWalk) row(t *testing.T, pattern string, row callerRow) {
	t.Helper()
	presented := slices.Clone(walk.credentials.resolved)
	if row.signsOut {
		presented[0] = walk.credentials.signOut
	}
	presented = append(presented, walk.credentials.refused...)
	for _, probe := range row.probes {
		for _, credential := range presented {
			walk.judge(t, pattern, row, probe, &credential)
		}
		walk.judge(t, pattern, row, probe, nil)
	}
}

// accessLineField reads the value of one field of an access-log line.
func accessLineField(line, name string) string {
	_, after, found := strings.Cut(line, " "+name+"=")
	if !found {
		return ""
	}
	value, _, _ := strings.Cut(after, " ")
	return value
}

// judge sends probe to the row of pattern, with credential (nil for none), and holds its answer to
// the header's contract.
func (walk *callerWalk) judge(t *testing.T, pattern string, row callerRow, probe callerProbe, credential *callerCredential) {
	t.Helper()
	walk.requests++
	name := "no credential"
	if credential != nil {
		name = credential.name
	}
	at := fmt.Sprintf("%s: %s %s with %s", pattern, probe.method, probe.path, name)
	answer, failed := walk.send(t, row, probe, credential)
	if failed != "" {
		walk.fail(at, "%s", failed)
		return
	}
	at += fmt.Sprintf(", answered %d", answer.status)
	values := answer.header.Values(callerHeader)
	if row.noCaller != "" {
		if len(values) > 0 {
			walk.fail(at, "the row resolves no caller (%s), and the answer carries %s %q", row.noCaller, callerHeader, values)
		}
		return
	}
	line := testwait.Next(t, at+": its access-log line", walk.logged.Stream(), func(line string) bool {
		return strings.Contains(line, `msg="`+accesslog.Message+`"`) && strings.Contains(line, " user_agent="+answer.agent+" ")
	})
	kind := accessLineField(line, "caller_kind")
	switch {
	case credential == nil || credential.me == nil:
		if len(values) > 0 {
			walk.fail(at, "a request with %s carries %s %q", name, callerHeader, values)
		}
	case kind != accesslog.KindAnonymous:
		if problem := callerHeaderDifference(values, credential.me); problem != "" {
			walk.fail(at, "its credential resolved (caller_kind=%s) and %s", kind, problem)
		}
	default:
		if len(values) > 0 {
			walk.fail(at, "its credential did not resolve (caller_kind=%s) and the answer carries %s %q", kind, callerHeader, values)
		}
		if slices.Contains(row.takes, name) {
			walk.fail(at, "the row takes %s and this request never resolved it (caller_kind=%s): send the row a request that reaches its caller's resolution", name, kind)
		}
	}
	if written := accessLineField(line, "bytes"); answer.counted && written != strconv.Itoa(len(answer.body)) {
		walk.fail(at, "the answer's body is %d bytes and its access-log line counts %s written beneath it", len(answer.body), written)
	}
}

// send serves probe with credential: on the rig's mounting, or, for a socket row, as an upgrade
// dialed on the walk's server. failed says why no answer came.
func (walk *callerWalk) send(t *testing.T, row callerRow, probe callerProbe, credential *callerCredential) (answer callerAnswer, failed string) {
	t.Helper()
	request := walk.rig.request(probe.method, probe.path, probe.body)
	if credential != nil {
		credential.present(t, request)
	}
	if !row.socket {
		response := walk.rig.serve(request)
		return callerAnswer{status: response.Code, header: response.Header(), body: response.Body.Bytes(), counted: true, agent: request.UserAgent()}, ""
	}
	if walk.server == nil {
		server := httptest.NewServer(walk.rig.mux)
		t.Cleanup(func() { testwait.Returns(t, "the socket rows' HTTP server to close", server.Close) })
		walk.server = server
	}
	header := http.Header{}
	for _, name := range []string{"Cookie", "Authorization", "DPoP", "User-Agent"} {
		if value := request.Header.Get(name); value != "" {
			header.Set(name, value)
		}
	}
	conn, response, err := gws.DefaultDialer.Dial("ws"+strings.TrimPrefix(walk.server.URL, "http")+probe.path, header)
	if conn != nil {
		_ = conn.Close()
	}
	if response == nil {
		return callerAnswer{}, fmt.Sprintf("the upgrade was answered nothing: %v", err)
	}
	_ = response.Body.Close()
	return callerAnswer{status: response.StatusCode, header: response.Header, agent: request.UserAgent()}, ""
}

// TestEveryAuthenticatedAnswerNamesItsCaller holds R2 of dispatch://INFRA-7293 over its class,
// every pattern the server mounts, read from the mounting itself (mount, through recordingMux): a
// pattern mounted later with no row here fails. Each row of the API's table is a row by its
// declared auth (tableRowTakes); the router's own routes, the two sockets and the dashboard's files
// are rows of callerRowsBesideTheTable. A row that resolves a caller is sent each probe with each
// of five credentials - alice's cookie, a personal token of hers, the shared token, a broker token
// of hers with a cut and a session's broker token of hers - with two refused credentials and with
// none, and each answer is held to the contract:
//
//   - an answer whose credential resolved, which its access-log line says by naming a caller, a
//     refusal after the resolution and a socket's upgrade among them, carries one Dispatch-Caller,
//     an RFC 9651 Dictionary whose members are GET /api/v2/me's for the same credential, member by
//     member (callerHeaderDifference);
//   - an answer whose line names no caller, and every answer to a refused credential or to none,
//     carries no Dispatch-Caller;
//   - each credential a row takes resolves on its probe, so no row passes by answering before its
//     caller's resolution;
//   - no answer's body differs from what the chain beneath the header wrote: its length is the
//     bytes its access-log line counted. The header's writer is outermost, outside the line, as
//     the Link writer of /api/v1 is (linkSuccessor), so a writer that added, dropped or changed a
//     body byte's count makes the two differ; a socket's upgrade has no body of the route's and is
//     not counted.
//
// A row that resolves no caller says why, and none of its answers carries the header.
func TestEveryAuthenticatedAnswerNamesItsCaller(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault, through
	// captureAccessLog), whose access-log lines say whether each request's credential resolved.
	started := time.Now()
	rig := newCallerRig(t)
	logged := captureAccessLog(t)
	credentials := rig.credentials(t)
	table := rig.routeTable(t)
	beside := callerRowsBesideTheTable(rig.document(t, credentials.resolved[0]))
	walk := &callerWalk{rig: rig, logged: logged, credentials: credentials}

	mounted := map[string]bool{}
	tableRows := 0
	for _, pattern := range rig.mux.patterns {
		mounted[pattern] = true
		auth, inTable := table[pattern]
		row, besideTable := beside[pattern]
		switch {
		case inTable && besideTable:
			walk.fail(pattern, "is a row of the API's table and a row beside it, want one row")
			continue
		case inTable:
			tableRows++
			var known bool
			if row, known = tableRow(pattern, auth); !known {
				walk.fail(pattern, "declares the auth %q, which no rule of this test reads", auth)
				continue
			}
		case !besideTable:
			walk.fail(pattern, "is mounted, and no row of this test names it: add its row, with the credentials it resolves or why it resolves none")
			continue
		}
		walk.row(t, pattern, row)
	}
	for _, pattern := range slices.Sorted(maps.Keys(beside)) {
		if !mounted[pattern] {
			walk.fail(pattern, "is a row of this test that the server does not mount")
		}
	}

	t.Logf("walked %d mounted patterns, %d of them rows of the API's table, with %d requests in %s",
		len(mounted), tableRows, walk.requests, time.Since(started).Round(time.Millisecond))
	if len(walk.failures) > 0 {
		t.Errorf("%d of the %d requests over %d mounted patterns broke the header's contract:\n%s",
			len(walk.failures), walk.requests, len(mounted), strings.Join(walk.failures, "\n"))
	}
}

// readWithLine serves GET path as credential presents it and answers the response and the
// statements its access-log line counts (db_calls).
func (rig *callerRig) readWithLine(t *testing.T, logged *logBuffer, credential callerCredential, path string) (*httptest.ResponseRecorder, int) {
	t.Helper()
	request := rig.request(http.MethodGet, path, "")
	credential.present(t, request)
	response := rig.serve(request)
	line := testwait.Next(t, "the access-log line of GET "+path+" with "+credential.name, logged.Stream(), func(line string) bool {
		return strings.Contains(line, `msg="`+accesslog.Message+`"`) && strings.Contains(line, " user_agent="+request.UserAgent()+" ")
	})
	statements, err := strconv.Atoi(accessLineField(line, "db_calls"))
	if err != nil {
		t.Fatalf("the access-log line %q counts no statements: %v", line, err)
	}
	return response, statements
}

// An issue's comment list that a person's token read is answered to another person's token, with
// no change between, from the kept answer (list_answers.go), which holds the list's bytes and no
// caller: the second answer names the second person, not the first. That the second read was
// answered from the kept answer is read off the two access-log lines: the kept answer is written
// once the list's validator is read and reads no comment, so the second read sends fewer
// statements (db_calls) than the first, which built the list. Each token is used once before, on
// GET /api/v2/me, so the two reads resolve their callers alike. The count of answers the cache
// wrote (listAnswerCache.answered) is the api package's own and no route of it answers it, so this
// package reads the line.
func TestAKeptCommentListAnswerNamesEachRequestsOwnCaller(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault, through
	// captureAccessLog), whose access-log lines count each read's statements.
	rig := newCallerRig(t)
	logged := captureAccessLog(t)
	alice := rig.cookie(t, "alice's cookie", callerAlice, testSigningKey)
	bob := rig.cookie(t, "bob's cookie", callerBob, testSigningKey)
	rig.send(t, alice, http.MethodPost, "/api/v1/projects", `{"key":"`+callerProject+`","name":"Caller header"}`, http.StatusCreated)
	created := rig.send(t, alice, http.MethodPost, "/api/v1/issues", `{"project":"`+callerProject+`","title":"A list kept for its readers"}`, http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &issue); err != nil || issue.Key == "" {
		t.Fatalf("the issue's create answered %s, naming no key (%v)", created.Body.String(), err)
	}
	for _, comment := range []string{"The first comment.", "The second comment."} {
		rig.send(t, alice, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", `{"body":"`+comment+`"}`, http.StatusCreated)
	}
	readers := []callerCredential{
		rig.withMe(t, bearer("alice's personal token", rig.personalToken(t, alice, "kept-list", "person"))),
		rig.withMe(t, bearer("bob's personal token", rig.personalToken(t, bob, "kept-list", "person"))),
	}
	if reflect.DeepEqual(readers[0].me, readers[1].me) {
		t.Fatalf("GET /api/v2/me answers alice's and bob's tokens alike, %v", readers[0].me)
	}

	path := "/api/v1/issues/" + issue.Key + "/comments"
	first, built := rig.readWithLine(t, logged, readers[0], path)
	second, kept := rig.readWithLine(t, logged, readers[1], path)
	for index, response := range []*httptest.ResponseRecorder{first, second} {
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s with %s answered %d %s, want 200", path, readers[index].name, response.Code, response.Body.String())
		}
	}
	if !bytes.Equal(first.Body.Bytes(), second.Body.Bytes()) || first.Header().Get("ETag") == "" || first.Header().Get("ETag") != second.Header().Get("ETag") {
		t.Fatalf("the two reads of one list with no change between answered %s under %q and %s under %q, want one answer under one ETag",
			first.Body.String(), first.Header().Get("ETag"), second.Body.String(), second.Header().Get("ETag"))
	}
	if kept >= built {
		t.Fatalf("the second read sent %d statements and the first, which built the list, %d: the second was not answered from the kept answer", kept, built)
	}
	for index, response := range []*httptest.ResponseRecorder{first, second} {
		if problem := callerHeaderDifference(response.Header().Values(callerHeader), readers[index].me); problem != "" {
			t.Errorf("the read of the comment list with %s (sending %d statements): %s", readers[index].name, []int{built, kept}[index], problem)
		}
	}
}

// A write sent twice under one Idempotency-Key, the second time with another credential of the
// same person, is answered the second time from what the key kept (request_keys.go):
// Idempotency-Replayed: ?1 and the first answer's body. The key keeps no caller, so the replay
// names the credential that sent it, whose GET /api/v2/me answer differs from the first's by its
// scopes.
func TestAKeyedReplayNamesTheReplayingCredential(t *testing.T) {
	t.Parallel()
	rig := newCallerRig(t)
	alice := rig.cookie(t, "alice's cookie", callerAlice, testSigningKey)
	made := rig.withMe(t, bearer("alice's token holding person", rig.personalToken(t, alice, "first", "person")))
	replaying := rig.withMe(t, bearer("alice's token holding person and approve", rig.personalToken(t, alice, "second", "person", "approve")))
	if reflect.DeepEqual(made.me, replaying.me) {
		t.Fatalf("GET /api/v2/me answers alice's two tokens alike, %v: the replay's header could not tell them apart", made.me)
	}
	const key = "caller-header-replay"
	send := func(credential callerCredential) *httptest.ResponseRecorder {
		request := rig.request(http.MethodPost, "/api/v1/projects", `{"key":"RPLY","name":"Replayed","actor":{"kind":"session","id":"ses_replay"}}`)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		credential.present(t, request)
		return rig.serve(request)
	}

	first := send(made)
	if first.Code != http.StatusCreated || first.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Fatalf("the write answered %d %s (%s: %q), want 201 and no replay", first.Code, first.Body.String(),
			contracts.IdempotencyReplayedHeader, first.Header().Get(contracts.IdempotencyReplayedHeader))
	}
	replay := send(replaying)
	if replay.Code != first.Code || replay.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" || !bytes.Equal(replay.Body.Bytes(), first.Body.Bytes()) {
		t.Fatalf("the write sent again under its key answered %d %s (%s: %q), want the first answer's %d %s replayed (?1)",
			replay.Code, replay.Body.String(), contracts.IdempotencyReplayedHeader, replay.Header().Get(contracts.IdempotencyReplayedHeader), first.Code, first.Body.String())
	}
	if problem := callerHeaderDifference(first.Header().Values(callerHeader), made.me); problem != "" {
		t.Errorf("the first answer, to %s: %s", made.name, problem)
	}
	if problem := callerHeaderDifference(replay.Header().Values(callerHeader), replaying.me); problem != "" {
		t.Errorf("the replay, to %s: %s", replaying.name, problem)
	}
}
