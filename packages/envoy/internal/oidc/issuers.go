package oidc

import (
	"context"
	"crypto"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// NamedIssuer is one issuer of an IssuerSet: the name a deployment's configuration gives it, empty
// for the one issuer of a set written as a bare URL, and the URL a token of it names as its iss.
type NamedIssuer struct {
	Name, URL string
}

// issuerNamePattern is the form of an issuer's name in a setting of named issuers: lowercase
// letters, digits and hyphens, at most 64.
var issuerNamePattern = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// ParseNamedIssuers reads setting's issuers from value, trimmed: comma-separated <name>=<issuer
// URL> entries, in order, or one bare issuer URL, the list's one issuer with an empty name, which is
// taken as written but for the refusal every issuer setting makes (IssuerRefusal), so a deployment
// that names its one issuer that way boots on the value it holds. An entry is bare when it holds no
// "=" or a ":" before its first one, since a name holds no ":" and a URL's scheme does, so a URL
// with "=" in its path is still one bare URL. It refuses, naming setting, and an entry by its place
// in the list, never any URL of the value, where a credential can be pasted (IssuerRefusal): an
// issuer URL IssuerRefusal refuses, a bare URL being refused by the setting alone, as every issuer
// setting's is; an entry not of the form (an empty one, a name not of issuerNamePattern, a URL not
// absolute http(s)); two entries of one name, which it names; two of one URL, whose two names it
// names; and a bare URL beside other entries, which would leave an issuer no entry of another
// setting can name. Each name a refusal quotes has passed issuerNamePattern first. Empty answers no
// issuer.
func ParseNamedIssuers(setting, value string) ([]NamedIssuer, error) {
	if value == "" {
		return nil, nil
	}
	texts := strings.Split(value, ",")
	var issuers []NamedIssuer
	for i, text := range texts {
		text = strings.TrimSpace(text)
		entry := fmt.Sprintf("%s entry %d", setting, i+1)
		name, issuer, named := strings.Cut(text, "=")
		switch {
		case text == "":
			return nil, issuerForm(entry)
		case !named || strings.Contains(name, ":"):
			if len(texts) > 1 {
				return nil, fmt.Errorf("%s gives its issuer no name beside other entries: with more than one issuer, each entry is <name>=<issuer URL>, so an entry of another setting can name it", entry)
			}
			if err := IssuerRefusal(setting, text); err != nil {
				return nil, err
			}
			return []NamedIssuer{{URL: text}}, nil
		}
		if err := IssuerRefusal(entry, issuer); err != nil {
			return nil, err
		}
		if !issuerNamePattern.MatchString(name) || !httpURL(issuer) {
			return nil, issuerForm(entry)
		}
		// issuers holds every entry before this one, in order, so the other's place is j+1.
		for j, other := range issuers {
			if other.Name == name {
				return nil, fmt.Errorf("%s entries %d and %d give the name %s to two issuers; a name is one issuer, so give each issuer its own", setting, j+1, i+1, name)
			}
			if other.URL == issuer {
				return nil, fmt.Errorf("%s entries %d and %d name one issuer URL, as %s and as %s; each issuer is one entry, so name it once", setting, j+1, i+1, other.Name, name)
			}
		}
		issuers = append(issuers, NamedIssuer{Name: name, URL: issuer})
	}
	return issuers, nil
}

// issuerForm is the refusal of an entry of a setting of named issuers that is not of the form,
// named by its place in the list (entry) and never by its text.
func issuerForm(entry string) error {
	return fmt.Errorf("%s must be <name>=<issuer URL>, the name lowercase letters, digits and hyphens, at most 64, and the URL absolute http(s): the setting is one issuer URL or comma-separated such entries", entry)
}

func httpURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
}

// IssuerNames lists issuers' names, in order, for a refusal of a name the list does not hold.
func IssuerNames(issuers []NamedIssuer) string {
	names := make([]string, 0, len(issuers))
	for _, issuer := range issuers {
		names = append(names, issuer.Name)
	}
	return strings.Join(names, ", ")
}

// IssuerName is the name of the issuer of issuers, a setting's list in its order, whose URL is
// url: the URL a row records as the issuer whose token made it, such as a token login's launcher
// credential or a pod's enrollment. A row that records none (nil) was written before rows recorded
// one, when the setting named one issuer, which stays its first; read against no list, it is the
// issuer of no name. A URL the list does not hold is no issuer's, and so is every URL when the list
// is empty: ok is false.
func IssuerName(issuers []NamedIssuer, url *string) (name string, ok bool) {
	switch {
	case url == nil && len(issuers) == 0:
		return "", true
	case url == nil:
		return issuers[0].Name, true
	}
	for _, issuer := range issuers {
		if issuer.URL == *url {
			return issuer.Name, true
		}
	}
	return "", false
}

