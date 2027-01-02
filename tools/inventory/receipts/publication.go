package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	strictjson "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

//go:embed capture.py
var captureScript []byte

type reviewedRunner struct {
	start, body, image string
	profiles           [2]string
}

var receiptRunner = reviewedRunner{
	start: "d9938dafe4ad32ed4372278644ae1aba74d0232c23e78861487dfc90eab87bbe",
	body:  "c2356e60f469011420afed8995261755866bd3e4d9bbe80ef278ba3550099d9c",
	image: "@sha256:1b08b1b3a486c8410ef06bcb86590ab77f12298406bfe34151c257f8432427f2",
	profiles: [2]string{
		"93e982dc4a804ca69a40ea2f1eb41a7001ee82bd62e7e3432dbd982e300ab821",
		"5fcaa6c58124e2f79e65080cb282f8423114b8e18ac0d442d258ace9226ff1a8",
	},
}

const capturePrefix = "mkdir -p /work/out && set -o pipefail && printf %s "
const captureMiddle = " | base64 -d > /work/runner-temp/receipt-capture.py && python3 -I /work/runner-temp/receipt-capture.py "

var dnsName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
var captureName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
var capturePackage = regexp.MustCompile(`^(?:\./internal/dispatch|\.\./\.\./dispatch/internal)/api/tests(?:/[a-z][a-z0-9_]*)*$`)
var startTags = regexp.MustCompile(`^export RT_SRC_TAGS='[a-zA-Z0-9./=:_+, -]+'$`)
var generation = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
var startObject = regexp.MustCompile(`^in/legion-remote-test/src/start-[a-zA-Z0-9-]+\.sh$`)

type captureRequest struct {
	Name    string `json:"name"`
	Package string `json:"package"`
	Run     string `json:"run"`
}

