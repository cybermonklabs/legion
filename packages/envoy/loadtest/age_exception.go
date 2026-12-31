package main

import (
	"flag"
	"fmt"
	"strings"
	"time"
)

const (
	acceptDumpFlag    = "accept-dump"
	acceptCopyAgeFlag = "accept-copy-age"
	acceptReason      = "-reason"
)

type acceptedDump struct {
	SnapshotTime time.Time `json:"snapshot_time"`
	AgeHours     float64   `json:"age_hours"`
	Reason       string    `json:"reason"`
}

type acceptedCopyAge struct {
	CopyID string
	Reason string
}

func acceptDumpFlags(fs *flag.FlagSet) {
	fs.String(acceptDumpFlag, "", "take the source whose snapshot is at this RFC3339 time, and no other, however long before the copy's build it was taken, and record its age and -accept-dump-reason in the copy's source (default: a snapshot more than 24 hours before the build's start is refused, unless the restore that loaded it took it so)")
	fs.String(acceptDumpFlag+acceptReason, "", "why -accept-dump takes that snapshot, one line of text, which the run's report prints (required with -accept-dump)")
}

func acceptedDumpOf(fs *flag.FlagSet) (*acceptedDump, error) {
	snapshot, reason, err := acceptedOf(fs, acceptDumpFlag)
	if err != nil || snapshot == "" {
		return nil, err
	}
	at, err := time.Parse(time.RFC3339, snapshot)
	if err != nil {
		return nil, fmt.Errorf("-%s %q: %w", acceptDumpFlag, snapshot, err)
	}
	return &acceptedDump{SnapshotTime: at.UTC(), Reason: reason}, nil
}

func acceptCopyAgeFlags(fs *flag.FlagSet) {
	fs.String(acceptCopyAgeFlag, "", "the copy_id of the copy.json, or COPY_ID@START for a copy made from a scrubbed copy's dump, whose other copies hold the same copy_id (START is the build_started_at of its source), whose run may start more than 24 hours after the copy was ready; "+measureRunReadyToStart+" of that copy, and of no other, is then an accepted exception and not a fail (default: a fail)")
	fs.String(acceptCopyAgeFlag+acceptReason, "", "why -accept-copy-age accepts that copy's age, one line of text, which the report prints (required with -accept-copy-age)")
}

func acceptedCopyAgeOf(fs *flag.FlagSet) (*acceptedCopyAge, error) {
	id, reason, err := acceptedOf(fs, acceptCopyAgeFlag)
	if err != nil || id == "" {
		return nil, err
	}
	return &acceptedCopyAge{CopyID: id, Reason: reason}, nil
}

func acceptedOf(fs *flag.FlagSet, name string) (subject, reason string, err error) {
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	subject = strings.TrimSpace(fs.Lookup(name).Value.String())
	reason = strings.TrimSpace(fs.Lookup(name + acceptReason).Value.String())
	switch {
	case !given[name] && !given[name+acceptReason]:
		return "", "", nil
	case !given[name]:
		return "", "", fmt.Errorf("-%s%s is given without -%s, which names what it accepts", name, acceptReason, name)
	case !given[name+acceptReason]:
		return "", "", fmt.Errorf("-%s is given without -%s%s, which says why", name, name, acceptReason)
	case subject == "":
		return "", "", fmt.Errorf("-%s is empty: it names what it accepts", name)
	case reason == "":
		return "", "", fmt.Errorf("-%s%s is empty: it says why -%s accepts %s", name, acceptReason, name, subject)
	case strings.ContainsAny(reason, "\r\n"):
		return "", "", fmt.Errorf("-%s%s is one line of text, not %q", name, acceptReason, reason)
	}
	return subject, reason, nil
}

func (s *copySource) checkFresh(accept *acceptedDump) error {
	age := s.BuildStartedAt.Sub(s.SnapshotTime)
	snapshot := s.SnapshotTime.UTC().Format(time.RFC3339Nano)
	switch {
	case accept != nil && !accept.SnapshotTime.Equal(s.SnapshotTime):
		return fmt.Errorf("-%s takes the snapshot at %s alone, and the source's snapshot is at %s", acceptDumpFlag, accept.SnapshotTime.UTC().Format(time.RFC3339Nano), snapshot)
	case accept != nil:
		s.AcceptedDump = &acceptedDump{SnapshotTime: s.SnapshotTime, AgeHours: age.Hours(), Reason: accept.Reason}
	case s.AcceptedDump != nil && s.AcceptedDump.SnapshotTime.Equal(s.SnapshotTime):
	case age > buildMaxAge:
		return fmt.Errorf("the source's snapshot (%s) is %s before the copy's build started (%s), more than %s; -%s %s with -%s%s takes it as a named exception",
			snapshot, age.Round(time.Second), s.BuildStartedAt.UTC().Format(time.RFC3339Nano), buildMaxAge, acceptDumpFlag, snapshot, acceptDumpFlag, acceptReason)
	}
	return nil
}

func (r copyRecord) judgedID() string {
	if r.Source.ScrubbedDump == nil {
		return r.CopyID
	}
	return r.CopyID + "@" + r.Source.BuildStartedAt.UTC().Format(time.RFC3339Nano)
}

func acceptDumpAge(m measure, c *copyFacts) measure {
	if m.State != measureFail || c.AcceptedDump == nil || !c.AcceptedDump.SnapshotTime.Equal(*c.SnapshotTime) {
		return m
	}
	return acceptException(m, acceptDumpFlag, c.AcceptedDump.Reason)
}

func acceptCopyAge(m measure, c *copyFacts, accept *acceptedCopyAge) measure {
	switch {
	case m.State != measureFail || accept == nil:
		return m
	case accept.CopyID != c.CopyID:
		m.Reason = joinReasons(m.Reason, fmt.Sprintf("-%s accepts copy %q alone, and this run's copy is %q", acceptCopyAgeFlag, accept.CopyID, c.CopyID))
		return m
	}
	return acceptException(m, acceptCopyAgeFlag, accept.Reason)
}

func acceptException(m measure, flag, reason string) measure {
	m.State = measureAcceptedException
	m.Reason = joinReasons(fmt.Sprintf("over its limit, an accepted exception (-%s): %s", flag, reason), m.Reason)
	return m
}
