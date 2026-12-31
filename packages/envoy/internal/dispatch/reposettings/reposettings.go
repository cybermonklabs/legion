// Package reposettings holds the settings that Dispatch's deployment keeps for each repository:
// which workflow files may report test results, which reusable workflow publishes those reports,
// and which CI jobs judge a whole suite. A pull request cannot change them, and no code names a
// workflow or a job in their place.
package reposettings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/reponame"
)

// Repository is one repository's settings.
type Repository struct {
	// Name is the repository's owner/name in lower case.
	Name string
	// ID is the repository's numeric GitHub ID, which a report's token must carry.
	ID int64
	// DefaultBranch is the branch whose copy of Publisher alone may send a report, and whose
	// pushes report as main.
	DefaultBranch string
	// Publisher is the path of the reusable workflow whose job sends the reports.
	Publisher string
	// Producers are the workflow files whose runs may report.
	Producers []Producer
	// SuiteJobs are the CI jobs that judge a whole suite and so prove no single check.
	SuiteJobs []string
}

// Producer is one workflow file whose runs may report.
type Producer struct {
	// Workflow is the workflow file's path, such as .github/workflows/ci.yaml.
	Workflow string
	// Timeout is how long an attempt of the workflow may run before its missing report is owed.
	Timeout time.Duration
	// MergeGroup is whether the workflow's merge_group runs may report.
	MergeGroup bool
}

// Settings are the repositories' settings by lower-case owner/name.
type Settings map[string]Repository

type repositoryJSON struct {
	ID            int64          `json:"id"`
	DefaultBranch string         `json:"default_branch"`
	Publisher     string         `json:"publisher"`
	Producers     []producerJSON `json:"producers"`
	SuiteJobs     []string       `json:"suite_jobs"`
}

type producerJSON struct {
	Workflow   string `json:"workflow"`
	Timeout    string `json:"timeout"`
	MergeGroup bool   `json:"merge_group"`
}

// Parse reads the settings from their JSON form, one object keyed by owner/name. An empty raw
// value holds no repository. A key named twice, in any case, is refused.
func Parse(raw string) (Settings, error) {
	settings := Settings{}
	if strings.TrimSpace(raw) == "" {
		return settings, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return nil, errors.New("read the repository settings: they must be one JSON object keyed by owner/name")
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("read the repository settings: %w", err)
		}
		name, _ := key.(string)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("repository %q: %w", name, err)
		}
		if err := uniqueMembers(value); err != nil {
			return nil, fmt.Errorf("repository %q: %w", name, err)
		}
		var entry repositoryJSON
		strict := json.NewDecoder(bytes.NewReader(value))
		strict.DisallowUnknownFields()
		if err := strict.Decode(&entry); err != nil {
			return nil, fmt.Errorf("repository %q: %w", name, err)
		}
		repository, err := entry.repository(name)
		if err != nil {
			return nil, fmt.Errorf("repository %q: %w", name, err)
		}
		if _, twice := settings[repository.Name]; twice {
			return nil, fmt.Errorf("repository %q is named twice", repository.Name)
		}
		settings[repository.Name] = repository
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return nil, errors.New("read the repository settings: the object does not end")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("read the repository settings: more than one JSON value")
	}
	return settings, nil
}

