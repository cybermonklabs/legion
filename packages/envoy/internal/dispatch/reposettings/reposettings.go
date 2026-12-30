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
	"path"
	"slices"
	"strings"
	"time"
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

// Parse reads the settings from their JSON form, an object keyed by owner/name. An empty raw
// value holds no repository.
func Parse(raw string) (Settings, error) {
	settings := Settings{}
	if strings.TrimSpace(raw) == "" {
		return settings, nil
	}
	var entries map[string]repositoryJSON
	decoder := json.NewDecoder(bytes.NewReader([]byte(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&entries); err != nil {
		return nil, fmt.Errorf("read the repository settings: %w", err)
	}
	if decoder.More() {
		return nil, errors.New("read the repository settings: more than one JSON value")
	}
	for name, entry := range entries {
		repository, err := entry.repository(name)
		if err != nil {
			return nil, fmt.Errorf("repository %q: %w", name, err)
		}
		if _, twice := settings[repository.Name]; twice {
			return nil, fmt.Errorf("repository %q is named twice", repository.Name)
		}
		settings[repository.Name] = repository
	}
	return settings, nil
}

func (entry repositoryJSON) repository(name string) (Repository, error) {
	owner, repo, slash := strings.Cut(name, "/")
	if !slash || owner == "" || repo == "" || strings.Contains(repo, "/") || strings.TrimSpace(name) != name {
		return Repository{}, errors.New("the key must be a GitHub owner/name")
	}
	if entry.ID <= 0 {
		return Repository{}, errors.New("id must be the repository's positive GitHub ID")
	}
	if entry.DefaultBranch == "" || strings.ContainsAny(entry.DefaultBranch, " \t\n") {
		return Repository{}, errors.New("default_branch must name the repository's default branch")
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
