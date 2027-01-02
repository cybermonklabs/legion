// Package mergebotbuild reaches the build service through its manager's and its worker's Kubernetes APIs
// and reads its published results from Cloud Storage.
package mergebotbuild

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"golang.org/x/oauth2"
)

// Endpoint is one cluster's API server: its URL and the PEM of its certificate authority.
type Endpoint struct {
	Server string
	CAData []byte
}

// Kube calls one cluster's API server as the Google identity of its token source.
type Kube struct {
	endpoint           Endpoint
	namespace          string
	client             *http.Client
	stream             *http.Client
	limit              time.Duration
	WorkloadAPIVersion string
}

const kubeCallLimit = 60 * time.Second

// NewKube is a client of the endpoint's API server in namespace, with tokens from tokens.
func NewKube(endpoint Endpoint, namespace string, tokens oauth2.TokenSource) (*Kube, error) {
	return newKube(endpoint, namespace, tokens, kubeCallLimit)
}

func newKube(endpoint Endpoint, namespace string, tokens oauth2.TokenSource, limit time.Duration) (*Kube, error) {
	var pool *x509.CertPool
	if len(endpoint.CAData) > 0 {
		pool = x509.NewCertPool()
		if !pool.AppendCertsFromPEM(endpoint.CAData) {
			return nil, errors.New("mergebotbuild: the endpoint's certificate authority is not PEM")
		}
	}
	if endpoint.Server == "" || namespace == "" {
		return nil, errors.New("mergebotbuild: no API server or namespace")
	}
	if !strings.HasPrefix(endpoint.Server, "https://") {
		return nil, fmt.Errorf("mergebotbuild: the API server %q is not https", endpoint.Server)
	}
	transport := &oauth2.Transport{Source: tokens, Base: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: limit}).DialContext,
		TLSClientConfig:       &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   limit,
		ResponseHeaderTimeout: limit,
	}}
	return &Kube{endpoint: endpoint, namespace: namespace,
		client: &http.Client{Timeout: limit, Transport: transport},
		stream: &http.Client{Transport: transport},
		limit:  limit,
	}, nil
}

type statusError struct {
	code int
	body string
}

func (e statusError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.code, e.body) }

const (
	kubeResponseLimit   = 64 << 20
	kubeStatusTextLimit = 2000
)

func (k *Kube) do(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		data, ok := body.(json.RawMessage)
		if !ok {
			var err error
			if data, err = json.Marshal(body); err != nil {
				return err
			}
		}
		reader = bytes.NewReader(data)
	}
	resp, err := k.request(ctx, k.client, method, path, reader)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, kubeResponseLimit))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return statusError{code: resp.StatusCode, body: string(bytes.TrimSpace(data[:min(len(data), kubeStatusTextLimit)]))}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (k *Kube) request(ctx context.Context, client *http.Client, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, k.endpoint.Server+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return client.Do(req)
}

func notFound(err error) bool {
	var s statusError
	return errors.As(err, &s) && s.code == http.StatusNotFound
}

type kubeObjectMetadata struct {
	Name            string            `json:"name"`
	UID             string            `json:"uid"`
	ResourceVersion string            `json:"resourceVersion"`
	Labels          map[string]string `json:"labels"`
}

type kubeDeleteOptions struct {
	APIVersion        string            `json:"apiVersion"`
	Kind              string            `json:"kind"`
	Preconditions     kubePreconditions `json:"preconditions"`
	PropagationPolicy string            `json:"propagationPolicy"`
}

type kubePreconditions struct {
	UID string `json:"uid"`
}

type kubeJob struct {
	Metadata struct {
		kubeObjectMetadata
		CreationTimestamp time.Time `json:"creationTimestamp"`
		DeletionTimestamp time.Time `json:"deletionTimestamp"`
	} `json:"metadata"`
	Status struct {
		CompletionTime time.Time `json:"completionTime"`
		Conditions     []struct {
			Type, Status, Reason string
			LastTransitionTime   time.Time `json:"lastTransitionTime"`
		} `json:"conditions"`
	} `json:"status"`
}

