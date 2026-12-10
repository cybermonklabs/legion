// Package bep reads Bazel's newline-delimited JSON build-event stream (--build_event_json_file)
// and holds the invocation artifact that each CI job's collector writes from it: the results
// directory's manifest.json and its report associations (artifact.go), and Bundle, the collector
// itself (bundle.go).
//
// The reader follows the messages of Bazel 8.9.0's build_event_stream.proto
// (https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/java/com/google/devtools/build/lib/buildeventstream/proto/build_event_stream.proto)
// in their proto3 JSON form. It keeps BuildStarted, TargetConfigured, TargetCompleted (or its
// Aborted payload), each TestResult whole (its full BuildEventId.TestResultId and every
// testActionOutput reference), TestSummary and BuildFinished, each with the ordinal of its event:
// the event's line in the stream, from 0.
package bep

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Stream is what a build-event stream holds.
type Stream struct {
	// Events is the count of events read.
	Events     int
	Started    *Started
	Configured []Configured
	Completed  []Completed
	// RequestedCompletions are the configured completion IDs announced by native children.
	RequestedCompletions []Completed
	// ExecutionRoot is WorkspaceConfig.localExecRoot, the root of native spawn output paths.
	ExecutionRoot string
	TestResults   []TestResult
	TestSummaries []TestSummary
	Finished      *Finished
	// AnnouncedTargets and AnnouncedTests are the native child ids, including events that
	// have not arrived. A prefix reader must not mistake an absent child for a success.
	AnnouncedTargets []TargetID
	AnnouncedTests   []ResultID
	// ActionsStart is BuildMetrics.timingMetrics.actionsExecutionStartInMs: elapsed time
	// from invocation start to first action, including any overlapping analysis.
	// Nil means the stream does not measure it.
	ActionsStart *time.Duration
	// LastMessage says the stream holds the event Bazel marks as its last.
	LastMessage bool
	// announced and observed retain the native child graph for completeness checks.
	// Partial streams remain readable; only consumers that require completeness check it.
	announced map[string]bool
	observed  map[string]bool
	fileSets  map[string]fileSetJSON
}

// Started is BuildStarted.
type Started struct {
	Event            int
	UUID             string
	Command          string
	BuildToolVersion string
}

// Configured is TargetConfigured.
type Configured struct {
	Event      int
	Label      string
	Aspect     string
	TargetKind string
	TestSize   string
	Tags       []string
}

// Aborted is the payload of an event whose action did not complete.
type Aborted struct {
	Reason      string
	Description string
}

// TargetID identifies the build of a target or aspect in one configuration.
type TargetID struct {
	Label         string
	Configuration string
	Aspect        string
}

// Completed is TargetCompleted: Success, or Aborted when the target did not complete.
type Completed struct {
	Event         int
	Label         string
	Configuration string
	Aspect        string
	Success       bool
	Aborted       *Aborted
	HasPayload    bool
	// OutputSets are the named output sets of this configured completion.
	OutputSets []string
	Outputs    []File
	// MissingOutputs says at least one referenced output set was not published.
	MissingOutputs bool
}

// TestSummary is TestSummary.
type TestSummary struct {
	Event          int
	Label          string
	Configuration  string
	OverallStatus  string
	TotalRunCount  int32
	RunCount       int32
	AttemptCount   int32
	ShardCount     int32
	TotalNumCached int32
	HasPayload     bool
	Aborted        *Aborted
}

// Finished is BuildFinished.
type Finished struct {
	Event          int
	OverallSuccess bool
	ExitCode       int32
	ExitName       string
	HasExitCode    bool
}

// ResultID is BuildEventId.TestResultId whole: Bazel's own run, shard and attempt numbers (from
// 1), not a GitHub attempt or matrix index, and the opaque configuration id.
type ResultID struct {
	Label         string `json:"label"`
	Configuration string `json:"configuration"`
	Run           int32  `json:"run"`
	Shard         int32  `json:"shard"`
	Attempt       int32  `json:"attempt"`
}

// ExecutionInfo is TestResult.ExecutionInfo.
type ExecutionInfo struct {
	Strategy       string
	CachedRemotely bool
	ExitCode       int32
	Hostname       string
	TimeoutSeconds int32
}

