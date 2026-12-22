// Package bep reads Bazel's newline-delimited JSON build-event stream (--build_event_json_file)
// and validates captured invocation artifacts: the results directory's manifest.json and its
// report associations (artifact.go).
//
// The reader follows the messages of Bazel 8.9.0's build_event_stream.proto
// (https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/java/com/google/devtools/build/lib/buildeventstream/proto/build_event_stream.proto)
// in their proto3 JSON form. It keeps BuildStarted, UnstructuredCommandLine, the "command
// options" of the StructuredCommandLine labelled canonical, each Configuration's output directory
// and CPU, TargetConfigured, TargetCompleted (or its Aborted payload) with its failure detail and
// the failed actions it names as its root causes, each ActionExecuted (Bazel posts one for each
// failed action), each TestResult whole (its full BuildEventId.TestResultId and every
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
	Events  int
	Started *Started
	// CommandLine is UnstructuredCommandLine: Bazel's raw argument list, as its server received
	// it from the client, in order. Its Args are not the flags that took effect: a flag from an rc
	// file appears only inside a --default_override=<n>:<command>=<flag> value, and for a
	// single-valued flag a later occurrence overrides an earlier one. StructuredCommandLine
	// "canonical", which BuildStarted announces in the same stream, records the flags that took
	// effect; Canonical keeps them. The reader does not interpret Args. Nil means the stream
	// holds no such event.
	CommandLine *CommandLine
	// Canonical is the StructuredCommandLine labelled canonical: the options after Bazel
	// expanded every --config and rc file, as the command ran them.
	Canonical *CanonicalCommandLine
	// Configurations are the Configuration events: each configuration id that TestResult and
	// TargetCompleted ids name, with the output directory its files are under.
	Configurations []Configuration
	Configured     []Configured
	Completed      []Completed
	TestResults    []TestResult
	TestSummaries  []TestSummary
	Finished       *Finished
	// Actions are the ActionExecuted events, in the stream's order: each failed action's, and
	// every action's under --build_event_publish_all_actions.
	Actions []Action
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
	// actionAt is the index in Actions of the first ActionExecuted of each action.
	actionAt map[ActionID]int
}

// Started is BuildStarted.
type Started struct {
	Event            int
	UUID             string
	Command          string
	BuildToolVersion string
}

// CommandLine is UnstructuredCommandLine.
type CommandLine struct {
	Event int
	Args  []string
}

// CanonicalCommandLine is the "command options" section of a StructuredCommandLine: each
// option's combinedForm, in the event's order.
type CanonicalCommandLine struct {
	Event   int
	Options []string
}