func decodeRequests(raw []byte) ([]captureRequest, error) {
	var requests []captureRequest
	if err := strictjson.Unmarshal(raw, &requests, strictjson.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	if len(requests) == 0 {
		return nil, errors.New("capture requires at least one Go invocation")
	}
	seen := make(map[string]bool)
	for _, request := range requests {
		if !captureName.MatchString(request.Name) || seen[request.Name] || !capturePackage.MatchString(request.Package) || request.Run == "" {
			return nil, fmt.Errorf("invalid or duplicate capture invocation %q", request.Name)
		}
		if _, err := compileSelector(request.Run); err != nil {
			return nil, fmt.Errorf("invalid capture selector for %s: %w", request.Name, err)
		}
		seen[request.Name] = true
	}
	return requests, nil
}

func captureCommand(revision, tree, encoded string) string {
	return capturePrefix + base64.StdEncoding.EncodeToString(captureScript) + captureMiddle + revision + " " + tree + " " + encoded
}

func encodeCaptureRequests(request []byte) string {
	return base64.StdEncoding.EncodeToString(request)
}

type publicationLookup func(pod, revision, tree string) (string, error)

type podAudit struct {
	LogName string `json:"logName"`
	Payload struct {
		Method  string `json:"methodName"`
		Name    string `json:"resourceName"`
		Service string `json:"serviceName"`
		Actor   struct {
			Principal string `json:"principalEmail"`
		} `json:"authenticationInfo"`
		Status struct {
			Code int `json:"code"`
		} `json:"status"`
		Pod auditPod `json:"response"`
	} `json:"protoPayload"`
}

type auditPod struct {
	Metadata struct {
		Name, Namespace, UID string
		Labels               map[string]string
		Owners               []struct {
			Kind, Name, UID string
			Controller      bool
		} `json:"ownerReferences"`
	}
	Spec   json.RawMessage
	Status struct {
		Phase             string
		ContainerStatuses []struct {
			Name, ImageID string
			RestartCount  int
			State         struct {
				Terminated *struct {
					ExitCode int
					Message  string
				}
			}
		}
	}
}

func sha(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func readPublication(pod, revision, tree string) (string, error) {
	project := os.Getenv("LEGION_RECEIPT_AUDIT_PROJECT")
	cluster := os.Getenv("LEGION_RECEIPT_AUDIT_WORKER")
	namespace := os.Getenv("LEGION_RECEIPT_AUDIT_NAMESPACE")
	if !dnsName.MatchString(pod) || !dnsName.MatchString(project) || !dnsName.MatchString(cluster) || !dnsName.MatchString(namespace) {
		return "", errors.New("expected a managed pod and the operator's audit project, worker and namespace")
	}
	resource := "core/v1/namespaces/" + namespace + "/pods/" + pod
	logName := "projects/" + project + "/logs/cloudaudit.googleapis.com%2Factivity"
	filter := fmt.Sprintf(`logName=%q AND resource.type="k8s_cluster" AND resource.labels.cluster_name=%q AND protoPayload.serviceName="k8s.io" AND protoPayload.resourceName=%q AND (protoPayload.methodName="io.k8s.core.v1.pods.create" OR protoPayload.methodName="io.k8s.core.v1.pods.delete")`, logName, cluster, resource)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var entries []podAudit
	raw, err := exec.CommandContext(ctx, "gcloud", "logging", "read", filter, "--project", project, "--freshness", "400d", "--format=json").Output()
	if err != nil {
		return "", fmt.Errorf("read Kubernetes audit for pod %s: %w", pod, err)
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return "", fmt.Errorf("read Kubernetes audit for pod %s: %w", pod, err)
	}
	return receiptRunner.publicationDigest(entries, logName, namespace, pod, revision, tree, func(uri string) ([]byte, error) {
		return exec.CommandContext(ctx, "gcloud", "storage", "cat", uri).Output()
	})
}

func (runner reviewedRunner) publicationDigest(entries []podAudit, logName, namespace, pod, revision, tree string, readStart func(string) ([]byte, error)) (string, error) {
	var admitted, ended *auditPod
	for _, entry := range entries {
		if entry.LogName != logName || entry.Payload.Service != "k8s.io" {
			return "", errors.New("expected a Kubernetes Admin Activity audit entry")
		}
		if entry.Payload.Status.Code != 0 {
			continue
		}
		p := &entry.Payload.Pod
		if p.Metadata.Name != pod || p.Metadata.Namespace != namespace || p.Metadata.UID == "" {
			return "", errors.New("Kubernetes audit response did not identify the requested pod")
		}
		switch entry.Payload.Method {
		case "io.k8s.core.v1.pods.create":
			if admitted != nil || entry.Payload.Actor.Principal != "system:serviceaccount:kube-system:job-controller" {
				return "", errors.New("expected one pod admission by the authenticated Job controller")
			}
			admitted = p
		case "io.k8s.core.v1.pods.delete":
			if ended != nil || entry.Payload.Actor.Principal != "system:serviceaccount:kube-system:generic-garbage-collector" {
				return "", errors.New("expected one terminal Kubernetes audit response from the Job garbage collector")
			}
			ended = p
		}
	}
	if admitted == nil || ended == nil || admitted.Metadata.UID != ended.Metadata.UID || ended.Status.Phase != "Succeeded" {
		return "", errors.New("no matching successful managed pod admission and termination")
	}
	owners := admitted.Metadata.Owners
	if len(owners) != 1 || !owners[0].Controller || owners[0].Kind != "Job" || owners[0].UID == "" || !strings.HasPrefix(pod, owners[0].Name+"-") ||
		len(ended.Metadata.Owners) != 1 || ended.Metadata.Owners[0] != owners[0] {
		return "", errors.New("pod admission and termination did not identify one owning Job")
	}
	run := admitted.Metadata.Labels["legion-remote-test/run"]
	if run == "" || ended.Metadata.Labels["legion-remote-test/run"] != run {
		return "", errors.New("pod admission and termination did not identify one managed run")
	}
	env, err := runner.captureEnvironment(admitted.Spec)
	if err != nil {
		return "", err
	}
	terminalEnv, err := runner.captureEnvironment(ended.Spec)
	if err != nil {
		return "", fmt.Errorf("terminal pod: %w", err)
	}
	if !maps.Equal(env, terminalEnv) {
		return "", errors.New("terminal pod used a different managed environment")
	}
	if err := runner.checkCapture(env, run, revision, tree, readStart); err != nil {
		return "", err
	}
	for _, status := range ended.Status.ContainerStatuses {
		if status.Name != "test" || status.RestartCount != 0 || status.State.Terminated == nil || !strings.HasSuffix(status.ImageID, runner.image) {
			continue
		}
		terminal := status.State.Terminated
		lines := strings.Split(strings.TrimSuffix(terminal.Message, "\n"), "\n")
		if terminal.ExitCode == 0 && len(lines) == 3 && lines[0] == "LEGION_REMOTE_TEST_EXIT=0" && lines[2] == "LEGION_REMOTE_TEST_DISPATCHED=1" {
			if digest, ok := strings.CutPrefix(lines[1], "LEGION_REMOTE_TEST_MANIFEST_SHA256="); ok && len(digest) == 64 && validRevision(digest) {
				return digest, nil
			}
		}
	}
	return "", errors.New("managed container termination did not publish a capture archive digest")
}

func (runner reviewedRunner) captureEnvironment(raw json.RawMessage) (map[string]string, error) {
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}
	containers, _ := spec["containers"].([]any)
	if len(containers) != 1 {
		return nil, errors.New("managed pod does not have exactly one test container")
	}
	for _, key := range []string{"activeDeadlineSeconds", "nodeName", "nodeSelector", "preemptionPolicy", "priority", "schedulerName", "tolerations"} {
		delete(spec, key)
	}
	sidecars, _ := spec["initContainers"].([]any)
	for _, value := range append(containers, sidecars...) {
		container, ok := value.(map[string]any)
		if !ok {
			return nil, errors.New("invalid managed container profile")
		}
		delete(container, "resources")
	}
	test := containers[0].(map[string]any)
	image, _ := test["image"].(string)
	var command []string
	args, _ := test["command"].([]any)
	for _, arg := range args {
		part, ok := arg.(string)
		if !ok {
			return nil, errors.New("invalid managed container command")
		}
		command = append(command, part)
	}
	if test["name"] != "test" || !strings.HasSuffix(image, runner.image) || sha([]byte(strings.Join(command, "\x00"))) != runner.start {
		return nil, errors.New("pod start command or image is not the reviewed managed runner")
	}
	env := make(map[string]string)
	entries, _ := test["env"].([]any)
	for _, value := range entries {
		entry, ok := value.(map[string]any)
		if !ok {
			return nil, errors.New("invalid managed environment entry")
		}
		name, _ := entry["name"].(string)
		if _, exists := env[name]; exists || name == "" {
			return nil, fmt.Errorf("unnamed or duplicate managed environment entry %q", name)
		}
		env[name], _ = entry["value"].(string)
		switch name {
		case "RT_REF", "RT_RUN", "RT_START", "RT_START_SHA256", "RT_SRC_HISTORY", "RT_SRC_TIPS", "RT_SRC_MAIN", "RT_SRC_DELTA", "RT_STORE_KEY", "RT_CI_SETTINGS_AT":
			delete(entry, "value")
		}
	}
	profile, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	if digest := sha(profile); digest != runner.profiles[0] && digest != runner.profiles[1] {
		return nil, errors.New("pod execution profile differs from the reviewed managed runner")
	}
	return env, nil
}

func (runner reviewedRunner) checkCapture(env map[string]string, run, revision, tree string, readStart func(string) ([]byte, error)) error {
	if env["RT_REF"] != revision || env["RT_RUN"] != run || env["RT_STORE_KEY"] != run {
		return errors.New("managed environment does not identify the requested revision and managed run")
	}
	object, copies, ok := strings.Cut(env["RT_START"], "#")
	if !ok || !startObject.MatchString(object) || object != "in/legion-remote-test/src/start-"+env["RT_RUN"]+".sh" {
		return errors.New("managed start object does not identify the admitted run")
	}
	bucket := env["BUILD_IO_BUCKET"]
	var pinned string
	for _, copy := range strings.Split(copies, ",") {
		name, value, ok := strings.Cut(copy, "=")
		if ok && ((bucket != "" && name == bucket) || (bucket == "" && name == env["RT_BUCKET"])) && dnsName.MatchString(name) && generation.MatchString(value) {
			if pinned != "" {
				return errors.New("duplicate managed start object copy")
			}
			pinned = "gs://" + name + "/" + object + "#" + value
		}
	}
	if pinned == "" {
		return errors.New("no immutable start object for the managed worker")
	}
	start, err := readStart(pinned)
	if err != nil {
		return fmt.Errorf("read admitted managed start object: %w", err)
	}
	if sha(start) != env["RT_START_SHA256"] {
		return errors.New("managed start object does not match the admitted SHA-256")
	}
	command := env["RT_CMD"]
	for bytes.HasPrefix(start, []byte("export RT_")) {
		line, rest, ok := bytes.Cut(start, []byte("\n"))
		if !ok {
			return errors.New("unterminated managed start export")
		}
		if value, ok := strings.CutPrefix(string(line), "export RT_CMD='"); ok && command == "" && strings.HasSuffix(value, "'") {
			command = strings.TrimSuffix(value, "'")
		} else if !startTags.Match(line) {
			return errors.New("unexpected managed start export")
		}
		start = rest
	}
	if sha(start) != runner.body {
		return errors.New("managed start body is not the reviewed runner version")
	}
	encoded, ok := strings.CutPrefix(command, captureCommand(revision, tree, ""))
	if !ok {
		return errors.New("pod did not run the reviewed receipt capture for the expected source and tree")
	}
	request, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || base64.StdEncoding.EncodeToString(request) != encoded {
		return errors.New("invalid managed capture arguments")
	}
	_, err = decodeRequests(request)
	return err
}