// TestResult is one TestResult event: one run, shard and attempt of a test.
type TestResult struct {
	Event      int
	ID         ResultID
	HasPayload bool
	Aborted    *Aborted
	// Invocation is BuildStarted.uuid, assigned after the stream has been read.
	// It is not a required manifest field.
	Invocation string
	// Status is the TestStatus name; NO_STATUS where the event has none.
	Status        string
	StatusDetails string
	// CachedLocally says Bazel's persistent local cache served the result.
	CachedLocally bool
	ExecutionInfo ExecutionInfo
	// Start and Duration are the attempt's testAttemptStart and testAttemptDuration, or their
	// testAttemptStartMillisEpoch and testAttemptDurationMillis forms where the event has only
	// those; zero where it has neither.
	Start    time.Time
	Duration time.Duration
	// Outputs are the testActionOutput references, in the event's order.
	Outputs  []File
	Warnings []string
}

// FileKind is which of File's file fields a reference sets.
type FileKind string

// The kinds of File.
const (
	FileNone     FileKind = ""
	FileURI      FileKind = "uri"
	FileContents FileKind = "contents"
	FileSymlink  FileKind = "symlink"
)

// File is a reference to a file (build_event_stream.proto's File): its name, its path prefix,
// one of a URI, inline contents and an unresolved symlink's target, and the digest and length
// Bazel supplies. Its JSON form is the build-event stream's.
type File struct {
	Name              string
	PathPrefix        []string
	Kind              FileKind
	URI               string
	Contents          []byte
	SymlinkTargetPath string
	Digest            string
	Length            int64
}

// Equal says f and g are the same reference, field for field.
func (f File) Equal(g File) bool {
	return f.Name == g.Name && slices.Equal(f.PathPrefix, g.PathPrefix) && f.Kind == g.Kind && f.URI == g.URI &&
		bytes.Equal(f.Contents, g.Contents) && f.SymlinkTargetPath == g.SymlinkTargetPath && f.Digest == g.Digest && f.Length == g.Length
}

type fileJSON struct {
	Name              string    `json:"name,omitempty"`
	PathPrefix        []string  `json:"pathPrefix,omitempty"`
	URI               *string   `json:"uri,omitempty"`
	Contents          *[]byte   `json:"contents,omitempty"`
	SymlinkTargetPath *string   `json:"symlinkTargetPath,omitempty"`
	Digest            string    `json:"digest,omitempty"`
	Length            int64Text `json:"length,omitempty"`
}

// MarshalJSON writes the reference as the build-event stream does (proto3 JSON).
func (f File) MarshalJSON() ([]byte, error) {
	j := fileJSON{Name: f.Name, PathPrefix: f.PathPrefix, Digest: f.Digest, Length: int64Text(f.Length)}
	switch f.Kind {
	case FileURI:
		j.URI = &f.URI
	case FileContents:
		contents := f.Contents
		if contents == nil {
			contents = []byte{}
		}
		j.Contents = &contents
	case FileSymlink:
		j.SymlinkTargetPath = &f.SymlinkTargetPath
	case FileNone:
	default:
		return nil, fmt.Errorf("a reference of kind %q", f.Kind)
	}
	return json.Marshal(j)
}

// UnmarshalJSON reads the build-event stream's form of a reference.
func (f *File) UnmarshalJSON(data []byte) error {
	var j fileJSON
	if err := json.Unmarshal(data, &j); err != nil {
		return err
	}
	*f = File{Name: j.Name, PathPrefix: j.PathPrefix, Digest: j.Digest, Length: int64(j.Length)}
	set := 0
	if j.URI != nil {
		f.Kind, f.URI = FileURI, *j.URI
		set++
	}
	if j.Contents != nil {
		f.Kind, f.Contents = FileContents, *j.Contents
		if f.Contents == nil {
			f.Contents = []byte{}
		}
		set++
	}
	if j.SymlinkTargetPath != nil {
		f.Kind, f.SymlinkTargetPath = FileSymlink, *j.SymlinkTargetPath
		set++
	}
	if set > 1 {
		return fmt.Errorf("the reference %q sets more than one of uri, contents and symlinkTargetPath", j.Name)
	}
	return nil
}