func (j kubeJob) job() mergebot.BuildJob {
	out := mergebot.BuildJob{
		Name:        j.Metadata.Name,
		UID:         j.Metadata.UID,
		Labels:      j.Metadata.Labels,
		CreatedAt:   j.Metadata.CreationTimestamp,
		CompletedAt: j.Status.CompletionTime,
		DeletionAt:  j.Metadata.DeletionTimestamp,
	}
	for _, c := range j.Status.Conditions {
		if c.Status != "True" {
			continue
		}
		switch c.Type {
		case "Complete":
			out.Complete = true
			if out.CompletedAt.IsZero() {
				out.CompletedAt = c.LastTransitionTime
			}
		case "Failed":
			out.Failed, out.FailedReason = true, c.Reason
		}
	}
	return out
}

func (k *Kube) jobsPath() string {
	return "/apis/batch/v1/namespaces/" + url.PathEscape(k.namespace) + "/jobs"
}

// CreateJob creates job. A call that sent the Job and got no answer, or an answer that cannot be
// read, is ErrBuildNoAnswer: the Job may exist.
func (k *Kube) CreateJob(ctx context.Context, job json.RawMessage) (string, string, error) {
	var created kubeJob
	err := k.do(ctx, http.MethodPost, k.jobsPath(), job, &created)
	var s statusError
	switch {
	case err == nil && created.Metadata.UID != "" && created.Metadata.Name != "":
		return created.Metadata.Name, created.Metadata.UID, nil
	case err == nil:
		return "", "", fmt.Errorf("%w: the answer gave no name or UID", mergebot.ErrBuildNoAnswer)
	case errors.As(err, &s) && s.code < 500:
		return "", "", err
	default:
		return "", "", fmt.Errorf("%w: %v", mergebot.ErrBuildNoAnswer, err)
	}
}

func (k *Kube) GetJob(ctx context.Context, name string) (mergebot.BuildJob, bool, error) {
	var j kubeJob
	err := k.do(ctx, http.MethodGet, k.jobsPath()+"/"+url.PathEscape(name), nil, &j)
	if notFound(err) {
		return mergebot.BuildJob{}, false, nil
	}
	if err != nil {
		return mergebot.BuildJob{}, false, err
	}
	return j.job(), true, nil
}

func (k *Kube) ListJobs(ctx context.Context, key, value string) ([]mergebot.BuildJob, error) {
	var list struct{ Items []kubeJob }
	if err := k.do(ctx, http.MethodGet, k.jobsPath()+"?labelSelector="+url.QueryEscape(key+"="+value), nil, &list); err != nil {
		return nil, err
	}
	jobs := make([]mergebot.BuildJob, len(list.Items))
	for i, j := range list.Items {
		jobs[i] = j.job()
	}
	return jobs, nil
}

// DeleteJob deletes the Job with a precondition on its UID, and its pods with it.
func (k *Kube) DeleteJob(ctx context.Context, name, uid string) error {
	if uid == "" {
		return errors.New("mergebotbuild: a delete needs the UID of its precondition")
	}
	opts := kubeDeleteOptions{APIVersion: "v1", Kind: "DeleteOptions", Preconditions: kubePreconditions{UID: uid}, PropagationPolicy: "Background"}
	err := k.do(ctx, http.MethodDelete, k.jobsPath()+"/"+url.PathEscape(name), opts, nil)
	var s statusError
	if errors.As(err, &s) && s.code == http.StatusConflict {
		return fmt.Errorf("%w: %v", mergebot.ErrBuildPreconditionFailed, err)
	}
	return err
}