// Configuration is a Configuration event: an opaque configuration id, its mnemonic (the output
// directory bazel-out/<mnemonic>/ that its files are under) and the CPU it builds for.
type Configuration struct {
	Event    int
	ID       string
	Mnemonic string
	CPU      string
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

// FailureDetail is failure_details.FailureDetail (Bazel 8.9.0's src/main/protobuf/failure_details.proto):
// its message, for people, and its category, the one field of its category oneof the event sets,
// by its proto3 JSON name (spawn, remoteExecution, execution, ...), with that category's code, the
// name of its enum value. Code is empty where the category gives none: proto3 JSON leaves out an
// enum's zero value, each category's own UNKNOWN code. SpawnExitCode is the spawn category's
// spawn_exit_code, the exit status of the spawn's process: 128 plus the signal's number for a
// process a signal ended (137 for SIGKILL), 0 where the detail gives none.
type FailureDetail struct {
	Message       string
	Category      string
	Code          string
	SpawnExitCode int32
}

// ActionID is BuildEventId.ActionCompletedId: an action by its primary output, its owner's label
// and the id of its configuration.
type ActionID struct {
	PrimaryOutput string
	Label         string
	Configuration string
}

// Action is ActionExecuted: an action that ran, its exit code, its stderr reference and why it
// failed. Bazel 8.9.0 writes a failed action's stderr to bazel-out/_tmp/actions of the output base,
// which the next command of that output base empties.
type Action struct {
	Event         int
	ID            ActionID
	Success       bool
	Type          string
	ExitCode      int32
	Stderr        *File
	FailureDetail *FailureDetail
}

// Completed is TargetCompleted: Success, or Aborted when the target did not complete. A failed
// target carries Bazel's failure detail and the failed actions its event announces as its root
// causes, which may be a dependency's, and Stderr, the stderr reference of the first of them, in
// the order announced, whose ActionExecuted the stream holds with one.
type Completed struct {
	Event         int
	Label         string
	Configuration string
	Aspect        string
	Success       bool
	Aborted       *Aborted
	HasPayload    bool
	FailureDetail *FailureDetail
	RootCauses    []ActionID
	Stderr        *File
	// TestTimeoutSeconds is a test target's time limit (testTimeout); 0 for a target that is no test.
	TestTimeoutSeconds int64
	// Tags are the target's tags, as TargetCompleted carries them (tag).
	Tags []string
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
	// Status is the TestStatus name; NO_STATUS where the event has none.
	Status        string
	StatusDetails string
	// CachedLocally says Bazel's persistent local cache served the result.
	CachedLocally bool
	ExecutionInfo ExecutionInfo
	// Start and Duration are the attempt's testAttemptStart and testAttemptDuration, or their
	// millisecond forms where the event has only those; zero where it has neither.
	// HasDuration distinguishes an explicit zero duration from a missing duration.
	Start       time.Time
	Duration    time.Duration
	HasDuration bool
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

type actionIDJSON struct {
	PrimaryOutput string             `json:"primaryOutput"`
	Label         string             `json:"label"`
	Configuration *configurationJSON `json:"configuration"`
}

func (a *actionIDJSON) id() ActionID {
	return ActionID{PrimaryOutput: a.PrimaryOutput, Label: a.Label, Configuration: a.Configuration.id()}
}

// failureDetailJSON reads a FailureDetail: its message, and its category, the object's one other
// member, whose code names the category's enum value (a number where Bazel's JSON printer knew no
// name for it).
type failureDetailJSON FailureDetail

func (d *failureDetailJSON) UnmarshalJSON(data []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	*d = failureDetailJSON{}
	for name, value := range members {
		if name == "message" {
			if err := json.Unmarshal(value, &d.Message); err != nil {
				return fmt.Errorf("failureDetail message: %w", err)
			}
			continue
		}
		if d.Category != "" {
			return fmt.Errorf("a failureDetail with two categories, %s and %s", d.Category, name)
		}
		var category struct {
			Code          json.RawMessage `json:"code"`
			SpawnExitCode int32           `json:"spawnExitCode"`
		}
		if err := json.Unmarshal(value, &category); err != nil {
			return fmt.Errorf("failureDetail %s: %w", name, err)
		}
		d.Category, d.SpawnExitCode = name, category.SpawnExitCode
		if len(category.Code) > 0 && json.Unmarshal(category.Code, &d.Code) != nil {
			var number json.Number
			if err := json.Unmarshal(category.Code, &number); err != nil {
				return fmt.Errorf("failureDetail %s code %s is no enum name or number", name, category.Code)
			}
			d.Code = number.String()
		}
	}
	return nil
}

func (d *failureDetailJSON) detail() *FailureDetail {
	if d == nil {
		return nil
	}
	detail := FailureDetail(*d)
	return &detail
}

type eventIDJSON struct {
	Started                 *struct{}          `json:"started"`
	Configuration           *configurationJSON `json:"configuration"`
	UnstructuredCommandLine *struct{}          `json:"unstructuredCommandLine"`
	TargetConfigured        *struct {
		Label  string `json:"label"`
		Aspect string `json:"aspect"`
	} `json:"targetConfigured"`
	ActionCompleted *actionIDJSON `json:"actionCompleted"`
	TargetCompleted *struct {
		Label         string             `json:"label"`
		Configuration *configurationJSON `json:"configuration"`
		Aspect        string             `json:"aspect"`
	} `json:"targetCompleted"`
	TestResult *struct {
		Label         string             `json:"label"`
		Configuration *configurationJSON `json:"configuration"`
		Run           int32              `json:"run"`
		Shard         int32              `json:"shard"`
		Attempt       int32              `json:"attempt"`
	} `json:"testResult"`
	TestSummary *struct {
		Label         string             `json:"label"`
		Configuration *configurationJSON `json:"configuration"`
	} `json:"testSummary"`
	BuildFinished         *struct{} `json:"buildFinished"`
	BuildMetrics          *struct{} `json:"buildMetrics"`
	StructuredCommandLine *struct {
		CommandLineLabel string `json:"commandLineLabel"`
	} `json:"structuredCommandLine"`
}

type eventJSON struct {
	ID       *eventIDJSON  `json:"id"`
	Children []eventIDJSON `json:"children"`
	Started  *struct {
		UUID             string `json:"uuid"`
		Command          string `json:"command"`
		BuildToolVersion string `json:"buildToolVersion"`
	} `json:"started"`
	StructuredCommandLine *struct {
		Sections []struct {
			SectionLabel string `json:"sectionLabel"`
			OptionList   *struct {
				Option []struct {
					CombinedForm string `json:"combinedForm"`
				} `json:"option"`
			} `json:"optionList"`
		} `json:"sections"`
	} `json:"structuredCommandLine"`
	UnstructuredCommandLine *struct {
		Args []string `json:"args"`
	} `json:"unstructuredCommandLine"`
	Configuration *struct {
		Mnemonic string `json:"mnemonic"`
		CPU      string `json:"cpu"`
	} `json:"configuration"`
	Configured *struct {
		TargetKind string   `json:"targetKind"`
		TestSize   string   `json:"testSize"`
		Tag        []string `json:"tag"`
	} `json:"configured"`
	Completed *struct {
		Success       bool               `json:"success"`
		TestTimeout   string             `json:"testTimeout"`
		Tag           []string           `json:"tag"`
		FailureDetail *failureDetailJSON `json:"failureDetail"`
	} `json:"completed"`
	Action *struct {
		Success       bool               `json:"success"`
		Type          string             `json:"type"`
		ExitCode      int32              `json:"exitCode"`
		Stderr        *File              `json:"stderr"`
		FailureDetail *failureDetailJSON `json:"failureDetail"`
	} `json:"action"`
	Aborted *struct {
		Reason      string `json:"reason"`
		Description string `json:"description"`
	} `json:"aborted"`
	TestResult *struct {
		Status                      string     `json:"status"`
		StatusDetails               string     `json:"statusDetails"`
		CachedLocally               bool       `json:"cachedLocally"`
		TestAttemptStart            string     `json:"testAttemptStart"`
		TestAttemptDuration         string     `json:"testAttemptDuration"`
		TestAttemptStartMillisEpoch int64Text  `json:"testAttemptStartMillisEpoch"`
		TestAttemptDurationMillis   *int64Text `json:"testAttemptDurationMillis"`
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
func ReadPrefixObserved(r io.Reader, observe func(*Stream) error) (*Stream, error) {
	s := &Stream{}
	in := bufio.NewReader(r)
	for {
		line, err := in.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return s, err
		}
		if len(bytes.TrimSpace(line)) > 0 {
			if s.LastMessage {
				return s, fmt.Errorf("event %d: an event after lastMessage", s.Events)
			}
			if perr := s.event(line); perr != nil {
				return s, fmt.Errorf("event %d: %w", s.Events, perr)
			}
			s.Events++
			if observe != nil {
				if err := observe(s); err != nil {
					return s, err
				}
			}
		}
		if err != nil {
			return s, nil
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
	aborted := (*Aborted)(e.Aborted)
	switch {
	case id.Started != nil:
		if e.Started == nil {
			return errors.New("a BuildStarted id with no started payload")
		}
		if s.Started != nil {
			return fmt.Errorf("a second BuildStarted, after event %d", s.Started.Event)
		}
		s.Started = &Started{Event: n, UUID: e.Started.UUID, Command: e.Started.Command, BuildToolVersion: e.Started.BuildToolVersion}
	case id.StructuredCommandLine != nil && id.StructuredCommandLine.CommandLineLabel == "canonical":
		if s.Canonical != nil {
			return fmt.Errorf("a second canonical StructuredCommandLine, after event %d", s.Canonical.Event)
		}
		// A canonical event with no payload is kept as no command line, never as one with no options.
		if p := e.StructuredCommandLine; p != nil {
			c := &CanonicalCommandLine{Event: n, Options: []string{}}
			for _, section := range p.Sections {
				if section.SectionLabel != "command options" || section.OptionList == nil {
					continue
				}
				for _, option := range section.OptionList.Option {
					c.Options = append(c.Options, option.CombinedForm)
				}
			}
			s.Canonical = c
		}
	case id.Configuration != nil:
		c := Configuration{Event: n, ID: id.Configuration.ID}
		if p := e.Configuration; p != nil {
			c.Mnemonic, c.CPU = p.Mnemonic, p.CPU
		}
		if i := slices.IndexFunc(s.Configurations, func(o Configuration) bool { return o.ID == c.ID }); i < 0 {
			s.Configurations = append(s.Configurations, c)
		} else if o := s.Configurations[i]; o.Mnemonic != c.Mnemonic || o.CPU != c.CPU {
			return fmt.Errorf("configuration %s names output directory %q and CPU %q, and event %d named %q and %q", c.ID, c.Mnemonic, c.CPU, o.Event, o.Mnemonic, o.CPU)
		}
	case id.UnstructuredCommandLine != nil:
		if e.UnstructuredCommandLine == nil {
			return errors.New("an UnstructuredCommandLine id with no unstructuredCommandLine payload")
		}
		if s.CommandLine != nil {
			return fmt.Errorf("a second UnstructuredCommandLine, after event %d", s.CommandLine.Event)
		}
		s.CommandLine = &CommandLine{Event: n, Args: e.UnstructuredCommandLine.Args}
	case id.TargetConfigured != nil:
		c := Configured{Event: n, Label: id.TargetConfigured.Label, Aspect: id.TargetConfigured.Aspect}
		if e.Configured != nil {
			c.TargetKind, c.TestSize, c.Tags = e.Configured.TargetKind, e.Configured.TestSize, e.Configured.Tag
		}
		s.Configured = append(s.Configured, c)
	case id.ActionCompleted != nil:
		a := Action{Event: n, ID: id.ActionCompleted.id()}
		if p := e.Action; p != nil {
			a.Success, a.Type, a.ExitCode, a.Stderr, a.FailureDetail = p.Success, p.Type, p.ExitCode, p.Stderr, p.FailureDetail.detail()
		}
		if _, seen := s.actionAt[a.ID]; !seen {
			if s.actionAt == nil {
				s.actionAt = map[ActionID]int{}
			}
			s.actionAt[a.ID] = len(s.Actions)
		}
		s.Actions = append(s.Actions, a)
		for i := range s.Completed {
			if slices.Contains(s.Completed[i].RootCauses, a.ID) {
				s.Completed[i].Stderr = s.rootCauseStderr(s.Completed[i].RootCauses)
			}
		}
	case id.TargetCompleted != nil:
		c := Completed{Event: n, Label: id.TargetCompleted.Label, Configuration: id.TargetCompleted.Configuration.id(), Aspect: id.TargetCompleted.Aspect, HasPayload: e.Completed != nil, Aborted: aborted}
		if e.Completed != nil {
			c.Success, c.FailureDetail, c.Tags = e.Completed.Success, e.Completed.FailureDetail.detail(), e.Completed.Tag
			if t := e.Completed.TestTimeout; t != "" {
				d, err := time.ParseDuration(t)
				if err != nil || !strings.HasSuffix(t, "s") {
					return fmt.Errorf("TargetCompleted %s: testTimeout %q is no proto3 JSON Duration", c.Label, t)
				}
				c.TestTimeoutSeconds = int64(d / time.Second)
			}
		}
		for _, child := range e.Children {
			if a := child.ActionCompleted; a != nil {
				c.RootCauses = append(c.RootCauses, a.id())
			}
		}
		c.Stderr = s.rootCauseStderr(c.RootCauses)
		s.Completed = append(s.Completed, c)
	case id.TestResult != nil:
		tid := id.TestResult
		r := TestResult{Event: n, ID: ResultID{Label: tid.Label, Configuration: tid.Configuration.id(), Run: tid.Run, Shard: tid.Shard, Attempt: tid.Attempt}, Status: "NO_STATUS", HasPayload: e.TestResult != nil, Aborted: aborted}
		if p := e.TestResult; p != nil {
			if p.Status != "" {
				r.Status = p.Status
			}
			r.StatusDetails, r.CachedLocally, r.Outputs, r.Warnings = p.StatusDetails, p.CachedLocally, p.TestActionOutput, p.Warning
			var err error
			var durationMillis int64
			if p.TestAttemptDurationMillis != nil {
				durationMillis = int64(*p.TestAttemptDurationMillis)
			}
			r.HasDuration = p.TestAttemptDuration != "" || p.TestAttemptDurationMillis != nil
			if r.Start, r.Duration, err = attemptTime(p.TestAttemptStart, p.TestAttemptDuration, int64(p.TestAttemptStartMillisEpoch), durationMillis); err != nil {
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
		t := TestSummary{Event: n, Label: id.TestSummary.Label, Configuration: id.TestSummary.Configuration.id(), HasPayload: e.TestSummary != nil, Aborted: aborted}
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
	for _, child := range e.Children {
		if c := child.TargetCompleted; c != nil {
			s.AnnouncedTargets = append(s.AnnouncedTargets, TargetID{Label: c.Label, Configuration: c.Configuration.id(), Aspect: c.Aspect})
		}
		if r := child.TestResult; r != nil {
			s.AnnouncedTests = append(s.AnnouncedTests, ResultID{Label: r.Label, Configuration: r.Configuration.id(), Run: r.Run, Shard: r.Shard, Attempt: r.Attempt})
		}
	}
	if e.LastMessage {
		s.LastMessage = true
	}
	return nil
}

// rootCauseStderr is the stderr reference of the first of causes, in order, whose ActionExecuted
// the stream holds with one; nil where none.
func (s *Stream) rootCauseStderr(causes []ActionID) *File {
	for _, cause := range causes {
		if i, ok := s.actionAt[cause]; ok && s.Actions[i].Stderr != nil {
			return s.Actions[i].Stderr
		}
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