// int64Text is an int64 that proto3 JSON writes as a string; it reads a number too.
type int64Text int64

func (n int64Text) MarshalJSON() ([]byte, error) {
	return json.Marshal(strconv.FormatInt(int64(n), 10))
}

func (n *int64Text) UnmarshalJSON(data []byte) error {
	s := string(data)
	if unquoted, err := strconv.Unquote(s); err == nil {
		s = unquoted
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("an int64 of %s: %w", data, err)
	}
	*n = int64Text(v)
	return nil
}

type configurationJSON struct {
	ID string `json:"id"`
}

func (c *configurationJSON) id() string {
	if c == nil {
		return ""
	}
	return c.ID
}

type targetIDJSON struct {
	Label         string             `json:"label"`
	Configuration *configurationJSON `json:"configuration"`
	Aspect        string             `json:"aspect"`
}

type resultIDJSON struct {
	Label         string             `json:"label"`
	Configuration *configurationJSON `json:"configuration"`
	Run           int32              `json:"run"`
	Shard         int32              `json:"shard"`
	Attempt       int32              `json:"attempt"`
}

type eventIDJSON struct {
	Started          *struct{}     `json:"started"`
	TargetConfigured *targetIDJSON `json:"targetConfigured"`
	TargetCompleted  *targetIDJSON `json:"targetCompleted"`
	TestResult       *resultIDJSON `json:"testResult"`
	TestSummary      *targetIDJSON `json:"testSummary"`
	BuildFinished    *struct{}     `json:"buildFinished"`
	BuildMetrics     *struct{}     `json:"buildMetrics"`
	Pattern          *struct {
		Patterns []string `json:"pattern"`
	} `json:"pattern"`
	NamedSet *struct {
		ID string `json:"id"`
	} `json:"namedSet"`
}

type fileSetJSON struct {
	Files []File `json:"files"`
	Sets  []struct {
		ID string `json:"id"`
	} `json:"fileSets"`
}

// populationKey names only events that establish the requested/configured test population.
func (id eventIDJSON) populationKey() string {
	switch {
	case id.Pattern != nil:
		patterns, _ := json.Marshal(id.Pattern.Patterns)
		return "pattern " + string(patterns)
	case id.TargetConfigured != nil:
		return "configured " + id.TargetConfigured.Label + " " + id.TargetConfigured.Aspect
	case id.TargetCompleted != nil:
		c := id.TargetCompleted
		return "completed " + c.Label + " " + c.Configuration.id() + " " + c.Aspect
	case id.TestSummary != nil:
		c := id.TestSummary
		return "summary " + c.Label + " " + c.Configuration.id()
	case id.TestResult != nil:
		r := id.TestResult
		return fmt.Sprintf("result %s %s run %d shard %d attempt %d", r.Label, r.Configuration.id(), r.Run, r.Shard, r.Attempt)
	}
	return ""
}

