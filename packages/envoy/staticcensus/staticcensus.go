// Package staticcensus censuses the static users of a rendered NATS auth.conf: for each subject a
// family table captures, the users that can publish on it, by their publish allow minus deny
// compared as NATS subject wildcards and by the imports of their accounts. It holds the release's
// own family table (ReleasedFamilies).
//
// The deny read of `envoy-infra topology` judges static users and builders with this package's
// rules (StaticUsers.Judge, Reaches), so a stack's census and its deny read cannot disagree. The
// package imports no serving package and nothing of the infra module, so a program that requires
// only github.com/sjawhar/envoy can call it.
package staticcensus

import (
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// Family is a row of a family table: a subject the topology's streams capture, and the declared
// publishers of it, each a writer identity, with a static user of auth.conf as static:<name>.
type Family struct {
	Capture string
	Writers []string
}

// CapturePublishers is a subject a family table captures and its effective publishers among the
// static users of auth.conf: each as a row's Writers name a static user, static:<name>, or as
// nkey:<public nkey> where auth.conf gives the user no name.
type CapturePublishers struct {
	Capture    string
	Publishers []string
}

// StaticUserCensus reads the static users of one stack's rendered auth.conf, the users of its
// authorization block and of each account, and judges each row of families whose capture overlaps
// a subject of captured, the subjects the stack's streams capture, compared as NATS subject
// wildcards as the deny read matches a capture with a family, so a wider capture such as
// notifications.envoy.> judges a notifications.envoy.mailbox.> row. It returns the judged rows
// alone, in the order of families, each with each static user that can publish on the row's
// capture. A user can publish on a subject where its publish allow minus deny reaches it, or where
// that allow minus deny reaches the local subject of an import that carries the publish onto it: a
// service import of the user's account, onto its subject in the exporting account and onto each
// subject the exporting account's mappings map that subject to; a stream import another account
// takes from the user's account, onto its local subject there; and every chain of those. A mapping
// of the user's own account adds nothing, since nats-server checks the allow against the subject
// the mapping gives. A token that holds a placeholder ($1 or {{...}}) widens its subject to every
// subject from that token on.
//
// Its error names each such user of a judged row that the row's Writers do not name, and a user
// whose name auth.conf does not give is named by no row; with that error it still returns the whole
// census. Where captured overlaps no row's capture it returns an empty census and no error. It
// refuses an empty families, an empty captured, an auth.conf it cannot read and an import of
// neither one service nor one stream. The deny read of `envoy-infra topology` judges the static
// users of the hub by the same rule.
func StaticUserCensus(authConf string, families []Family, captured []string) ([]CapturePublishers, error) {
	switch {
	case len(families) == 0:
		return nil, errors.New("the family table is empty, so the census judges no capture's writers")
	case len(captured) == 0:
		return nil, errors.New("no subject is captured, so the census judges no capture's writers")
	}
	users, err := ReadStaticUsers(authConf)
	if err != nil {
		return nil, fmt.Errorf("read the static users of auth.conf: %w", err)
	}
	census := make([]CapturePublishers, 0, len(families))
	var refusals []error
	for _, row := range families {
		if !slices.ContainsFunc(captured, func(subject string) bool { return topology.SubjectsOverlap(subject, row.Capture) }) {
			continue
		}
		publishers, refused := users.Judge(row, row.Capture)
		census = append(census, CapturePublishers{Capture: row.Capture, Publishers: publishers})
		for _, reason := range refused {
			refusals = append(refusals, errors.New(reason))
		}
	}
	return census, errors.Join(refusals...)
}

var released []Family

// ReleasedFamilies returns the canonical protected families used by the release's grants.
func ReleasedFamilies() []Family {
	if released != nil {
		return slices.Clone(released)
	}
	rows := natsgrant.ProtectedFamilies()
	families := make([]Family, len(rows))
	for index, row := range rows {
		families[index] = Family{Capture: row.Capture, Writers: row.Writers}
	}
	return families
}

// ReplaceReleasedFamiliesForTest puts families in place of the release's family table, for
// ReleasedFamilies and the deny read that reads it, until restore runs. Only tests call it.
func ReplaceReleasedFamiliesForTest(families []Family) (restore func()) {
	held := released
	released = families
	return func() { released = held }
}

// StaticUsers are the static users of one rendered auth.conf, each with the subjects its publishes
// land on.
type StaticUsers struct{ users []staticUser }

// ReadStaticUsers reads the static users of a rendered auth.conf as StaticUserCensus reads them.
func ReadStaticUsers(authConf string) (StaticUsers, error) {
	users, err := staticUsersOf(authConf)
	return StaticUsers{users: users}, err
}

// ReadSelfContainedStaticUsers reads the static users as ReadStaticUsers does, of an auth.conf that is
// whole and resolved: it refuses one that includes another file or refers to a variable, even one the
// text defines, and reads no file and no value of the environment to tell. Its refusal of either
// quotes nothing of the text.
func ReadSelfContainedStaticUsers(authConf string) (StaticUsers, error) {
	if err := selfContained(authConf); err != nil {
		return StaticUsers{}, err
	}
	return ReadStaticUsers(authConf)
}

// Empty reports whether the configuration holds no static user.
func (s StaticUsers) Empty() bool { return len(s.users) == 0 }

// Judge returns each static user that can publish on subject, named as CapturePublishers names it,
// and a refusal of each one that row's Writers do not name, a user whose name auth.conf does not
// give always among them. StaticUserCensus judges each row it judges by it at the row's capture.
func (s StaticUsers) Judge(row Family, subject string) (publishers, refusals []string) {
	for _, user := range s.users {
		if !user.publishesOn(subject) {
			continue
		}
		publishers = append(publishers, user.identity())
		if user.name == "" || !slices.Contains(row.Writers, user.identity()) {
			refusals = append(refusals, fmt.Sprintf("%s, no writer of %s, can publish on it", user, row.Capture))
		}
	}
	return publishers, refusals
}

// Reaches reports whether a publish allow minus deny reaches subject, compared as NATS subject
// wildcards: an allow entry overlaps subject and no deny covers subject or that entry. An empty
// allow allows every subject. A deny that covers neither the subject nor the allow entry is judged
// as no deny: that may refuse an identity whose denies cover the overlap only together, but never
// passes one that reaches the subject.
func Reaches(allow, deny []string, subject string) bool {
	if len(allow) == 0 {
		allow = []string{">"}
	}
	for _, entry := range allow {
		if !topology.SubjectsOverlap(entry, subject) {
			continue
		}
		if !slices.ContainsFunc(deny, func(d string) bool { return contracts.FilterCovers(d, subject) || contracts.FilterCovers(d, entry) }) {
			return true
		}
	}
	return false
}
