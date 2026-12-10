package oidc

import (
	"context"
	"crypto"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// NamedIssuer is one issuer of an IssuerSet: the name a deployment's configuration gives it, empty
// for the one issuer of a set written as a bare URL, and the URL a token of it names as its iss.
type NamedIssuer struct {
	Name, URL string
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
// reads an issuer's discovery document again after a failed read, as NewLazyVerifier's do,
// WithWaitArm arms each issuer's discovery read, Boot's tries and the key-set reads of a key set
// the set reads as NewKeys does, and WithKeysReader names the reader every entry discovers its key
// set through; with none the set keeps this package's own timings and bounds and reads each key
// set as NewKeys does.
func NewIssuerSet(issuers []NamedIssuer, failureSpacing time.Duration, options ...LazyOption) *IssuerSet {
	settings := lazyOptionsOf(options)
	set := &IssuerSet{entries: make([]issuerEntry, 0, len(issuers))}
	for _, issuer := range issuers {
		set.entries = append(set.entries, issuerEntry{
			issuer: issuer,
			keys: newDiscovery(issuer.URL, func(ctx context.Context) (*Keys, error) {
				var keys *Keys
				var err error
				if settings.keysReader != nil {
					keys, err = settings.keysReader(ctx, issuer.URL)
				} else {
					keys, err = newKeys(ctx, issuer.URL, settings.arm)
				}
				if err != nil {
					return nil, err
				}
				if keys.FailureSpacing != failureSpacing {
					keys.FailureSpacing = failureSpacing
				}
				return keys, nil
			}, settings),
		})
	}
	return set
}

// WithKeysReader makes read the reader an issuer set (NewIssuerSet) discovers each issuer's key
// set through, in place of NewKeys under the set's arm: every entry retains it and calls it on
// each discovery attempt's own context, bounded by discoveryAttemptTimeout or by the set's arm, so
// a provider can hand the set the boot's reader with its shared key cache and that cache's clock.
// It may be called concurrently for different issuers. The set keeps the Keys it returns and
// changes nothing of it but its FailureSpacing, and that only where it differs from the set's: a
// returned cache must have no concurrent reader if the set must change its failure spacing. The
// set's arm does not reach the key-set reads of a Keys read returns, which keep the bounds read
// gave them. A nil read restores NewKeys under the set's arm. Every other constructor ignores it.
func WithKeysReader(read func(ctx context.Context, issuer string) (*Keys, error)) LazyOption {
	return func(d *lazyOptions) {
		d.keysReader = read
	}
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