type eventJSON struct {
	ID            *eventIDJSON  `json:"id"`
	Children      []eventIDJSON `json:"children"`
	NamedSet      *fileSetJSON  `json:"namedSetOfFiles"`
	WorkspaceInfo *struct {
		LocalExecRoot string `json:"localExecRoot"`
	} `json:"workspaceInfo"`
	Started *struct {
		UUID             string `json:"uuid"`
		Command          string `json:"command"`
		BuildToolVersion string `json:"buildToolVersion"`
	} `json:"started"`
	Configured *struct {
		TargetKind string   `json:"targetKind"`
		TestSize   string   `json:"testSize"`
		Tag        []string `json:"tag"`
	} `json:"configured"`
	Completed *struct {
		Success      bool `json:"success"`
		OutputGroups []struct {
			FileSets []struct {
				ID string `json:"id"`
			} `json:"fileSets"`
		} `json:"outputGroup"`
	} `json:"completed"`
	Aborted *struct {
		Reason      string `json:"reason"`
		Description string `json:"description"`
	} `json:"aborted"`
	TestResult *struct {
		Status                      string    `json:"status"`
		StatusDetails               string    `json:"statusDetails"`
		CachedLocally               bool      `json:"cachedLocally"`
		TestAttemptStart            string    `json:"testAttemptStart"`
		TestAttemptDuration         string    `json:"testAttemptDuration"`
		TestAttemptStartMillisEpoch int64Text `json:"testAttemptStartMillisEpoch"`
		TestAttemptDurationMillis   int64Text `json:"testAttemptDurationMillis"`
		ExecutionInfo               *struct {
			TimeoutSeconds int32  `json:"timeoutSeconds"`
			Strategy       string `json:"strategy"`
			CachedRemotely bool   `json:"cachedRemotely"`
			ExitCode       int32  `json:"exitCode"`
			Hostname       string `json:"hostname"`
		} `json:"executionInfo"`
		TestActionOutput []File   `json:"testActionOutput"`
		Warning          []string `json:"warning"`
	} `json:"testResult"`
	TestSummary *struct {
		OverallStatus  string `json:"overallStatus"`
		TotalRunCount  int32  `json:"totalRunCount"`
		RunCount       int32  `json:"runCount"`
		AttemptCount   int32  `json:"attemptCount"`
		ShardCount     int32  `json:"shardCount"`
		TotalNumCached int32  `json:"totalNumCached"`
	} `json:"testSummary"`
	Finished *struct {
		OverallSuccess bool `json:"overallSuccess"`
		ExitCode       *struct {
			Name string `json:"name"`
			Code int32  `json:"code"`
		} `json:"exitCode"`
	} `json:"finished"`
	BuildMetrics *struct {
		TimingMetrics *struct {
			ActionsStart *int64Text `json:"actionsExecutionStartInMs"`
		} `json:"timingMetrics"`
	} `json:"buildMetrics"`
	LastMessage bool `json:"lastMessage"`
}

