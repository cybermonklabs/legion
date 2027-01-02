// Package staticcensus censuses the static users of a rendered NATS auth.conf: for each subject a
// family table captures, the users that can publish on it, by their publish allow minus deny
// (Reaches) and by the imports of their accounts.
//
// The package imports nothing of the infra module, so a program that requires only
// github.com/sjawhar/envoy can call it.
package staticcensus

import (
	"errors"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// Family is a row of a family table: a subject the topology's streams capture, and the declared
// publishers of it, each a writer identity, with a static user of auth.conf as static:<name>.
type Family = natsgrant.ProtectedFamily

// CapturePublishers is a subject a family table captures and its effective publishers among the
// static users of auth.conf: each as a row's Writers name a static user, static:<name>, or as
// nkey:<public nkey> where auth.conf gives the user no name.
type CapturePublishers struct {
	Capture    string
	Publishers []string
}

// StaticUserCensus reads the static users of one stack's rendered auth.conf, the users of its
// authorization block and of each account, and judges each row of families whose capture overlaps
// a subject of captured, the subjects the stack's streams capture. The two are compared as NATS
// subject wildcards, so a wider capture such as notifications.envoy.> judges a
// notifications.envoy.mailbox.> row. It returns the judged rows alone, in the order of families,
// each with each static user that can publish on the row's capture. A user can publish on a
// subject where its publish allow minus deny reaches it, or where that allow minus deny reaches
// the local subject of an import that carries the publish onto it: a service import of the user's
// account, onto its subject in the exporting account; a stream import another account takes from
// the user's account, onto its local subject there; and every chain of those. A user whose allow
// minus deny reaches _R_.> answers the service imports other accounts take from its account, and an
// answer lands on whatever subject the requester chose, so it can publish on every subject there.
//
// It does not count an answer that the server itself stores: a JetStream API request, or an
// acknowledgement sent with a reply subject, can have the server store an answer on a captured
// reply subject whatever the user's publish deny says.
//
// Its error names each such user of a judged row that the row's Writers do not name, and a user
// whose name auth.conf does not give is named by no row; with that error it still returns the
// whole census. Where captured overlaps no row's capture it returns an empty census and no error.
// It refuses an empty families, an empty captured and an auth.conf that ReadStaticUsers refuses.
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
		if !slices.ContainsFunc(captured, func(subject string) bool { return natsgrant.SubjectsOverlap(subject, row.Capture) }) {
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

// ReleasedFamilies returns the rows of the release's own family table,
// natsgrant.ProtectedFamilies(). StaticUserCensus takes them as its families.
func ReleasedFamilies() []Family { return natsgrant.ProtectedFamilies() }

// StaticUsers are the static users of one rendered auth.conf, each with the subjects its publishes
// land on.
type StaticUsers struct{ users []staticUser }

// ReadStaticUsers reads the static users of an auth.conf that the envoy-infra module's hub
// components rendered, and refuses a file of another form, since nats-server reads more forms than
// this package does and one passed over could hide a publisher. It refuses a text that
// natslayout.PrepareConf refuses, a text that holds a seed, and a file that declares no user. In
// each block it reads it knows the keys that the components write, and refuses any other: a key the
// render gains there is added here. It refuses each value it reads that is not of the form they
// write: an nkey that is no public user key, a subject that is none, an import from an account that
// the file does not declare, and an import of a subject with a placeholder ($1 or {{...}}), which
// nats-server can replace there. It refuses an account whose name is not of capital letters, digits
// and underscores, $SYS above all: nats-server imports services of $SYS into every account, and no
// import in the file shows it. A refusal names the block and the key, and quotes no value, since
// auth.conf can hold a credential.
//
// It does not read what an account's jetstream and exports hold, auth_callout, server_metadata, the share
// of a service import, or the values of a user's subscribe lists and allowed_connection_types.
//
// nats-server keeps no name for an nkey user. A user's name is the comment line of one word that
// the render writes above it, where the user's line is its own JSON object and nothing else; another
// user has none.
func ReadStaticUsers(authConf string) (StaticUsers, error) {
	users, err := staticUsersOf(authConf)
	return StaticUsers{users: users}, err
}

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

// Reaches reports whether a publish allow minus its denies, taken together, reaches a subject that
// the pattern subject matches, by the rule of natsgrant.PassesFamily. An empty allow allows every
// subject.
func Reaches(allow, deny []string, subject string) bool {
	return !natsgrant.PassesFamily(natsgrant.Permissions{Publish: allow, PublishDeny: deny}, subject)
}