// Workload reads the Kueue Workload of the manager Job uid.
func (k *Kube) Workload(ctx context.Context, uid string) (mergebot.BuildWorkload, bool, error) {
	var list struct {
		Items []struct {
			Status struct {
				ClusterName string `json:"clusterName"`
				Conditions  []struct {
					Type, Status       string
					LastTransitionTime time.Time `json:"lastTransitionTime"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	version := k.WorkloadAPIVersion
	if version == "" {
		version = "v1beta2"
	}
	path := "/apis/kueue.x-k8s.io/" + url.PathEscape(version) + "/namespaces/" + url.PathEscape(k.namespace) + "/workloads?labelSelector=" + url.QueryEscape("kueue.x-k8s.io/job-uid="+uid)
	if err := k.do(ctx, http.MethodGet, path, nil, &list); err != nil {
		return mergebot.BuildWorkload{}, false, err
	}
	if len(list.Items) != 1 {
		return mergebot.BuildWorkload{}, false, nil
	}
	w := mergebot.BuildWorkload{Cluster: list.Items[0].Status.ClusterName}
	for _, c := range list.Items[0].Status.Conditions {
		if c.Type == "Admitted" && c.Status == "True" {
			w.Admitted, w.AdmittedAt = true, c.LastTransitionTime
		}
	}
	return w, true, nil
}

type kubeContainerStatus struct {
	Name  string `json:"name"`
	State struct {
		Terminated *struct {
			ExitCode int    `json:"exitCode"`
			Message  string `json:"message"`
		} `json:"terminated"`
	} `json:"state"`
}

type kubePod struct {
	Metadata struct {
		kubeObjectMetadata
		OwnerReferences []struct {
			UID        string `json:"uid"`
			Controller bool   `json:"controller"`
		} `json:"ownerReferences"`
	} `json:"metadata"`
	Status struct {
		Phase                      string                `json:"phase"`
		ContainerStatuses          []kubeContainerStatus `json:"containerStatuses"`
		InitContainerStatuses      []kubeContainerStatus `json:"initContainerStatuses"`
		EphemeralContainerStatuses []kubeContainerStatus `json:"ephemeralContainerStatuses"`
	} `json:"status"`
}

func (p kubePod) pod() mergebot.BuildPod {
	out := mergebot.BuildPod{Name: p.Metadata.Name, UID: p.Metadata.UID, Phase: p.Status.Phase}
	for _, o := range p.Metadata.OwnerReferences {
		if o.Controller {
			out.OwnerUID = o.UID
		}
	}
	for _, statuses := range [][]kubeContainerStatus{p.Status.ContainerStatuses, p.Status.InitContainerStatuses, p.Status.EphemeralContainerStatuses} {
		for _, c := range statuses {
			if end := c.State.Terminated; end != nil {
				out.Ended = append(out.Ended, mergebot.BuildContainerEnd{Name: c.Name, ExitCode: end.ExitCode, Message: end.Message})
			}
		}
	}
	return out
}

func (k *Kube) podsPath() string {
	return "/api/v1/namespaces/" + url.PathEscape(k.namespace) + "/pods"
}

func (k *Kube) watchCollection(query mergebot.BuildWatchQuery) (string, error) {
	if query.Label == "" {
		return "", errors.New("mergebotbuild: a watch requires the run token label")
	}
	var path string
	switch query.Resource {
	case mergebot.BuildWatchJobs:
		path = k.jobsPath()
	case mergebot.BuildWatchPods:
		path = k.podsPath()
	default:
		return "", fmt.Errorf("mergebotbuild: unsupported watch resource %q", query.Resource)
	}
	return path + "?labelSelector=" + url.QueryEscape(query.Label), nil
}

func decodeWatchObject(query mergebot.BuildWatchQuery, data json.RawMessage) (mergebot.BuildWatchObject, error) {
	var object mergebot.BuildWatchObject
	var metadata kubeObjectMetadata
	switch query.Resource {
	case mergebot.BuildWatchJobs:
		var j kubeJob
		if err := json.Unmarshal(data, &j); err != nil {
			return object, err
		}
		job := j.job()
		object.Job, metadata = &job, j.Metadata.kubeObjectMetadata
	case mergebot.BuildWatchPods:
		var p kubePod
		if err := json.Unmarshal(data, &p); err != nil {
			return object, err
		}
		pod := p.pod()
		object.Pod, metadata = &pod, p.Metadata.kubeObjectMetadata
	}
	if metadata.ResourceVersion == "" {
		return mergebot.BuildWatchObject{}, errors.New("mergebotbuild: watched object has no resourceVersion")
	}
	object.Version = metadata.ResourceVersion
	object.Token = metadata.Labels[query.Label]
	return object, nil
}

// ListWatch reads a consistent snapshot of Dispatch's objects and its collection resourceVersion.
func (k *Kube) ListWatch(ctx context.Context, query mergebot.BuildWatchQuery) (mergebot.BuildWatchBatch, error) {
	path, err := k.watchCollection(query)
	if err != nil {
		return mergebot.BuildWatchBatch{}, err
	}
	var list struct {
		Metadata struct {
			ResourceVersion string `json:"resourceVersion"`
			Continue        string `json:"continue"`
		} `json:"metadata"`
		Items []json.RawMessage `json:"items"`
	}
	if err := k.do(ctx, http.MethodGet, path, nil, &list); err != nil {
		return mergebot.BuildWatchBatch{}, err
	}
	if list.Metadata.ResourceVersion == "" || list.Metadata.Continue != "" {
		return mergebot.BuildWatchBatch{}, errors.New("mergebotbuild: list did not give a complete versioned snapshot")
	}
	batch := mergebot.BuildWatchBatch{Version: list.Metadata.ResourceVersion, Snapshot: true}
	for _, item := range list.Items {
		object, err := decodeWatchObject(query, item)
		if err != nil {
			return mergebot.BuildWatchBatch{}, err
		}
		batch.Objects = append(batch.Objects, object)
	}
	return batch, nil
}

// Watch streams the changes of Dispatch's objects and bookmarks from version until the stream
// closes or consume returns an error. An error before the stream opens wraps
// mergebot.ErrBuildWatchNotOpened, except an expired version, which is mergebot.ErrBuildWatchExpired.
func (k *Kube) Watch(ctx context.Context, query mergebot.BuildWatchQuery, version string, consume func(mergebot.BuildWatchBatch) error) error {
	path, err := k.watchCollection(query)
	if err != nil {
		return fmt.Errorf("%w: %w", mergebot.ErrBuildWatchNotOpened, err)
	}
	if version == "" {
		return fmt.Errorf("%w: mergebotbuild: watch requires a resourceVersion", mergebot.ErrBuildWatchNotOpened)
	}
	params := url.Values{
		"watch":               {"true"},
		"resourceVersion":     {version},
		"allowWatchBookmarks": {"true"},
	}
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	resp, err := k.request(streamCtx, k.stream, http.MethodGet, path+"&"+params.Encode(), nil)
	if err != nil {
		return fmt.Errorf("%w: %w", mergebot.ErrBuildWatchNotOpened, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusGone {
		return mergebot.ErrBuildWatchExpired
	}
	if resp.StatusCode/100 != 2 {
		bounded, stop := context.WithTimeout(streamCtx, k.limit)
		defer stop()
		stopCancel := context.AfterFunc(bounded, cancel)
		data, err := io.ReadAll(io.LimitReader(resp.Body, kubeStatusTextLimit))
		stopCancel()
		if err != nil {
			return fmt.Errorf("%w: HTTP %d: %w", mergebot.ErrBuildWatchNotOpened, resp.StatusCode, err)
		}
		return fmt.Errorf("%w: %w", mergebot.ErrBuildWatchNotOpened, statusError{code: resp.StatusCode, body: string(bytes.TrimSpace(data))})
	}
	decoder := json.NewDecoder(resp.Body)
	for {
		var event struct {
			Type   string          `json:"type"`
			Object json.RawMessage `json:"object"`
		}
		if err := decoder.Decode(&event); err != nil {
			return err
		}
		var batch mergebot.BuildWatchBatch
		switch event.Type {
		case "ADDED", "MODIFIED", "DELETED":
			object, err := decodeWatchObject(query, event.Object)
			if err != nil {
				return err
			}
			object.Deleted = event.Type == "DELETED"
			batch = mergebot.BuildWatchBatch{Version: object.Version, Objects: []mergebot.BuildWatchObject{object}}
		case "BOOKMARK":
			var bookmark struct {
				Metadata kubeObjectMetadata `json:"metadata"`
			}
			if err := json.Unmarshal(event.Object, &bookmark); err != nil {
				return err
			}
			if bookmark.Metadata.ResourceVersion == "" {
				return errors.New("mergebotbuild: bookmark has no resourceVersion")
			}
			batch.Version = bookmark.Metadata.ResourceVersion
		case "ERROR":
			var status struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(event.Object, &status); err != nil {
				return err
			}
			if status.Code == http.StatusGone {
				return mergebot.ErrBuildWatchExpired
			}
			return statusError{code: status.Code, body: status.Message[:min(len(status.Message), kubeStatusTextLimit)]}
		default:
			return fmt.Errorf("mergebotbuild: unexpected watch event type %.100q", event.Type)
		}
		if err := consume(batch); err != nil {
			return err
		}
	}
}

var (
	_ mergebot.BuildManager = (*Kube)(nil)
	_ mergebot.BuildBucket  = Bucket{}
)