// NamesIssuer reports whether names, the issuer names an account entry gives, take a token of the
// issuer named issuer: one of names, or, for an entry that names none, the issuer of no name, the
// one issuer of a bare-URL setting or of a provider that names no issuers. A token of a named
// issuer is taken only by an entry that names it.
func NamesIssuer(names []string, issuer string) bool {
	if len(names) == 0 {
		return issuer == ""
	}
	return slices.Contains(names, issuer)
}

// IssuerSet reads the key sets of several named issuers, such as the issuers of the projected
// ServiceAccount tokens of several Kubernetes clusters, each its own issuer: for each issuer, one
// discovery of its key set (NewKeys), read when first needed or in the background, so an issuer
// that cannot be read stops no other. A caller checks a token of an issuer of the set with a
// Verifier over that issuer's keys as the set reads them (NewWithKeysFor over Key), picking the
// issuer by the token's iss read without trusting it (UnverifiedIssuer), so a token of one issuer
// never makes the set read another issuer.
type IssuerSet struct {
	entries []issuerEntry
}

// issuerEntry is one issuer of a set and the discovery of its key set.
type issuerEntry struct {
	issuer NamedIssuer
	keys   *discovery[*Keys]
}

// NewIssuerSet returns a set reading the key set of each of issuers, and reads nothing.
// failureSpacing is each issuer's key set's Keys.FailureSpacing: after a failed read of it, no
// other read is made for that long, as DefaultKeysFailureSpacing spaces a key set NewKeys reads;
// zero spaces nothing. The issuers' URLs are distinct, as the configuration that names them
// refuses a repeated one; Key of a URL listed twice reads the first. options change when the set
// reads an issuer's discovery document again after a failed read, as NewLazyVerifier's do, and
// WithWaitArm arms each issuer's discovery read, its key-set reads and Boot's tries; with none the
// set keeps this package's own timings and bounds.
func NewIssuerSet(issuers []NamedIssuer, failureSpacing time.Duration, options ...LazyOption) *IssuerSet {
	settings := lazyOptionsOf(options)
	set := &IssuerSet{entries: make([]issuerEntry, 0, len(issuers))}
	for _, issuer := range issuers {
		set.entries = append(set.entries, issuerEntry{
			issuer: issuer,
			keys: newDiscovery(issuer.URL, func(ctx context.Context) (*Keys, error) {
				keys, err := newKeys(ctx, issuer.URL, settings.arm)
				if err != nil {
					return nil, err
				}
				keys.FailureSpacing = failureSpacing
				return keys, nil
			}, settings),
		})
	}
	return set
}

// Key answers the key the issuer of the set whose URL is issuer publishes under kid for alg, from
// that issuer's key set (Keys.Key), discovering the issuer first when it is not and an attempt is
// due: for a Verifier of that issuer over the set (NewWithKeysFor), as the broker checks a
// cluster's tokens, and for a caller that needs the key itself, as the RFC 8693 token exchange
// does. An issuer the set does not name is ErrIssuer, and reads nothing. Its error matches
// ErrIssuerUnavailable while the issuer's discovery document has not been read, and where Keys.Key
// answers ErrKeySet, since a key set that cannot be read decides nothing about the token, as a
// Verifier classifies the same error. Every other error is Keys.Key's.
func (s *IssuerSet) Key(ctx context.Context, issuer, kid, alg string) (crypto.PublicKey, error) {
	entry, err := s.entry(issuer)
	if err != nil {
		return nil, err
	}
	keys, err := entry.keys.discover(ctx)
	if err != nil {
		return nil, err
	}
	key, err := keys.Key(ctx, kid, alg)
	if errors.Is(err, ErrKeySet) {
		return nil, fmt.Errorf("%w: %w", ErrIssuerUnavailable, err)
	}
	return key, err
}

// entry is the entry of the set whose issuer's URL is url, and ErrIssuer for a URL no issuer of
// the set names.
func (s *IssuerSet) entry(url string) (issuerEntry, error) {
	for _, entry := range s.entries {
		if entry.issuer.URL == url {
			return entry, nil
		}
	}
	return issuerEntry{}, fmt.Errorf("%w: %q, which no issuer of the set names", ErrIssuer, url)
}

// IssuerRead is one issuer of a set and whether its discovery document has been read.
type IssuerRead struct {
	Issuer NamedIssuer
	Read   bool
}

