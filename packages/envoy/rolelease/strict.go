package rolelease

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// ErrUnreadable is a stored record that this release cannot read: one of another version, or one with a
// field that is unknown, missing or malformed. It never means that there is no record: what rests on
// the record is unknown.
var ErrUnreadable = errors.New("rolelease: a stored record cannot be read")

const recordVersion = 1

func encodeRecord(what string, invalid error, wire any) ([]byte, error) {
	if invalid != nil {
		return nil, fmt.Errorf("rolelease: %s: %w", what, invalid)
	}
	return json.Marshal(wire)
}

func decodeRecord[W, T any](what string, raw []byte, value func(W) T, encode func(T) ([]byte, error)) (T, error) {
	var none T
	refuse := func(why error) (T, error) { return none, fmt.Errorf("%w: %s: %w", ErrUnreadable, what, why) }
	var wire W
	if err := json.Unmarshal(raw, &wire); err != nil {
		return refuse(err)
	}
	read := value(wire)
	written, err := encode(read)
	if err != nil {
		return refuse(err)
	}
	stored, want := slices.Clone(jsontext.Value(raw)), jsontext.Value(written)
	if stored.Canonicalize() != nil || want.Canonicalize() != nil || !bytes.Equal(stored, want) {
		return refuse(fmt.Errorf("it is not of version %d, or a field is unknown, missing or empty", recordVersion))
	}
	return read, nil
}

func orNull[T comparable](value T) *T {
	var none T
	if value == none {
		return nil
	}
	return &value
}

func orZero[T any](value *T) T {
	if value == nil {
		return *new(T)
	}
	return *value
}

func millis(at time.Time) *int64 {
	if at.IsZero() {
		return nil
	}
	return new(at.UnixMilli())
}

func instant(ms *int64) time.Time {
	if ms == nil {
		return time.Time{}
	}
	return time.UnixMilli(*ms).UTC()
}

func checkTimes(times ...time.Time) error {
	for _, at := range times {
		if !at.IsZero() && at.UnixMilli() <= 0 {
			return fmt.Errorf("%v is no time of a record", at)
		}
	}
	return nil
}

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

func checkProjects(projects []string) error {
	for i, project := range projects {
		if !projectKey.MatchString(project) {
			return fmt.Errorf("%q is no project", project)
		}
		if i > 0 && projects[i-1] >= project {
			return fmt.Errorf("project %s is out of order", project)
		}
	}
	return nil
}

var (
	ownerToken = regexp.MustCompile(`^[a-z0-9-]{0,64}$`)
	markID     = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
)

func checkOwner(owner string) error {
	if !ownerToken.MatchString(owner) {
		return fmt.Errorf("%q is no owner of a session", owner)
	}
	return nil
}

func checkSession(session, process string) error {
	_, err := native.PresenceKey(session, process)
	return err
}
