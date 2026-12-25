// Package mergebotbuild reaches the build service for the merge bot's build-service tester: the
// manager's and the worker's Kubernetes APIs over REST, and the run's objects in Cloud Storage.
// It names nothing of Theorem's; the deployment gives each endpoint, namespace and bucket.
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
	endpoint  Endpoint
	namespace string
	client    *http.Client
	// WorkloadAPIVersion is the served version of Kueue's Workload API, v1beta2 where unset.
	WorkloadAPIVersion string
}

// NewKube is a client of the endpoint's API server in namespace, with tokens from tokens.
func NewKube(endpoint Endpoint, namespace string, tokens oauth2.TokenSource) (*Kube, error) {
	pool := x509.NewCertPool()
	if len(endpoint.CAData) > 0 && !pool.AppendCertsFromPEM(endpoint.CAData) {
		return nil, errors.New("mergebotbuild: the endpoint's certificate authority is not PEM")
	}
	if endpoint.Server == "" || namespace == "" {
		return nil, errors.New("mergebotbuild: no API server or namespace")
	}
	if !strings.HasPrefix(endpoint.Server, "https://") {
		return nil, fmt.Errorf("mergebotbuild: the API server %q is not https", endpoint.Server)
	}
	base := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	return &Kube{endpoint: endpoint, namespace: namespace, client: &http.Client{
		Timeout:   60 * time.Second,
		Transport: &oauth2.Transport{Source: tokens, Base: base},
	}}, nil
}

type statusError struct {
	code int
	body string
}

func (e statusError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.code, e.body) }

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
	req, err := http.NewRequestWithContext(ctx, method, k.endpoint.Server+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := k.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return statusError{code: resp.StatusCode, body: string(bytes.TrimSpace(data[:min(len(data), 2000)]))}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func notFound(err error) bool {
	var s statusError
	return errors.As(err, &s) && s.code == http.StatusNotFound
}

type kubeJob struct {
	Metadata struct {
		Name              string            `json:"name"`
		UID               string            `json:"uid"`
		Labels            map[string]string `json:"labels"`
		CreationTimestamp time.Time         `json:"creationTimestamp"`
	} `json:"metadata"`
	Status struct {
		Conditions []struct {
			Type, Status, Reason string
		} `json:"conditions"`
	} `json:"status"`
}

func (j kubeJob) job() mergebot.BuildJob {
	out := mergebot.BuildJob{Name: j.Metadata.Name, UID: j.Metadata.UID, Labels: j.Metadata.Labels, CreatedAt: j.Metadata.CreationTimestamp}
	for _, c := range j.Status.Conditions {
		if c.Status != "True" {
			continue
		}
		switch c.Type {
		case "Complete":
			out.Complete = true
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
	opts := map[string]any{"kind": "DeleteOptions", "apiVersion": "v1", "propagationPolicy": "Background",
		"preconditions": map[string]string{"uid": uid}}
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
				ClusterName string          `json:"clusterName"`
				Admission   json.RawMessage `json:"admission"`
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
	st := list.Items[0].Status
	w := mergebot.BuildWorkload{Cluster: st.ClusterName}
	for _, c := range st.Conditions {
		if c.Type == "Admitted" && c.Status == "True" {
			w.Admitted, w.AdmittedAt = true, c.LastTransitionTime
		}
	}
	return w, true, nil
}

// Pods reads the pods of the worker Job uid, each with the end of each container that ended.
func (k *Kube) Pods(ctx context.Context, uid string) ([]mergebot.BuildPod, error) {
	type containerStatus struct {
		Name  string `json:"name"`
		State struct {
			Terminated *struct {
				ExitCode int    `json:"exitCode"`
				Message  string `json:"message"`
			} `json:"terminated"`
		} `json:"state"`
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name            string `json:"name"`
				UID             string `json:"uid"`
				OwnerReferences []struct {
					UID        string `json:"uid"`
					Controller bool   `json:"controller"`
				} `json:"ownerReferences"`
			} `json:"metadata"`
			Status struct {
				Phase                 string            `json:"phase"`
				ContainerStatuses     []containerStatus `json:"containerStatuses"`
				InitContainerStatuses []containerStatus `json:"initContainerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	path := "/api/v1/namespaces/" + url.PathEscape(k.namespace) + "/pods?labelSelector=" + url.QueryEscape("batch.kubernetes.io/controller-uid="+uid)
	if err := k.do(ctx, http.MethodGet, path, nil, &list); err != nil {
		return nil, err
	}
	pods := make([]mergebot.BuildPod, 0, len(list.Items))
	for _, item := range list.Items {
		p := mergebot.BuildPod{Name: item.Metadata.Name, UID: item.Metadata.UID, Phase: item.Status.Phase}
		for _, o := range item.Metadata.OwnerReferences {
			if o.Controller {
				p.OwnerUID = o.UID
			}
		}
		for _, c := range append(item.Status.ContainerStatuses, item.Status.InitContainerStatuses...) {
			if c.State.Terminated != nil {
				p.Ended = append(p.Ended, mergebot.BuildContainerEnd{Name: c.Name, ExitCode: c.State.Terminated.ExitCode, Message: c.State.Terminated.Message})
			}
		}
		pods = append(pods, p)
	}
	return pods, nil
}

// Workers reads the workers' copies of the Jobs and their pods, one client per worker.
type Workers map[string]*Kube

func (w Workers) cluster(name string) (*Kube, error) {
	k := w[name]
	if name == "" || k == nil {
		return nil, fmt.Errorf("%w %q", mergebot.ErrBuildWorkerUnavailable, name)
	}
	return k, nil
}

func (w Workers) GetJob(ctx context.Context, cluster, name string) (mergebot.BuildJob, bool, error) {
	k, err := w.cluster(cluster)
	if err != nil {
		return mergebot.BuildJob{}, false, err
	}
	return k.GetJob(ctx, name)
}

func (w Workers) Pods(ctx context.Context, cluster, uid string) ([]mergebot.BuildPod, error) {
	k, err := w.cluster(cluster)
	if err != nil {
		return nil, err
	}
	return k.Pods(ctx, uid)
}

var (
	_ mergebot.BuildManager = (*Kube)(nil)
	_ mergebot.BuildWorker  = Workers(nil)
	_ mergebot.BuildBucket  = Bucket{}
)
