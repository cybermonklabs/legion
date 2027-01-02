package rolelease

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Link says that Session took the place of Replaced, and that both belong to Principal. It opens the
// direct mail of Replaced to Session.
type Link struct {
	Session   string
	Replaced  string
	Principal string
	At        time.Time
}

const linkPrefix = "link."

// Links is the filter of all links.
const Links = linkPrefix + ">"

// Key is where the link stands.
func (l Link) Key() string { return linkPrefix + l.Session + "." + l.Replaced }

// LinksOf is the filter of the links to the sessions that this one replaced.
func LinksOf(session string) string { return linkPrefix + session + ".*" }

// LinksTo is the filter of the links to this session from those that replaced it.
func LinksTo(replaced string) string { return linkPrefix + "*." + replaced }

// Over says that the link counts no longer, and that the clean-up deletes it: after 30 days, which is
// longer than any message waits.
func (l Link) Over(now time.Time) bool { return now.Sub(l.At) >= linkAge }

// Chain follows the links from a session to every one that it replaced, directly or through another,
// each once. It takes only links of one principal, the one that the newest link of the session names.
// links reads the links of one session. If one read fails, there is no chain: a part of it would look
// like the whole.
func Chain(session string, now time.Time, links func(session string) ([]Link, error)) ([]Link, error) {
	return walk(session, now, links, func(l Link) string { return l.Replaced })
}

// ReplacedBy follows the links the other way, from a session to every one that replaced it, directly or
// through another, by the rules of Chain. Two sessions can each have taken a role of one session, so the
// walk can part. links reads the links to one session.
func ReplacedBy(session string, now time.Time, links func(replaced string) ([]Link, error)) ([]Link, error) {
	return walk(session, now, links, func(l Link) string { return l.Replaced })
}

func walk(session string, now time.Time, links func(session string) ([]Link, error), next func(Link) string) ([]Link, error) {
	var chain []Link
	var principal string
	named := map[string]bool{session: true}
	var follow func(session string) error
	follow = func(session string) error {
		found, err := links(session)
		if err != nil {
			return err
		}
		if principal == "" && len(found) > 0 {
			principal = slices.MaxFunc(found, func(a, b Link) int { return a.At.Compare(b.At) }).Principal
		}
		for _, l := range found {
			if l.Over(now) || named[next(l)] || l.Principal != principal {
				continue
			}
			named[next(l)] = true
			chain = append(chain, l)
			if err := follow(next(l)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := follow(session); err != nil {
		return nil, err
	}
	return chain, nil
}

type linkWire struct {
	V         int    `json:"v"`
	Session   string `json:"session"`
	Replaced  string `json:"replaced"`
	Principal string `json:"principal"`
	At        *int64 `json:"at"`
}

func (l Link) check() error {
	switch {
	case !native.ValidNativeSessionID(l.Session) || !native.ValidNativeSessionID(l.Replaced) || l.Session == l.Replaced:
		return fmt.Errorf("%q cannot replace %q", l.Session, l.Replaced)
	case l.Principal == "" || l.At.IsZero():
		return errors.New("it has no principal or no time")
	}
	return checkTimes(l.At)
}

// EncodeLink is the stored text of l.
func EncodeLink(l Link) ([]byte, error) {
	return encodeRecord("a link", l.check(), linkWire{V: recordVersion, Session: l.Session, Replaced: l.Replaced, Principal: l.Principal, At: millis(l.At)})
}

// DecodeLink reads the link that stands at key.
func DecodeLink(key string, raw []byte) (Link, error) {
	return decodeRecord("the link at "+key, raw, func(wire linkWire) Link {
		return Link{Session: wire.Session, Replaced: wire.Replaced, Principal: wire.Principal, At: instant(wire.At)}
	}, func(l Link) ([]byte, error) {
		if l.Key() != key {
			return nil, fmt.Errorf("it is the link at %s", l.Key())
		}
		return EncodeLink(l)
	})
}
