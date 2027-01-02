package main

import (
	"flag"
	"fmt"
	"strings"
	"time"
)

const (
	acceptDumpFlag = "accept-dump"
	acceptReason   = "-reason"
)

type acceptedDump struct {
	SnapshotTime time.Time `json:"snapshot_time"`
	AgeHours     float64   `json:"age_hours"`
	Reason       string    `json:"reason"`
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

func (c *copyFacts) acceptedDumpReason() string {
	if c == nil || c.AcceptedDump == nil || c.SnapshotTime == nil || !c.AcceptedDump.SnapshotTime.Equal(*c.SnapshotTime) {
		return ""
	}
	return fmt.Sprintf("the dump was taken with -%s: %s", acceptDumpFlag, c.AcceptedDump.Reason)
}