func (entry repositoryJSON) repository(name string) (Repository, error) {
	if _, _, err := reponame.SplitGitHubRepo(name); err != nil {
		return Repository{}, fmt.Errorf("the key: %w", err)
	}
	if entry.ID <= 0 {
		return Repository{}, errors.New("id must be the repository's positive GitHub ID")
	}
	if !branchName(entry.DefaultBranch) {
		return Repository{}, fmt.Errorf("default_branch: %q is not a branch name Git allows", entry.DefaultBranch)
	}
	if err := workflowPath(entry.Publisher); err != nil {
		return Repository{}, fmt.Errorf("publisher: %w", err)
	}
	if len(entry.Producers) == 0 {
		return Repository{}, errors.New("producers must name at least one workflow file")
	}
	out := Repository{Name: strings.ToLower(name), ID: entry.ID, DefaultBranch: entry.DefaultBranch, Publisher: entry.Publisher}
	for _, producer := range entry.Producers {
		if err := workflowPath(producer.Workflow); err != nil {
			return Repository{}, fmt.Errorf("producer: %w", err)
		}
		if producer.Workflow == entry.Publisher {
			return Repository{}, fmt.Errorf("producer %s is the publisher", producer.Workflow)
		}
		if _, twice := out.Producer(producer.Workflow); twice {
			return Repository{}, fmt.Errorf("producer %s is named twice", producer.Workflow)
		}
		timeout, err := time.ParseDuration(producer.Timeout)
		if err != nil || timeout <= 0 {
			return Repository{}, fmt.Errorf("producer %s: timeout must be a positive duration such as 3h", producer.Workflow)
		}
		out.Producers = append(out.Producers, Producer{Workflow: producer.Workflow, Timeout: timeout, MergeGroup: producer.MergeGroup})
	}
	for _, job := range entry.SuiteJobs {
		if strings.TrimSpace(job) == "" || strings.TrimSpace(job) != job {
			return Repository{}, fmt.Errorf("suite_jobs: %q is not a job name", job)
		}
		if slices.Contains(out.SuiteJobs, job) {
			return Repository{}, fmt.Errorf("suite_jobs: %s is named twice", job)
		}
		out.SuiteJobs = append(out.SuiteJobs, job)
	}
	return out, nil
}

func workflowPath(file string) error {
	if file == "" || path.Clean(file) != file || path.IsAbs(file) || strings.HasPrefix(file, "../") || strings.ContainsAny(file, "@ \t\n") {
		return fmt.Errorf("%q is not a workflow file path such as .github/workflows/ci.yaml", file)
	}
	return nil
}

// uniqueMembers refuses an object, at any depth of value, that names one member twice in any case,
// or names a member in other than ASCII: Go's decoder matches a member to its field under Unicode
// case folding and keeps the last of two.
func uniqueMembers(value json.RawMessage) error {
	type frame struct {
		object, wantKey bool
		keys            map[string]bool
	}
	decoder := json.NewDecoder(bytes.NewReader(value))
	var stack []*frame
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		switch token {
		case json.Delim('{'), json.Delim('['):
			if top != nil && top.object {
				top.wantKey = true
			}
			stack = append(stack, &frame{object: token == json.Delim('{'), wantKey: true, keys: map[string]bool{}})
		case json.Delim('}'), json.Delim(']'):
			stack = stack[:len(stack)-1]
		default:
			switch {
			case top == nil || !top.object:
			case top.wantKey:
				name := fmt.Sprint(token)
				if strings.ContainsFunc(name, func(r rune) bool { return r > unicode.MaxASCII }) {
					return fmt.Errorf("member %q is not ASCII, which Go's decoder could match to another member's field", name)
				}
				key := strings.ToLower(name)
				if top.keys[key] {
					return fmt.Errorf("member %q is named twice", name)
				}
				top.keys[key], top.wantKey = true, false
			default:
				top.wantKey = true
			}
		}
	}
}

// branchName answers whether name is a branch name that git check-ref-format --branch takes.
func branchName(name string) bool {
	if name == "" || name == "@" || name == "HEAD" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") ||
		strings.HasSuffix(name, ".") || strings.Contains(name, "..") || strings.Contains(name, "//") || strings.Contains(name, "@{") ||
		strings.ContainsAny(name, " ~^:?*[\\") {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	for part := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// Of answers the settings of repo, an owner/name in any case.
func (s Settings) Of(repo string) (Repository, bool) {
	repository, ok := s[strings.ToLower(repo)]
	return repository, ok
}

// Producer answers the producer whose workflow file is workflow.
func (r Repository) Producer(workflow string) (Producer, bool) {
	for _, producer := range r.Producers {
		if producer.Workflow == workflow {
			return producer, true
		}
	}
	return Producer{}, false
}

// PublisherRef is the job_workflow_ref that the publisher's job at the default branch carries.
func (r Repository) PublisherRef() string {
	return r.Name + "/" + r.Publisher + "@refs/heads/" + r.DefaultBranch
}

// IsSuiteJob answers whether the settings of repo name job as one that judges a whole suite.
func (s Settings) IsSuiteJob(repo, job string) bool {
	repository, ok := s.Of(repo)
	return ok && slices.Contains(repository.SuiteJobs, job)
}