// ReadFile reads the build-event stream at path.
func ReadFile(path string) (*Stream, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	s, err := Read(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// Read reads a build-event stream: one JSON event per line. On any error it returns no Stream.
func Read(r io.Reader) (*Stream, error) {
	s, err := ReadPrefix(r)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// ReadPrefix returns the fully validated events before the first parse or read error,
// together with that error. It never skips a bad event. EOF after a complete final JSON
// object needs no newline. A nil error alone does not establish a complete invocation.
func ReadPrefix(r io.Reader) (*Stream, error) {
	return ReadPrefixObserved(r, nil)
}

// ReadPrefixObserved is ReadPrefix with an observer called after each event has been
// validated and counted. The observer may inspect the Stream read-only during the call.
// Its error stops reading, retains that event in the prefix, and is returned unchanged.
// The prefix it returns is finished as Read finishes a whole stream (finishReading), so a
// prefix equals a Read of the same validated events.
func ReadPrefixObserved(r io.Reader, observe func(*Stream) error) (*Stream, error) {
	s := &Stream{announced: map[string]bool{}, observed: map[string]bool{}, fileSets: map[string]fileSetJSON{}}
	err := s.read(r, observe)
	s.finishReading()
	return s, err
}

// read adds each event of r to s, in order, until EOF or the first parse, read or observer
// error, which it returns.
func (s *Stream) read(r io.Reader, observe func(*Stream) error) error {
	in := bufio.NewReader(r)
	for {
		line, err := in.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if len(bytes.TrimSpace(line)) > 0 {
			if perr := s.event(line); perr != nil {
				return fmt.Errorf("event %d: %w", s.Events, perr)
			}
			s.Events++
			if observe != nil {
				if err := observe(s); err != nil {
					return err
				}
			}
		}
		if err != nil {
			return nil
		}
	}
}

func (s *Stream) event(line []byte) error {
	var e eventJSON
	if err := json.Unmarshal(line, &e); err != nil {
		return err
	}
	if e.ID == nil {
		return errors.New("a build event with no id")
	}
	n := s.Events
	id := e.ID
	switch {
	case id.Started != nil:
		if e.Started == nil {
			return errors.New("a BuildStarted id with no started payload")
		}
		if s.Started != nil {
			return fmt.Errorf("a second BuildStarted, after event %d", s.Started.Event)
		}
		s.Started = &Started{Event: n, UUID: e.Started.UUID, Command: e.Started.Command, BuildToolVersion: e.Started.BuildToolVersion}
	case id.TargetConfigured != nil:
		c := Configured{Event: n, Label: id.TargetConfigured.Label, Aspect: id.TargetConfigured.Aspect}
		if e.Configured != nil {
			c.TargetKind, c.TestSize, c.Tags = e.Configured.TargetKind, e.Configured.TestSize, e.Configured.Tag
		}
		s.Configured = append(s.Configured, c)
	case id.TargetCompleted != nil:
		c := Completed{Event: n, Label: id.TargetCompleted.Label, Configuration: id.TargetCompleted.Configuration.id(), Aspect: id.TargetCompleted.Aspect, HasPayload: e.Completed != nil}
		if e.Completed != nil {
			c.Success = e.Completed.Success
			for _, group := range e.Completed.OutputGroups {
				for _, set := range group.FileSets {
					c.OutputSets = append(c.OutputSets, set.ID)
				}
			}
		}
		if e.Aborted != nil {
			c.Aborted = &Aborted{Reason: e.Aborted.Reason, Description: e.Aborted.Description}
		}
		s.Completed = append(s.Completed, c)
	case id.TestResult != nil:
		tid := id.TestResult
		r := TestResult{Event: n, ID: ResultID{Label: tid.Label, Configuration: tid.Configuration.id(), Run: tid.Run, Shard: tid.Shard, Attempt: tid.Attempt}, Status: "NO_STATUS", HasPayload: e.TestResult != nil}
		if e.Aborted != nil {
			r.Aborted = &Aborted{Reason: e.Aborted.Reason, Description: e.Aborted.Description}
		}
		if p := e.TestResult; p != nil {
			if p.Status != "" {
				r.Status = p.Status
			}
			r.StatusDetails, r.CachedLocally, r.Outputs, r.Warnings = p.StatusDetails, p.CachedLocally, p.TestActionOutput, p.Warning
			var err error
			if r.Start, r.Duration, err = attemptTime(p.TestAttemptStart, p.TestAttemptDuration, int64(p.TestAttemptStartMillisEpoch), int64(p.TestAttemptDurationMillis)); err != nil {
				return fmt.Errorf("TestResult %+v: %w", r.ID, err)
			}
			if x := p.ExecutionInfo; x != nil {
				r.ExecutionInfo = ExecutionInfo{Strategy: x.Strategy, CachedRemotely: x.CachedRemotely, ExitCode: x.ExitCode, Hostname: x.Hostname, TimeoutSeconds: x.TimeoutSeconds}
			}
		}
		if i := slices.IndexFunc(s.TestResults, func(o TestResult) bool { return o.ID == r.ID }); i >= 0 {
			return fmt.Errorf("a second TestResult for %+v, after event %d", r.ID, s.TestResults[i].Event)
		}
		s.TestResults = append(s.TestResults, r)
	case id.TestSummary != nil:
		t := TestSummary{Event: n, Label: id.TestSummary.Label, Configuration: id.TestSummary.Configuration.id(), HasPayload: e.TestSummary != nil}
		if e.Aborted != nil {
			t.Aborted = &Aborted{Reason: e.Aborted.Reason, Description: e.Aborted.Description}
		}
		if p := e.TestSummary; p != nil {
			t.OverallStatus, t.TotalRunCount, t.RunCount, t.AttemptCount, t.ShardCount, t.TotalNumCached = p.OverallStatus, p.TotalRunCount, p.RunCount, p.AttemptCount, p.ShardCount, p.TotalNumCached
		}
		s.TestSummaries = append(s.TestSummaries, t)
	case id.BuildFinished != nil:
		if s.Finished != nil {
			return fmt.Errorf("a second BuildFinished, after event %d", s.Finished.Event)
		}
		f := &Finished{Event: n}
		if p := e.Finished; p != nil {
			f.OverallSuccess = p.OverallSuccess
			if p.ExitCode != nil {
				f.HasExitCode = true
				f.ExitName, f.ExitCode = p.ExitCode.Name, p.ExitCode.Code
			}
		}
		s.Finished = f
	case id.BuildMetrics != nil:
		if p := e.BuildMetrics; p != nil && p.TimingMetrics != nil && p.TimingMetrics.ActionsStart != nil {
			millis := int64(*p.TimingMetrics.ActionsStart)
			const maxMillis = int64(1<<63-1) / int64(time.Millisecond)
			if millis < 0 || millis > maxMillis {
				return fmt.Errorf("BuildMetrics actionsExecutionStartInMs %d is outside 0..%d milliseconds", millis, maxMillis)
			}
			d := time.Duration(millis) * time.Millisecond
			s.ActionsStart = &d
		}
	}
	// Only a validated event adds to the population, the file sets and the end of the stream, so
	// an event refused above changes nothing a prefix holds.
	if key := e.ID.populationKey(); key != "" {
		s.observed[key] = true
	}
	for _, child := range e.Children {
		if key := child.populationKey(); key != "" {
			s.announced[key] = true
		}
		if c := child.TargetCompleted; c != nil {
			s.RequestedCompletions = append(s.RequestedCompletions, Completed{Label: c.Label, Configuration: c.Configuration.id(), Aspect: c.Aspect})
			s.AnnouncedTargets = append(s.AnnouncedTargets, TargetID{Label: c.Label, Configuration: c.Configuration.id(), Aspect: c.Aspect})
		}
		if r := child.TestResult; r != nil {
			s.AnnouncedTests = append(s.AnnouncedTests, ResultID{Label: r.Label, Configuration: r.Configuration.id(), Run: r.Run, Shard: r.Shard, Attempt: r.Attempt})
		}
	}
	if e.ID.NamedSet != nil && e.NamedSet != nil {
		s.fileSets[e.ID.NamedSet.ID] = *e.NamedSet
	}
	if e.WorkspaceInfo != nil {
		s.ExecutionRoot = e.WorkspaceInfo.LocalExecRoot
	}
	if e.LastMessage {
		s.LastMessage = true
	}
	return nil
}

// attemptTime reads a TestResult's start (a proto3 JSON Timestamp, RFC 3339) and duration (a
// proto3 JSON Duration, decimal seconds and "s"), each from its millisecond field where the event
// has no Timestamp or Duration form.
func attemptTime(start, duration string, startMillis, durationMillis int64) (time.Time, time.Duration, error) {
	var t time.Time
	switch {
	case start != "":
		var err error
		if t, err = time.Parse(time.RFC3339Nano, start); err != nil {
			return time.Time{}, 0, fmt.Errorf("testAttemptStart: %w", err)
		}
	case startMillis != 0:
		t = time.UnixMilli(startMillis).UTC()
	}
	d := time.Duration(durationMillis) * time.Millisecond
	if duration != "" {
		if !strings.HasSuffix(duration, "s") {
			return time.Time{}, 0, fmt.Errorf("testAttemptDuration %q is no proto3 JSON Duration", duration)
		}
		var err error
		if d, err = time.ParseDuration(duration); err != nil {
			return time.Time{}, 0, fmt.Errorf("testAttemptDuration: %w", err)
		}
	}
	return t, d, nil
}

func (s *Stream) finishReading() {
	if s.Started != nil {
		for i := range s.TestResults {
			s.TestResults[i].Invocation = s.Started.UUID
		}
	}
	for i := range s.Completed {
		c := &s.Completed[i]
		seen := map[string]bool{}
		var add func(string)
		add = func(id string) {
			if seen[id] {
				return
			}
			seen[id] = true
			set, ok := s.fileSets[id]
			if !ok {
				c.MissingOutputs = true
				return
			}
			c.Outputs = append(c.Outputs, set.Files...)
			for _, child := range set.Sets {
				add(child.ID)
			}
		}
		for _, id := range c.OutputSets {
			add(id)
		}
	}
}

// Complete refuses a partial population without making the native stream unreadable.
// A failed invocation can be complete; its exit status is not a substitute for this check.
func (s *Stream) Complete() error {
	var missing []string
	if s.Finished == nil {
		missing = append(missing, "BuildFinished")
	}
	if !s.LastMessage {
		missing = append(missing, "lastMessage")
	}
	for key := range s.announced {
		if !s.observed[key] {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("incomplete build-event stream: missing %s", strings.Join(missing, "; "))
	}
	return nil
}
