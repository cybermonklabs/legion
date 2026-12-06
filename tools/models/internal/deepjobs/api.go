package deepjobs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
)

const (
	appLabel    = "app.kubernetes.io/name"
	modelLabel  = "formal-model/model"
	commitLabel = "formal-model/commit"
	rowLabel    = "formal-model/row"
)

var commitSHA = regexp.MustCompile(`^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)

// Job contains only the metadata and conditions reconciliation needs. No pod or log API is used.
type Job struct {
	Metadata struct {
		Name              string            `json:"name"`
		Labels            map[string]string `json:"labels"`
		Annotations       map[string]string `json:"annotations"`
		CreationTimestamp time.Time         `json:"creationTimestamp"`
	} `json:"metadata"`
	Status struct {
		Conditions []struct{ Type, Status string } `json:"conditions"`
	} `json:"status"`
}

func (j Job) Commit() string {
	if full := j.Metadata.Annotations[commitLabel]; full != "" {
		return full
	}
	return j.Metadata.Labels[commitLabel]
}

// Active includes suspended and queued Jobs: only a terminal True condition ends a Job.
func (j Job) Active() bool {
	for _, c := range j.Status.Conditions {
		if (c.Type == "Complete" || c.Type == "Failed") && c.Status == "True" {
			return false
		}
	}
	return true
}

type Kubernetes struct {
	HTTP                   *http.Client
	Base, Namespace, Token string
	secrets                []string
}

func (k *Kubernetes) jobsURL() string {
	return strings.TrimRight(k.Base, "/") + "/apis/batch/v1/namespaces/" + url.PathEscape(k.Namespace) + "/jobs"
}

// ListJobs follows Kubernetes continuation tokens without changing the model selector.
func (k *Kubernetes) ListJobs(ctx context.Context, model string) ([]Job, error) {
	q := url.Values{"labelSelector": {appLabel + "=formal-model," + modelLabel + "=" + model}}
	var jobs []Job
	seen := map[string]bool{}
	for {
		var page struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []Job `json:"items"`
		}
		status, err := requestJSON(ctx, k.HTTP, "list Jobs", http.MethodGet, k.jobsURL()+"?"+q.Encode(), "Bearer "+k.Token, nil, &page, k.secrets, false)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("list Jobs: HTTP %d", status)
		}
		jobs = append(jobs, page.Items...)
		if page.Metadata.Continue == "" {
			return jobs, nil
		}
		if seen[page.Metadata.Continue] {
			return nil, errors.New("list Jobs: repeated continuation token")
		}
		seen[page.Metadata.Continue] = true
		q.Set("continue", page.Metadata.Continue)
	}
}

func (k *Kubernetes) CreateJob(ctx context.Context, document map[string]any) error {
	_, err := requestJSON(ctx, k.HTTP, "create Job", http.MethodPost, k.jobsURL(), "Bearer "+k.Token, document, nil, k.secrets, false)
	return err
}

// DeleteJob retires only the named Job in the manager namespace, with its pods: the API's default for a Job
// orphans them, and the build manager refuses a Job delete that does not set propagationPolicy Background or
// Foreground (or orphanDependents false). A previous tick may already have removed it; Kubernetes can also
// acknowledge deletion asynchronously.
func (k *Kubernetes) DeleteJob(ctx context.Context, name string) error {
	if name == "" {
		return errors.New("delete Job: missing Job name")
	}
	options := map[string]any{"kind": "DeleteOptions", "apiVersion": "v1", "propagationPolicy": "Background"}
	status, err := requestJSON(ctx, k.HTTP, "delete Job "+name, http.MethodDelete, k.jobsURL()+"/"+url.PathEscape(name), "Bearer "+k.Token, options, nil, k.secrets, false)
	if status == http.StatusAccepted || status == http.StatusNoContent || status == http.StatusNotFound {
		return nil
	}
	return err
}

// Outcome mirrors the runner's stable outcome.json format, including report order.
type Outcome struct {
	Model, Depth, Row, Commit string
	Status                    string
	ExitCode                  int
	Rows                      []struct{ Status, Line string }
	Written                   time.Time
}

type Store struct {
	Google                *Google
	Token, Bucket, Prefix string
}

func (s *Store) ReadOutcome(ctx context.Context, model, commit, row string) (*Outcome, error) {
	object := path.Join(s.Prefix, model, commit, buildjob.Slug(row), "outcome.json")
	endpoint := strings.TrimRight(s.Google.GCSBase, "/") + "/storage/v1/b/" + url.PathEscape(s.Bucket) + "/o/" + url.PathEscape(object) + "?alt=media"
	var result Outcome
	status, err := requestJSON(ctx, s.Google.HTTP, "read outcome.json", http.MethodGet, endpoint, "Bearer "+s.Token, nil, &result, s.Google.secrets, false)
	if err != nil || status == http.StatusNotFound {
		return nil, err
	}
	if result.Model != model || result.Depth != "deep" || result.Row != row || result.Commit != commit {
		return nil, errors.New("outcome.json identity mismatch (model, depth, row or commit)")
	}
	return &result, nil
}

// StartRecord is started.json: invocation evidence, never a proof result.
type StartRecord struct {
	Model, Depth, Row, Commit string
	Written                   time.Time
}

func (s *Store) ReadStart(ctx context.Context, model, commit, row string) (*StartRecord, error) {
	object := path.Join(s.Prefix, model, commit, buildjob.Slug(row), "started.json")
	endpoint := strings.TrimRight(s.Google.GCSBase, "/") + "/storage/v1/b/" + url.PathEscape(s.Bucket) + "/o/" + url.PathEscape(object) + "?alt=media"
	var result StartRecord
	status, err := requestJSON(ctx, s.Google.HTTP, "read started.json", http.MethodGet, endpoint, "Bearer "+s.Token, nil, &result, s.Google.secrets, false)
	if err != nil || status == http.StatusNotFound {
		return nil, err
	}
	if result.Model != model || result.Depth != "deep" || result.Row != row || result.Commit != commit {
		return nil, errors.New("started.json identity mismatch (model, depth, row or commit)")
	}
	if result.Written.IsZero() {
		return nil, errors.New("started.json has no Written time")
	}
	return &result, nil
}

// Record is durable evidence that a row has started, even after its Jobs expire.
// Listing row.json, outcome.json and started.json also discovers bootstrap failures.
type Record struct {
	Commit, Slug string
	Updated      time.Time
}

func (s *Store) ListRecords(ctx context.Context, model string) ([]Record, error) {
	prefix := strings.TrimPrefix(path.Join(s.Prefix, model), "/") + "/"
	q := url.Values{"prefix": {prefix}, "fields": {"items(name,updated),nextPageToken"}}
	seen := map[string]bool{}
	var records []Record
	for {
		var page struct {
			NextPageToken string
			Items         []struct {
				Name    string
				Updated time.Time
			}
		}
		endpoint := strings.TrimRight(s.Google.GCSBase, "/") + "/storage/v1/b/" + url.PathEscape(s.Bucket) + "/o?" + q.Encode()
		status, err := requestJSON(ctx, s.Google.HTTP, "list row records", http.MethodGet, endpoint, "Bearer "+s.Token, nil, &page, s.Google.secrets, false)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("list row records: HTTP %d", status)
		}
		for _, item := range page.Items {
			relative, ok := strings.CutPrefix(item.Name, prefix)
			if !ok {
				continue
			}
			parts := strings.Split(relative, "/")
			if len(parts) == 3 && commitSHA.MatchString(parts[0]) && parts[1] != "" && (parts[2] == "row.json" || parts[2] == "outcome.json" || parts[2] == "started.json") {
				records = append(records, Record{parts[0], parts[1], item.Updated})
			}
		}
		if page.NextPageToken == "" {
			return records, nil
		}
		if seen[page.NextPageToken] {
			return nil, errors.New("list row records: repeated page token")
		}
		seen[page.NextPageToken] = true
		q.Set("pageToken", page.NextPageToken)
	}
}

func rowJobs(jobs []Job, commit, row string) []Job {
	var matching []Job
	slug := buildjob.Slug(row)
	for _, job := range jobs {
		if job.Commit() == commit && job.Metadata.Labels[rowLabel] == slug {
			matching = append(matching, job)
		}
	}
	slices.SortFunc(matching, func(a, b Job) int {
		if order := a.Metadata.CreationTimestamp.Compare(b.Metadata.CreationTimestamp); order != 0 {
			return order
		}
		return strings.Compare(a.Metadata.Name, b.Metadata.Name)
	})
	return matching
}