// Boot tries every issuer's discovery at once, each try bounded by discoveryAttemptTimeout or by
// the set's arm (WithWaitArm), and answers, in the set's order, each issuer and whether it was
// read. A failed try is no error of Boot's: Run reads that issuer in the background, and until
// then its keys are ErrIssuerUnavailable.
func (s *IssuerSet) Boot(ctx context.Context) []IssuerRead {
	reads := make([]IssuerRead, len(s.entries))
	var wg sync.WaitGroup
	for i, entry := range s.entries {
		reads[i].Issuer = entry.issuer
		wg.Go(func() {
			attempt, cancel := entry.keys.attemptContext(ctx)
			defer cancel()
			_, err := entry.keys.discover(attempt)
			reads[i].Read = err == nil
		})
	}
	wg.Wait()
	return reads
}

// Run reads in the background each issuer not read when it is called (discovery.run), and calls
// read once for each of them when its read succeeds, from that issuer's own goroutine. It returns
// once every one of them is read or ctx ends.
func (s *IssuerSet) Run(ctx context.Context, read func(NamedIssuer)) {
	var wg sync.WaitGroup
	for _, entry := range s.entries {
		if entry.keys.done() {
			continue
		}
		wg.Go(func() {
			entry.keys.run(ctx)
			if entry.keys.done() {
				read(entry.issuer)
			}
		})
	}
	wg.Wait()
}

// VerifierSet verifies the tokens several named issuers issue to one audience, such as the
// projected ServiceAccount tokens of several Kubernetes clusters: one LazyVerifier for each issuer,
// each discovered when first needed or in the background, so an issuer that cannot be read stops no
// other. A token is checked by the verifier of the issuer its iss names, read without trusting it
// (UnverifiedIssuer), so a token of one issuer never makes another issuer's verifier read its
// issuer; that verifier still checks the issuer with everything else.
type VerifierSet struct {
	entries []verifierEntry
}

// verifierEntry is one issuer of a VerifierSet: the name a token of it is answered with, and its
// verifier, which holds its URL.
type verifierEntry struct {
	name     string
	verifier *LazyVerifier
}

// NewVerifierSet returns a set verifying the tokens each of issuers issues to audience, and reads
// nothing. The issuers' URLs are distinct, as ParseNamedIssuers refuses a repeated one. options are
// each issuer's verifier's (NewLazyVerifier).
func NewVerifierSet(issuers []NamedIssuer, audience string, options ...LazyOption) *VerifierSet {
	set := &VerifierSet{entries: make([]verifierEntry, len(issuers))}
	for i, issuer := range issuers {
		set.entries[i] = verifierEntry{name: issuer.Name, verifier: NewLazyVerifier(issuer.URL, audience, options...)}
	}
	return set
}

// Verify answers the name of the issuer of the set whose verifier took raw, empty for the one
// issuer of a bare-URL setting, and that verifier's claims (LazyVerifier.Verify). A raw whose claim
// set cannot be read is ErrMalformed, and one whose iss names no issuer of the set is ErrIssuer,
// each before any issuer is read; every other error is that verifier's, ErrIssuerUnavailable while
// its issuer has not been discovered.
func (s *VerifierSet) Verify(ctx context.Context, raw string) (string, Claims, error) {
	return s.VerifyClaims(ctx, raw)
}

// VerifyClaims is Verify that also decodes the verified payload into each of into, as
// LazyVerifier.VerifyClaims does, such as a projected token's jti and its pod's uid.
func (s *VerifierSet) VerifyClaims(ctx context.Context, raw string, into ...any) (string, Claims, error) {
	iss, err := UnverifiedIssuer(raw)
	if err != nil {
		return "", Claims{}, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	for _, entry := range s.entries {
		if issuerNamed(entry.verifier.discovery.issuer, iss) {
			claims, err := entry.verifier.VerifyClaims(ctx, raw, into...)
			return entry.name, claims, err
		}
	}
	return "", Claims{}, fmt.Errorf("%w: its iss names no issuer of the set", ErrIssuer)
}

// Discover reads the discovery document of each issuer not yet read, all at once; its error joins
// each issuer's that failed, each matching ErrIssuerUnavailable.
func (s *VerifierSet) Discover(ctx context.Context) error {
	errs := make([]error, len(s.entries))
	var wg sync.WaitGroup
	for i, entry := range s.entries {
		wg.Go(func() { errs[i] = entry.verifier.Discover(ctx) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Discovered reports whether every issuer's discovery document has been read.
func (s *VerifierSet) Discovered() bool {
	return !slices.ContainsFunc(s.entries, func(entry verifierEntry) bool { return !entry.verifier.Discovered() })
}

// Run discovers each issuer in the background, each in a goroutine of its own, until each succeeds
// or ctx ends (LazyVerifier.Run).
func (s *VerifierSet) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, entry := range s.entries {
		wg.Go(func() { entry.verifier.Run(ctx) })
	}
	wg.Wait()
}
