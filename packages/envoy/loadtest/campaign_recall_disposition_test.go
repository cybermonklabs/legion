package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const dispositionTarget = "campaign-a-rc1-evidence"
const dispositionOther = "campaign-b-rc1-evidence"

type dispositionFixture struct {
	t               *testing.T
	root            string
	state           string
	operator        string
	input           string
	att             recallDispositionAttestation
	terminal        recallDispositionTerminal
	claims          map[string]map[string]any
	mu              sync.Mutex
	deletes         int
	conflict        bool
	deleteFailure   bool
	lostResponse    bool
	pendingDeletion bool
	livePod         bool
	liveJob         bool
	podsUnreadable  bool
	jobsUnlisted    bool
	replaceAtDelete bool
	publicationDown bool
	serverURL       string
	published       []byte
	publicVersion   int64
	events          []string
	dispatch        map[string]any
	dispatchFails   map[string]bool
	collector       *dispositionCollector
}

func dispositionHash(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func dispositionWrite(t *testing.T, path string, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return data
}

func dispositionRead[T any](t *testing.T, path string) T {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func newDispositionFixture(t *testing.T) *dispositionFixture {
	t.Helper()
	f := &dispositionFixture{t: t, root: t.TempDir()}
	f.state = filepath.Join(f.root, "campaign")
	f.operator = filepath.Join(f.root, "operator")
	f.input = filepath.Join(f.root, "attestation.json")
	version := &campaignRecallVersion{ContentVersion: strings.Repeat("a", 64), Files: map[string]string{}}
	for _, name := range []string{"meaning-recall-check.md", "meaning-recall-check.sh", "api__meaning_recall_check_test.go", "meaning_recall_contract_test.go.txt"} {
		version.Files[name] = dispositionHash([]byte("public source " + name))
	}
	version.Hash = recallVersionHash(version.Files)
	identity := recallDispositionIdentity{
		Campaign: "campaign-a", Attempt: "campaign-a-rc1", Namespace: "example", Claim: dispositionTarget,
		UID: "original-uid", ResourceVersion: "41", ContentVersion: version.ContentVersion,
		FileVersion: version.Hash, BinarySHA256: strings.Repeat("b", 64),
		HeadCommit: strings.Repeat("c", 40), MainCommit: strings.Repeat("d", 40), SourceFiles: version.Files,
	}
	f.att = recallDispositionAttestation{
		Schema: "recall-disposition-attestation-v1", Identity: identity, RootIssue: "EXAMPLE-1",
		RootLastUse:                 recallDispositionReference{URI: "dispatch://EXAMPLE-1/comment/last-use", ContentSHA256: dispositionHash([]byte("all consumers no longer need campaign-a-rc1"))},
		LastUse:                     "recorded-all-consumers",
		Consumers:                   map[string]bool{"testing": true, "review": true, "diagnosis": true, "comparison": true, "collection_retry": true, "acceptance": true},
		WorkerVerifiedAuthorization: true, WorkerReadRootRecord: true,
		WorkerVerifiedPublicRecords: true, WorkerVerifiedNoFutureMounts: true,
	}
	code := 0
	f.terminal = recallDispositionTerminal{
		Schema: "recall-terminal-v1", Attempt: identity.Attempt, Claim: identity.Claim,
		Job: identity.Attempt + "-recall", Container: "recall", JobUID: "writer-uid", Pod: "writer-pod", PodUID: "writer-pod-uid",
		Condition: "Complete", ExitStatus: &code, StartedAt: "2026-12-20T07:00:00Z", EndedAt: "2026-12-20T07:00:01Z", Logs: "ok",
	}
	jobDir := filepath.Join(f.state, "runs", identity.Attempt)
	job := &campaignJob{
		Name: identity.Attempt, Role: campaignRoleRecall, State: jobSucceeded, Dir: jobDir,
		Args: []string{"recall", "--namespace", identity.Namespace, "--check-claim", identity.Claim,
			"--check-version", identity.ContentVersion, "--check-file-version", identity.FileVersion,
			"--check-binary-sha", identity.BinarySHA256, "--check-commit", identity.HeadCommit,
			"--check-env", "CB_RECALL_HEAD_SHA=" + identity.HeadCommit, "--check-env", "CB_RECALL_MAIN_SHA=" + identity.MainCommit},
	}
	dispositionWrite(t, filepath.Join(f.state, "state.json"), campaignState{
		Schema: campaignSchema, ID: identity.Campaign, Config: campaignConfig{Namespace: identity.Namespace, RecallLauncher: true, RecallRootIssue: "EXAMPLE-1", Issue: "EXAMPLE-3"},
		Jobs: []*campaignJob{job}, RecallVersions: []*campaignRecallVersion{version},
	})
	var files []recallCollectedFile
	for _, name := range []string{"meaning-recall-check.md", "meaning-recall-check.sh", "api__meaning_recall_check_test.go", "meaning_recall_contract_test.go.txt"} {
		files = append(files, recallCollectedFile{Name: "source/" + name, Bytes: int64(len("public source " + name)), SHA256: version.Files[name]})
	}
	files = append(files, recallCollectedFile{Name: "executable/meaning-recall.test", Bytes: 17, SHA256: identity.BinarySHA256})
	for _, name := range []string{"executable/recall-head.txt", "executable/recall-main.txt", "executable/recall-version.txt", "executable/recall-binary.sha256", "outcome/stdout", "outcome/stderr", "outcome/exit", "outcome/started", "outcome/ended", "outcome/free_bytes"} {
		files = append(files, recallCollectedFile{Name: name, Bytes: 5, SHA256: dispositionHash([]byte("synthetic " + name))})
	}
	files = append(files, recallCollectedFile{Name: "output/evidence.jsonl", Bytes: 71, SHA256: strings.Repeat("e", 64)})
	collection := campaignRecallReceipt{
		Claim: identity.Claim, Bytes: 71, Rows: 1, SHA256: strings.Repeat("e", 64), Identity: true,
		ContentVersion: identity.ContentVersion, FileVersion: identity.FileVersion, BinarySHA256: identity.BinarySHA256,
		SourceFiles: version.Files, Files: files, CollectedAt: time.Date(2026, 12, 20, 7, 1, 0, 0, time.UTC),
	}
	f.writeInventory(&collection)
	f.writeOutcome("pass")
	dispositionWrite(t, filepath.Join(jobDir, "recall-evidence.json"), collection)
	identityBytes, _ := json.Marshal(identity)
	f.att.PublicRecords = append(f.att.PublicRecords, recallDispositionPublicRecord{
		Kind: "identities", Name: "identities", SHA256: dispositionHash(identityBytes), Bytes: int64(len(identityBytes)),
		Record: recallDispositionReference{URI: "dispatch://EXAMPLE-2/artifact/identities", Version: 2},
	})
	for _, name := range []string{"meaning-recall-check.md", "meaning-recall-check.sh", "api__meaning_recall_check_test.go", "meaning_recall_contract_test.go.txt"} {
		f.att.PublicRecords = append(f.att.PublicRecords, recallDispositionPublicRecord{
			Kind: "source", Name: name, SHA256: version.Files[name], Bytes: int64(len("public source " + name)),
			Record: recallDispositionReference{URI: "dispatch://EXAMPLE-2/artifact/" + name, Version: 1},
		})
	}
	f.refreshRecords()
	terminalBytes, _ := json.Marshal(f.terminal)
	f.claims = map[string]map[string]any{
		dispositionTarget: {
			"apiVersion": "v1", "kind": "PersistentVolumeClaim",
			"metadata": map[string]any{
				"name": identity.Claim, "namespace": identity.Namespace, "uid": identity.UID, "resourceVersion": identity.ResourceVersion,
				"labels":      map[string]string{"app.kubernetes.io/part-of": "dispatch-loadtest", "dispatch-loadtest/role": "recall-evidence", "dispatch-loadtest/run": identity.Attempt, "dispatch-loadtest/recall-attempt": identity.Attempt},
				"annotations": map[string]string{"dispatch-loadtest/content-version": identity.ContentVersion, "dispatch-loadtest/file-version": identity.FileVersion, "dispatch-loadtest/binary-sha256": identity.BinarySHA256, "dispatch-loadtest/head-commit": identity.HeadCommit, "dispatch-loadtest/main-commit": identity.MainCommit, "dispatch-loadtest/recall-terminal": string(terminalBytes)},
			},
		},
		dispositionOther: {
			"apiVersion": "v1", "kind": "PersistentVolumeClaim",
			"metadata": map[string]any{"name": dispositionOther, "namespace": "example", "uid": "other-uid", "resourceVersion": "77"},
		},
	}
	f.dispatch = map[string]any{
		"/api/v1/issues/EXAMPLE-3":  dispositionIssue("EXAMPLE-3", "EXAMPLE-2", "EXAMPLE"),
		"/api/v1/issues/EXAMPLE-2":  dispositionIssue("EXAMPLE-2", "EXAMPLE-1", "EXAMPLE"),
		"/api/v1/issues/EXAMPLE-1":  dispositionIssue("EXAMPLE-1", "OTHER-1", "EXAMPLE", "legion"),
		"/api/v1/issues/OTHER-1":    dispositionIssue("OTHER-1", "", "OTHER", "legion"),
		"/api/v1/comments/last-use": dispositionComment("last-use", "EXAMPLE-1", nil),
	}
	f.dispatchFails = map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.serverURL = srv.URL
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(f.root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, process := range map[string]string{"kubectl": "TestRecallDispositionKubectlProcess", "dispatch": "TestRecallDispositionDispatchProcess"} {
		// In a shard the copy would leave out the one test it is started for.
		script := "#!/bin/sh\nunset TEST_TOTAL_SHARDS TEST_SHARD_INDEX\nexec \"$RECALL_DISPOSITION_TEST_BINARY\" -test.run='^" + process + "$' -- \"$@\"\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("RECALL_DISPOSITION_TEST_BINARY", executable)
	t.Setenv("RECALL_DISPOSITION_TEST_SERVER", srv.URL)
	return f
}

func dispositionIssue(key, parent, project string, labels ...string) map[string]any {
	issue := map[string]any{"key": key, "parent": nil, "labels": append([]string{}, labels...), "project": project}
	if parent != "" {
		issue["parent"] = parent
	}
	return issue
}

func dispositionComment(id, issue string, deletedAt any) map[string]any {
	reply := map[string]any{"id": "reply-1", "issue_key": issue, "body": "noted", "reply_to": id, "deleted_at": nil}
	return map[string]any{"comment": map[string]any{"id": id, "issue_key": issue, "body": "all consumers no longer need campaign-a-rc1", "deleted_at": deletedAt}, "replies": []any{reply}}
}

func dispositionAsk(id, issue, state string, answered bool, resolution string) map[string]any {
	ask := map[string]any{"id": id, "issue_key": issue, "question": "Last use of campaign-a-rc1?", "state": state, "options": []map[string]string{{"label": "Done"}}, "answer": nil}
	answers := []any{}
	if answered {
		answer := map[string]any{"id": "answer-1", "user": "a-person", "selected": []string{"Done"}, "text": nil, "at": "2026-12-27T00:00:00Z"}
		ask["answer"] = answer
		answers = append(answers, answer)
	}
	if resolution != "" {
		ask["resolution"] = map[string]any{"kind": resolution, "reason": "no longer needed", "actor": map[string]string{"kind": "session", "id": "example"}, "at": "2026-12-27T01:00:00Z"}
	}
	return map[string]any{
		"ask":                 ask,
		"answers":             answers,
		"replies":             []any{},
		"edits":               []any{},
		"followers":           []any{},
		"claimant":            "",
		"route":               nil,
		"route_holder":        nil,
		"route_status":        nil,
		"route_status_reason": nil,
	}
}

func (f *dispositionFixture) askLastUse(answer map[string]any) {
	f.att.RootLastUse.URI = "dispatch://EXAMPLE-1/ask/last-use"
	f.dispatch["/api/v1/asks/last-use"] = answer
}

func (f *dispositionFixture) writeOutcome(outcome string) {
	f.t.Helper()
	i := f.att.Identity
	dispositionWrite(f.t, filepath.Join(f.state, "runs", i.Attempt, "recall.json"), map[string]any{
		"claim": i.Claim, "content_version": i.ContentVersion, "file_version": i.FileVersion,
		"binary_sha256": i.BinarySHA256, "terminal": f.terminal, "outcome": outcome, "collection_pending": false,
	})
}

func (f *dispositionFixture) writeInventory(collection *campaignRecallReceipt) {
	f.t.Helper()
	present := map[string]bool{}
	for _, file := range collection.Files {
		present[file.Name] = true
	}
	f.att.ArtifactInventory = map[string]string{}
	var inventory strings.Builder
	for _, name := range []string{
		"source/meaning-recall-check.md", "source/meaning-recall-check.sh", "source/api__meaning_recall_check_test.go", "source/meaning_recall_contract_test.go.txt",
		"executable/meaning-recall.test", "executable/recall-head.txt", "executable/recall-main.txt", "executable/recall-version.txt", "executable/recall-binary.sha256",
		"outcome/stdout", "outcome/stderr", "outcome/exit", "outcome/started", "outcome/ended", "outcome/ready.log", "outcome/signal", "outcome/free_bytes", "output/evidence.jsonl", "outcome/monitor.json",
	} {
		status := "absent"
		if present[name] {
			status = "present"
		}
		f.att.ArtifactInventory[name] = status
		fmt.Fprintf(&inventory, "%s %s\n", status, name)
	}
	data := []byte(inventory.String())
	path := filepath.Join(f.state, "recall-private", f.att.Identity.Attempt, "outcome", "artifacts")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		f.t.Fatal(err)
	}
	entry := recallCollectedFile{Name: "outcome/artifacts", Bytes: int64(len(data)), SHA256: dispositionHash(data)}
	for index := range collection.Files {
		if collection.Files[index].Name == entry.Name {
			collection.Files[index] = entry
			return
		}
	}
	collection.Files = append(collection.Files, entry)
}

func (f *dispositionFixture) refreshRecords() {
	f.t.Helper()
	dir := filepath.Join(f.state, "runs", f.att.Identity.Attempt)
	collection := dispositionRead[campaignRecallReceipt](f.t, filepath.Join(dir, "recall-evidence.json"))
	digests, _ := json.Marshal(struct {
		Files     []recallCollectedFile `json:"files"`
		Artifacts map[string]string     `json:"artifacts"`
	}{collection.Files, f.att.ArtifactInventory})
	for _, kind := range []string{"outcome", "collection", "digests"} {
		data := digests
		if kind != "digests" {
			file := "recall.json"
			if kind == "collection" {
				file = "recall-evidence.json"
			}
			var err error
			data, err = os.ReadFile(filepath.Join(dir, file))
			if err != nil {
				f.t.Fatal(err)
			}
		}
		record := recallDispositionPublicRecord{Kind: kind, Name: kind, SHA256: dispositionHash(data), Bytes: int64(len(data)), Record: recallDispositionReference{URI: "dispatch://EXAMPLE-2/artifact/" + kind, Version: 2}}
		found := false
		for index := range f.att.PublicRecords {
			if f.att.PublicRecords[index].Kind == kind {
				f.att.PublicRecords[index] = record
				found = true
			}
		}
		if !found {
			f.att.PublicRecords = append(f.att.PublicRecords, record)
		}
	}
}

func TestRecallDispositionKubectlProcess(t *testing.T) {
	server := os.Getenv("RECALL_DISPOSITION_TEST_SERVER")
	if server == "" {
		return
	}
	var args []string
	for i, arg := range os.Args {
		if arg == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	body, err := io.ReadAll(os.Stdin)
	if err != nil {
		os.Exit(91)
	}
	data, _ := json.Marshal(struct {
		Args []string `json:"args"`
		Body []byte   `json:"body"`
	}{args, body})
	resp, err := http.Post(server, "application/json", bytes.NewReader(data))
	if err != nil {
		os.Exit(92)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		os.Exit(1)
	}
	if _, err := io.Copy(os.Stdout, resp.Body); err != nil {
		os.Exit(93)
	}
	os.Exit(0)
}

func TestRecallDispositionDispatchProcess(t *testing.T) {
	server := os.Getenv("RECALL_DISPOSITION_TEST_SERVER")
	if server == "" {
		return
	}
	var args []string
	for i, arg := range os.Args {
		if arg == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	if len(args) != 3 || args[0] != "api" || args[1] != "--path" {
		os.Exit(94)
	}
	data, _ := json.Marshal(map[string]string{"path": args[2]})
	resp, err := http.Post(server+"/dispatch", "application/json", bytes.NewReader(data))
	if err != nil {
		os.Exit(92)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(os.Stdout, resp.Body); err != nil {
		os.Exit(93)
	}
	if resp.StatusCode != http.StatusOK {
		os.Exit(1)
	}
	os.Exit(0)
}

func (f *dispositionFixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/dispatch" {
		var request struct {
			Path string `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		answer, ok := f.dispatch[request.Path]
		if !ok {
			http.Error(w, "NOT_FOUND: not found", http.StatusNotFound)
			return
		}
		if f.dispatchFails[request.Path] {
			w.WriteHeader(http.StatusInternalServerError)
		}
		if text, raw := answer.(string); raw {
			_, _ = io.WriteString(w, text)
		} else {
			_ = json.NewEncoder(w).Encode(answer)
		}
		return
	}
	if r.URL.Path == "/receipt" {
		if claim := f.claims[dispositionTarget]; claim != nil && claim["metadata"].(map[string]any)["uid"] == "original-uid" {
			http.Error(w, "receipt publication preceded confirmed deletion", http.StatusConflict)
			return
		}
		if f.publicationDown {
			http.Error(w, "synthetic Dispatch outage", http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodPost {
			data, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "read failed", 400)
				return
			}
			f.published = data
			f.publicVersion++
			f.events = append(f.events, "publish-receipt")
		}
		w.Header().Set("X-Artifact-Version", fmt.Sprint(f.publicVersion))
		_, _ = w.Write(f.published)
		return
	}
	var request struct {
		Args []string `json:"args"`
		Body []byte   `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	args := request.Args
	if len(args) < 3 || args[0] != "-n" || args[1] != "example" {
		http.Error(w, "wrong namespace", 400)
		return
	}
	args = args[2:]
	if f.collector != nil && f.collector.serve(w, args) {
		return
	}
	switch {
	case len(args) == 6 && args[0] == "get" && args[1] == "pvc" && reflect.DeepEqual(args[3:], []string{"--ignore-not-found", "-o", "json"}):
		f.events = append(f.events, "read-claim:"+args[2])
		if claim := f.claims[args[2]]; claim != nil {
			_ = json.NewEncoder(w).Encode(claim)
		}
	case reflect.DeepEqual(args, []string{"get", "pods", "-o", "json"}), reflect.DeepEqual(args, []string{"get", "jobs", "-o", "json"}):
		if args[1] == "pods" && f.podsUnreadable {
			http.Error(w, "synthetic list failure", http.StatusInternalServerError)
			return
		}
		if args[1] == "jobs" && f.jobsUnlisted {
			_, _ = io.WriteString(w, `{"items":null}`)
			return
		}
		items := []any{}
		if args[1] == "pods" && (f.livePod || (f.collector != nil && f.collector.running)) {
			items = append(items, map[string]any{"metadata": map[string]string{"name": "collector"}, "spec": map[string]any{"volumes": []any{map[string]any{"persistentVolumeClaim": map[string]string{"claimName": dispositionTarget}}}}, "status": map[string]string{"phase": "Running"}})
		}
		if args[1] == "jobs" && f.liveJob {
			items = append(items, map[string]any{"metadata": map[string]string{"name": "writer"}, "spec": map[string]any{"template": map[string]any{"spec": map[string]any{"volumes": []any{map[string]any{"persistentVolumeClaim": map[string]string{"claimName": dispositionTarget}}}}}}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	case len(args) == 5 && args[0] == "delete" && args[1] == "--raw" && strings.HasPrefix(args[2], "/api/v1/namespaces/example/persistentvolumeclaims/") && args[3] == "-f" && args[4] == "-":
		f.deletes++
		name := strings.TrimPrefix(args[2], "/api/v1/namespaces/example/persistentvolumeclaims/")
		claim := f.claims[name]
		var options struct {
			APIVersion    string `json:"apiVersion"`
			Kind          string `json:"kind"`
			Preconditions struct {
				UID             string `json:"uid"`
				ResourceVersion string `json:"resourceVersion"`
			} `json:"preconditions"`
		}
		if err := json.Unmarshal(request.Body, &options); err != nil || options.APIVersion != "v1" || options.Kind != "DeleteOptions" {
			http.Error(w, "invalid DeleteOptions", 400)
			return
		}
		if f.deleteFailure {
			http.Error(w, "synthetic delete failure", 500)
			return
		}
		if f.conflict && claim != nil {
			claim["metadata"].(map[string]any)["resourceVersion"] = "42"
		}
		if f.replaceAtDelete && claim != nil {
			claim = map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": map[string]any{"name": name, "namespace": "example", "uid": "replacement-uid", "resourceVersion": claim["metadata"].(map[string]any)["resourceVersion"]}}
			f.claims[name] = claim
		}
		if claim == nil || (options.Preconditions.UID != "" && claim["metadata"].(map[string]any)["uid"] != options.Preconditions.UID) || (options.Preconditions.ResourceVersion != "" && claim["metadata"].(map[string]any)["resourceVersion"] != options.Preconditions.ResourceVersion) {
			http.Error(w, "precondition conflict", 409)
			return
		}
		f.events = append(f.events, "delete:"+name)
		if !f.pendingDeletion {
			delete(f.claims, name)
		}
		if f.lostResponse {
			http.Error(w, "response lost after deletion", 500)
			return
		}
		_, _ = io.WriteString(w, `{"kind":"Status","status":"Success"}`)
	default:
		http.Error(w, fmt.Sprintf("unexpected transport request %v", args), 400)
	}
}

func (f *dispositionFixture) run(extra ...string) (int, string) {
	f.t.Helper()
	dispositionWrite(f.t, f.input, f.att)
	var out, stderr bytes.Buffer
	args := append([]string{"recall-dispose", "-state", f.state, "-attestation", f.input, "-operator-state", f.operator}, extra...)
	code, _ := runLoadgen(args, &out, &stderr)
	return code, out.String() + stderr.String()
}

func (f *dispositionFixture) assertPreserved(t *testing.T) {
	t.Helper()
	if f.claims[dispositionTarget] == nil || f.claims[dispositionOther] == nil || f.deletes != 0 {
		t.Fatalf("premature disposition: claims=%v deletes=%d", f.claims, f.deletes)
	}
	if _, err := os.Stat(filepath.Join(f.operator, "receipt.json")); !os.IsNotExist(err) {
		t.Fatalf("receipt before deletion: %v", err)
	}
}

func (f *dispositionFixture) publishReceipt() (string, error) {
	data, err := os.ReadFile(filepath.Join(f.operator, "receipt.json"))
	if err != nil {
		return "", err
	}
	response, err := http.Post(f.serverURL+"/receipt", "application/json", bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", errors.New("synthetic Dispatch publication failed")
	}
	readback, err := http.Get(f.serverURL + "/receipt")
	if err != nil {
		return "", err
	}
	defer readback.Body.Close()
	stored, err := io.ReadAll(readback.Body)
	if err != nil || readback.StatusCode != http.StatusOK || !bytes.Equal(stored, data) {
		return "", errors.New("synthetic Dispatch read-back differs")
	}
	version, err := strconv.ParseInt(readback.Header.Get("X-Artifact-Version"), 10, 64)
	if err != nil {
		return "", err
	}
	publication := filepath.Join(f.root, "publication.json")
	dispositionWrite(f.t, publication, recallDispositionPublication{
		Schema: "recall-disposition-publication-v1", ReceiptSHA256: dispositionHash(stored),
		Record: recallDispositionReference{URI: "dispatch://EXAMPLE-2/artifact/deletion-receipt", Version: version}, WorkerVerifiedRecord: true,
	})
	return publication, nil
}

func TestRecallDispositionRefusesUnfinishedConsumerUses(t *testing.T) {
	for _, consumer := range []string{"testing", "review", "diagnosis", "comparison", "collection_retry", "acceptance"} {
		t.Run(consumer, func(t *testing.T) {
			f := newDispositionFixture(t)
			f.att.Consumers[consumer] = false
			if code, text := f.run(); code == 0 {
				t.Fatalf("producer acceptance deleted evidence still needed for %s: %s", consumer, text)
			}
			f.assertPreserved(t)
		})
	}
	for _, status := range []string{"", "unresolved", "producer-accepted"} {
		t.Run("status-"+status, func(t *testing.T) {
			f := newDispositionFixture(t)
			f.att.LastUse = status
			if code, text := f.run(); code == 0 {
				t.Fatalf("unrecorded last use accepted: %s", text)
			}
			f.assertPreserved(t)
		})
	}
	t.Run("stopped-before-last-use", func(t *testing.T) {
		f := newDispositionFixture(t)
		f.att.StoppedBeforeLastUse = true
		if code, text := f.run(); code == 0 {
			t.Fatalf("stopped work accepted: %s", text)
		}
		f.assertPreserved(t)
	})
}

func TestRecallDispositionRequiresDurablePublicInventory(t *testing.T) {
	for _, kind := range []string{"source", "identities", "outcome", "collection", "digests"} {
		t.Run(kind, func(t *testing.T) {
			f := newDispositionFixture(t)
			for i, record := range f.att.PublicRecords {
				if record.Kind == kind {
					f.att.PublicRecords = append(f.att.PublicRecords[:i], f.att.PublicRecords[i+1:]...)
					break
				}
			}
			if code, text := f.run(); code == 0 {
				t.Fatalf("missing durable %s record allowed deletion: %s", kind, text)
			}
			f.assertPreserved(t)
		})
	}
	for _, field := range []string{"root-digest", "root-issue", "invented-root-version", "public-version", "public-digest", "authorization", "read-root", "read-public", "future-mounts"} {
		t.Run(field, func(t *testing.T) {
			f := newDispositionFixture(t)
			switch field {
			case "root-digest":
				f.att.RootLastUse.ContentSHA256 = ""
			case "root-issue":
				f.att.RootIssue = "EXAMPLE-9"
			case "invented-root-version":
				f.att.RootLastUse.Version = 1
			case "public-version":
				f.att.PublicRecords[0].Record.Version = 0
			case "public-digest":
				f.att.PublicRecords[0].SHA256 = strings.Repeat("0", 64)
			case "authorization":
				f.att.WorkerVerifiedAuthorization = false
			case "read-root":
				f.att.WorkerReadRootRecord = false
			case "read-public":
				f.att.WorkerVerifiedPublicRecords = false
			case "future-mounts":
				f.att.WorkerVerifiedNoFutureMounts = false
			}
			if code, text := f.run(); code == 0 {
				t.Fatalf("missing required verification %s allowed deletion: %s", field, text)
			}
			f.assertPreserved(t)
		})
	}
}

func TestRecallDispositionFencesAttemptAndClaimRevision(t *testing.T) {
	for _, fault := range []string{"attempt", "uid", "resource-version", "annotation", "terminal", "live-pod", "live-job", "other-target", "owners"} {
		t.Run(fault, func(t *testing.T) {
			f := newDispositionFixture(t)
			metadata := f.claims[dispositionTarget]["metadata"].(map[string]any)
			switch fault {
			case "attempt":
				f.att.Identity.Attempt = "another-attempt"
			case "uid":
				f.att.Identity.UID = "wrong-uid"
			case "resource-version":
				f.att.Identity.ResourceVersion = "40"
			case "annotation":
				metadata["annotations"].(map[string]string)["dispatch-loadtest/binary-sha256"] = strings.Repeat("0", 64)
			case "terminal":
				metadata["annotations"].(map[string]string)["dispatch-loadtest/recall-terminal"] = `{"schema":"recall-terminal-v1","attempt":"another-attempt"}`
			case "owners":
				metadata["ownerReferences"] = []any{map[string]string{"uid": "writer-owner"}}
			case "live-pod":
				f.livePod = true
			case "live-job":
				f.liveJob = true
			case "other-target":
				f.att.Identity.Claim = dispositionOther
				f.att.Identity.UID = "other-uid"
				f.att.Identity.ResourceVersion = "77"
				identity, _ := json.Marshal(f.att.Identity)
				f.att.PublicRecords[0].SHA256 = dispositionHash(identity)
				f.att.PublicRecords[0].Bytes = int64(len(identity))
			}
			if fault == "uid" || fault == "resource-version" {
				identity, _ := json.Marshal(f.att.Identity)
				f.att.PublicRecords[0].SHA256 = dispositionHash(identity)
				f.att.PublicRecords[0].Bytes = int64(len(identity))
			}
			if code, text := f.run(); code == 0 {
				t.Fatalf("%s allowed deletion: %s", fault, text)
			}
			f.assertPreserved(t)
		})
	}
	t.Run("changed-after-read", func(t *testing.T) {
		f := newDispositionFixture(t)
		f.conflict = true
		if code, text := f.run(); code == 0 {
			t.Fatalf("changed resourceVersion was deleted: %s", text)
		}
		if f.claims[dispositionTarget] == nil || f.claims[dispositionOther] == nil || f.deletes != 1 {
			t.Fatalf("conditional delete did not preserve changed claim: claims=%v deletes=%d", f.claims, f.deletes)
		}
		if _, err := os.Stat(filepath.Join(f.operator, "receipt.json")); !os.IsNotExist(err) {
			t.Fatalf("receipt after rejected deletion: %v", err)
		}
	})
	t.Run("replaced-after-read", func(t *testing.T) {
		f := newDispositionFixture(t)
		f.replaceAtDelete = true
		if code, text := f.run(); code == 0 {
			t.Fatalf("UID replacement was deleted: %s", text)
		}
		if f.claims[dispositionTarget] == nil || f.claims[dispositionTarget]["metadata"].(map[string]any)["uid"] != "replacement-uid" || f.claims[dispositionOther] == nil {
			t.Fatalf("conditional UID fence lost a replacement: %v", f.claims)
		}
		if _, err := os.Stat(filepath.Join(f.operator, "receipt.json")); !os.IsNotExist(err) {
			t.Fatalf("receipt before confirmed deletion: %v", err)
		}
	})
}

func TestRecallDispositionDeletesOnlyAuthorizedVolumeAndRequiresPublication(t *testing.T) {
	f := newDispositionFixture(t)
	if code, text := f.run(); code != 5 || !strings.Contains(text, "publication") {
		t.Fatalf("unpublished receipt must remain pending: code=%d %s", code, text)
	}
	if f.claims[dispositionTarget] != nil || f.claims[dispositionOther] == nil || f.deletes != 1 {
		t.Fatalf("wrong deletion: claims=%v deletes=%d", f.claims, f.deletes)
	}
	data, err := os.ReadFile(filepath.Join(f.operator, "receipt.json"))
	if err != nil {
		t.Fatal(err)
	}
	var receipt recallDispositionReceipt
	if err := json.Unmarshal(data, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Identity.UID != "original-uid" || receipt.Identity.Attempt != "campaign-a-rc1" || receipt.RootIssue != "EXAMPLE-1" || receipt.RootLastUse.ContentSHA256 != f.att.RootLastUse.ContentSHA256 || receipt.ConfirmedAt.IsZero() || receipt.VerificationBoundary == "" {
		t.Fatalf("incomplete deletion receipt: %+v", receipt)
	}
	publication, err := f.publishReceipt()
	if err != nil {
		t.Fatal(err)
	}
	if code, text := f.run("-publication", publication); code != 0 {
		t.Fatalf("verified publication did not finish: %d %s", code, text)
	}
	if !reflect.DeepEqual(f.events, []string{
		"read-claim:" + dispositionTarget,
		"read-claim:" + dispositionTarget,
		"delete:" + dispositionTarget,
		"read-claim:" + dispositionTarget,
		"publish-receipt",
	}) {
		t.Fatalf("receipt did not follow exact original deletion and confirmation: %v", f.events)
	}
	if f.deletes != 1 {
		t.Fatalf("publication repeated deletion %d times", f.deletes)
	}
	events := len(f.events)
	if code, text := f.run("-publication", publication); code != 0 || f.deletes != 1 || len(f.events) != events {
		t.Fatalf("a resume after publication did not answer from its journal alone: %d %s deletes=%d events=%v", code, text, f.deletes, f.events)
	}
}

func TestRecallDispositionIncludesFailedAndEarlyAbsentAttempts(t *testing.T) {
	for _, early := range []bool{false, true} {
		t.Run(fmt.Sprint(early), func(t *testing.T) {
			f := newDispositionFixture(t)
			f.terminal.Condition = "Failed"
			exit := 4
			f.terminal.ExitStatus = &exit
			if early {
				f.terminal.Condition = "Lost"
				f.terminal.ExitStatus = nil
				f.terminal.StartedAt, f.terminal.EndedAt, f.terminal.PodUID, f.terminal.Pod = "", "", "", ""
				collectionPath := filepath.Join(f.state, "runs", f.att.Identity.Attempt, "recall-evidence.json")
				collection := dispositionRead[campaignRecallReceipt](t, collectionPath)
				collection.Files, collection.Absent, collection.Bytes, collection.Rows, collection.SHA256 = nil, true, 0, 0, ""
				if err := os.Remove(filepath.Join(f.state, "recall-private", f.att.Identity.Attempt, "outcome", "artifacts")); err != nil {
					t.Fatal(err)
				}
				f.att.ArtifactInventory = map[string]string{}
				for _, name := range []string{
					"source/meaning-recall-check.md", "source/meaning-recall-check.sh", "source/api__meaning_recall_check_test.go", "source/meaning_recall_contract_test.go.txt",
					"executable/meaning-recall.test", "executable/recall-head.txt", "executable/recall-main.txt", "executable/recall-version.txt", "executable/recall-binary.sha256",
					"outcome/stdout", "outcome/stderr", "outcome/exit", "outcome/started", "outcome/ended", "outcome/ready.log", "outcome/signal", "outcome/free_bytes", "output/evidence.jsonl", "outcome/monitor.json",
				} {
					f.att.ArtifactInventory[name] = "absent"
				}
				dispositionWrite(t, collectionPath, collection)
			}
			terminal, _ := json.Marshal(f.terminal)
			f.claims[dispositionTarget]["metadata"].(map[string]any)["annotations"].(map[string]string)["dispatch-loadtest/recall-terminal"] = string(terminal)
			f.writeOutcome("not_ready")
			f.refreshRecords()
			if code, text := f.run(); code != 5 || !strings.Contains(text, "publication") || f.claims[dispositionTarget] != nil {
				t.Fatalf("failed attempt was not eligible after complete last use: %d %s claims=%v", code, text, f.claims)
			}
		})
	}
}

func TestRecallDispositionRejectsIncompleteRetainedArtifactInventory(t *testing.T) {
	for _, fault := range []string{"missing-source", "missing-executable", "missing-outcome", "uncollected-inventory", "inventory-digest", "false-absence"} {
		t.Run(fault, func(t *testing.T) {
			f := newDispositionFixture(t)
			path := filepath.Join(f.state, "runs", f.att.Identity.Attempt, "recall-evidence.json")
			collection := dispositionRead[campaignRecallReceipt](t, path)
			name := "source/meaning-recall-check.sh"
			switch fault {
			case "missing-executable":
				name = "executable/meaning-recall.test"
			case "missing-outcome":
				name = "outcome/stdout"
			case "uncollected-inventory":
				name = "outcome/artifacts"
			case "inventory-digest":
				if err := os.WriteFile(filepath.Join(f.state, "recall-private", f.att.Identity.Attempt, "outcome", "artifacts"), []byte("absent source/meaning-recall-check.sh\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "false-absence":
				f.att.ArtifactInventory[name] = "absent"
			}
			if fault != "inventory-digest" && fault != "false-absence" {
				for index, file := range collection.Files {
					if file.Name == name {
						collection.Files = append(collection.Files[:index], collection.Files[index+1:]...)
						break
					}
				}
				if fault != "uncollected-inventory" {
					f.writeInventory(&collection)
				}
				dispositionWrite(t, path, collection)
			}
			f.refreshRecords()
			if code, text := f.run(); code == 0 {
				t.Fatalf("incomplete retained artifact %s accepted: %s", fault, text)
			}
			f.assertPreserved(t)
		})
	}
}

func TestRecallDispositionResumesWithoutDeletingReplacement(t *testing.T) {
	for _, fault := range []string{"delete-error", "delete-response-lost", "delete-pending", "receipt-write-failed"} {
		t.Run(fault, func(t *testing.T) {
			f := newDispositionFixture(t)
			switch fault {
			case "delete-error":
				f.deleteFailure = true
			case "delete-response-lost":
				f.lostResponse = true
			case "delete-pending":
				f.pendingDeletion = true
			case "receipt-write-failed":
				if err := os.MkdirAll(filepath.Join(f.operator, "receipt.json"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if code, text := f.run(); code == 0 {
				t.Fatalf("incomplete disposition reported success: %s", text)
			}
			if fault == "delete-error" {
				if f.claims[dispositionTarget] == nil {
					t.Fatal("failed deletion removed original")
				}
				f.deleteFailure = false
				if code, text := f.run(); code != 5 || !strings.Contains(text, "publication") || f.claims[dispositionTarget] != nil {
					t.Fatalf("delete retry failed: %d %s", code, text)
				}
			}
			if fault == "delete-pending" {
				before := f.deletes
				if code, text := f.run(); code == 0 || !strings.Contains(text, "pending") || f.deletes != before {
					t.Fatalf("accepted pending deletion was repeated: %d %s deletes=%d", code, text, f.deletes)
				}
			}
			if fault == "receipt-write-failed" {
				if err := os.Remove(filepath.Join(f.operator, "receipt.json")); err != nil {
					t.Fatal(err)
				}
			}
			f.mu.Lock()
			f.claims[dispositionTarget] = map[string]any{"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": map[string]any{"name": dispositionTarget, "namespace": "example", "uid": "replacement-uid", "resourceVersion": "99"}}
			before := f.deletes
			f.mu.Unlock()
			if code, text := f.run(); code != 5 || !strings.Contains(text, "publication") {
				t.Fatalf("replacement-safe recovery did not leave publication pending: %d %s", code, text)
			}
			if f.deletes != before || f.claims[dispositionTarget]["metadata"].(map[string]any)["uid"] != "replacement-uid" || f.claims[dispositionOther] == nil {
				t.Fatalf("recovery deleted another UID: deletes %d -> %d claims=%v", before, f.deletes, f.claims)
			}
			if _, err := os.Stat(filepath.Join(f.operator, "receipt.json")); err != nil {
				t.Fatalf("recoverable receipt missing: %v", err)
			}
		})
	}
}

func TestRecallDispositionRejectsPrivateInputAndMismatchedPublication(t *testing.T) {
	t.Run("private-row", func(t *testing.T) {
		f := newDispositionFixture(t)
		data, _ := json.Marshal(f.att)
		data = append(data[:len(data)-1], []byte(`,"private_rows":["PRIVATE_ROW_CANARY"]}`)...)
		if err := os.WriteFile(f.input, data, 0o600); err != nil {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		code, _ := runLoadgen([]string{"recall-dispose", "-state", f.state, "-attestation", f.input, "-operator-state", f.operator}, &out, &stderr)
		if code == 0 || strings.Contains(out.String()+stderr.String(), "PRIVATE_ROW_CANARY") {
			t.Fatalf("private input accepted or disclosed: %d %s %s", code, &out, &stderr)
		}
		f.assertPreserved(t)
	})
	t.Run("wrong-published-receipt", func(t *testing.T) {
		f := newDispositionFixture(t)
		_, _ = f.run()
		path := filepath.Join(f.root, "publication.json")
		dispositionWrite(t, path, recallDispositionPublication{Schema: "recall-disposition-publication-v1", ReceiptSHA256: strings.Repeat("0", 64), Record: recallDispositionReference{URI: "dispatch://EXAMPLE-2/artifact/deletion-receipt", Version: 1}, WorkerVerifiedRecord: true})
		if code, text := f.run("-publication", path); code == 0 {
			t.Fatalf("wrong durable receipt accepted: %s", text)
		}
		if f.deletes != 1 || f.claims[dispositionOther] == nil {
			t.Fatalf("bad publication repeated deletion: %d claims=%v", f.deletes, f.claims)
		}
	})
}

func TestRecallDispositionPublicationFailureResumesWithoutDeletion(t *testing.T) {
	f := newDispositionFixture(t)
	if code, text := f.run(); code != 5 {
		t.Fatalf("deletion did not reach pending publication: %d %s", code, text)
	}
	f.publicationDown = true
	if _, err := f.publishReceipt(); err == nil {
		t.Fatal("synthetic Dispatch outage reported publication")
	}
	f.claims[dispositionTarget] = map[string]any{
		"apiVersion": "v1", "kind": "PersistentVolumeClaim",
		"metadata": map[string]any{"name": dispositionTarget, "namespace": "example", "uid": "replacement-uid", "resourceVersion": "99"},
	}
	if code, text := f.run(); code != 5 || f.deletes != 1 || f.claims[dispositionTarget] == nil || f.claims[dispositionOther] == nil {
		t.Fatalf("publication failure lost evidence of deletion or deleted a replacement: %d %s claims=%v deletes=%d", code, text, f.claims, f.deletes)
	}
	f.publicationDown = false
	publication, err := f.publishReceipt()
	if err != nil {
		t.Fatal(err)
	}
	if code, text := f.run("-publication", publication); code != 0 || f.deletes != 1 || f.claims[dispositionOther] == nil || f.claims[dispositionTarget]["metadata"].(map[string]any)["uid"] != "replacement-uid" {
		t.Fatalf("publication resume repeated deletion: %d %s deletes=%d", code, text, f.deletes)
	}
}

func TestRecallDispositionTransportCanDeleteTheOtherNamedClaim(t *testing.T) {
	f := newDispositionFixture(t)
	other := f.att.Identity
	other.Claim, other.UID, other.ResourceVersion = dispositionOther, "other-uid", "77"
	if err := deleteRecallDispositionClaim(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if f.claims[dispositionOther] != nil || f.claims[dispositionTarget] == nil {
		t.Fatalf("transport fixture did not apply its actual selected target: %v", f.claims)
	}
}

func (f *dispositionFixture) updateState(change func(*campaignState)) {
	f.t.Helper()
	path := filepath.Join(f.state, "state.json")
	st := dispositionRead[campaignState](f.t, path)
	change(&st)
	dispositionWrite(f.t, path, st)
}

func (f *dispositionFixture) refreshIdentity() {
	f.t.Helper()
	identity, _ := json.Marshal(f.att.Identity)
	for index := range f.att.PublicRecords {
		if f.att.PublicRecords[index].Kind == "identities" {
			f.att.PublicRecords[index].SHA256 = dispositionHash(identity)
			f.att.PublicRecords[index].Bytes = int64(len(identity))
		}
	}
}

func (f *dispositionFixture) sourceRecord() *recallDispositionPublicRecord {
	f.t.Helper()
	for index := range f.att.PublicRecords {
		if f.att.PublicRecords[index].Kind == "source" {
			return &f.att.PublicRecords[index]
		}
	}
	f.t.Fatal("fixture has no public source record")
	return nil
}

func (f *dispositionFixture) relabel(key, value string) {
	f.claims[dispositionTarget]["metadata"].(map[string]any)["labels"].(map[string]string)[key] = value
}

func TestRecallDispositionRefusesWhereOneRuleAloneFails(t *testing.T) {
	cases := map[string]func(f *dispositionFixture){
		"schema":         func(f *dispositionFixture) { f.att.Schema = "recall-disposition-attestation-v2" },
		"extra-consumer": func(f *dispositionFixture) { f.att.Consumers["publication"] = true },
		"public-uri":     func(f *dispositionFixture) { f.att.PublicRecords[0].Record.URI = "https://example.com/identities" },
		"public-source-digest": func(f *dispositionFixture) {
			f.sourceRecord().SHA256 = dispositionHash([]byte("another source"))
		},
		"public-source-size": func(f *dispositionFixture) { f.sourceRecord().Bytes++ },
		"root-issue-not-the-campaigns": func(f *dispositionFixture) {
			f.att.RootIssue = "EXAMPLE-9"
			f.att.RootLastUse.URI = "dispatch://EXAMPLE-9/comment/last-use"
		},
		"root-last-use-of-another-issue": func(f *dispositionFixture) {
			f.att.RootLastUse.URI = "dispatch://EXAMPLE-9/comment/last-use"
		},
		"root-last-use-not-an-ask-or-comment": func(f *dispositionFixture) {
			f.att.RootLastUse.URI = "dispatch://EXAMPLE-1/artifact/last-use"
			f.dispatch["/api/v1/artifacts/last-use"] = map[string]any{"artifact": map[string]any{"id": "last-use", "issue_key": "EXAMPLE-1", "deleted_at": nil}}
		},
		"campaign": func(f *dispositionFixture) {
			f.att.Identity.Campaign = "campaign-z"
			f.refreshIdentity()
		},
		"state-namespace": func(f *dispositionFixture) { f.updateState(func(st *campaignState) { st.Config.Namespace = "other" }) },
		"state-launcher-off": func(f *dispositionFixture) {
			f.updateState(func(st *campaignState) { st.Config.RecallLauncher = false })
		},
		"state-check-commit": func(f *dispositionFixture) {
			f.updateState(func(st *campaignState) {
				args := st.Jobs[0].Args
				args[slices.Index(args, "--check-commit")+1] = strings.Repeat("f", 40)
			})
		},
		"state-source-version": func(f *dispositionFixture) {
			f.updateState(func(st *campaignState) { st.RecallVersions[0].ContentVersion = strings.Repeat("f", 64) })
		},
		"collection-pending": func(f *dispositionFixture) {
			i := f.att.Identity
			dispositionWrite(f.t, filepath.Join(f.state, "runs", i.Attempt, "recall.json"), map[string]any{
				"claim": i.Claim, "content_version": i.ContentVersion, "file_version": i.FileVersion,
				"binary_sha256": i.BinarySHA256, "terminal": f.terminal, "outcome": "pass", "collection_pending": true,
			})
			f.refreshRecords()
		},
		"collection-pending-unrecorded": func(f *dispositionFixture) {
			i := f.att.Identity
			dispositionWrite(f.t, filepath.Join(f.state, "runs", i.Attempt, "recall.json"), map[string]any{
				"claim": i.Claim, "content_version": i.ContentVersion, "file_version": i.FileVersion,
				"binary_sha256": i.BinarySHA256, "terminal": f.terminal, "outcome": "pass",
			})
			f.refreshRecords()
		},
		"own-issue-not-a-key": func(f *dispositionFixture) {
			f.updateState(func(st *campaignState) { st.Config.Issue = "example-3" })
			f.dispatch["/api/v1/issues/example-3"] = dispositionIssue("example-3", "EXAMPLE-2", "EXAMPLE")
		},
		"root-is-own-issue": func(f *dispositionFixture) { f.updateState(func(st *campaignState) { st.Config.Issue = "EXAMPLE-1" }) },
		"tree-top-is-another-issue": func(f *dispositionFixture) {
			f.dispatch["/api/v1/issues/EXAMPLE-2"] = dispositionIssue("EXAMPLE-2", "EXAMPLE-1", "EXAMPLE", "legion")
			f.dispatch["/api/v1/issues/EXAMPLE-1"] = dispositionIssue("EXAMPLE-1", "OTHER-1", "EXAMPLE")
		},
		"tree-top-unlabelled": func(f *dispositionFixture) {
			f.dispatch["/api/v1/issues/EXAMPLE-1"] = dispositionIssue("EXAMPLE-1", "OTHER-1", "EXAMPLE")
		},
		"tree-top-above-root": func(f *dispositionFixture) {
			f.dispatch["/api/v1/issues/EXAMPLE-1"] = dispositionIssue("EXAMPLE-1", "EXAMPLE-10", "EXAMPLE", "legion")
			f.dispatch["/api/v1/issues/EXAMPLE-10"] = dispositionIssue("EXAMPLE-10", "", "EXAMPLE", "legion")
		},
		"tree-top-above-root-in-another-case": func(f *dispositionFixture) {
			f.dispatch["/api/v1/issues/EXAMPLE-1"] = dispositionIssue("EXAMPLE-1", "EXAMPLE-10", "EXAMPLE", "legion")
			f.dispatch["/api/v1/issues/EXAMPLE-10"] = dispositionIssue("EXAMPLE-10", "", "EXAMPLE", "Legion")
		},
		"tree-cycle": func(f *dispositionFixture) {
			f.dispatch["/api/v1/issues/EXAMPLE-1"] = dispositionIssue("EXAMPLE-1", "EXAMPLE-3", "EXAMPLE", "legion")
		},
		"tree-too-deep": func(f *dispositionFixture) {
			f.dispatch["/api/v1/issues/EXAMPLE-3"] = dispositionIssue("EXAMPLE-3", "EXAMPLE-101", "EXAMPLE")
			for n := 101; n < 140; n++ {
				key := fmt.Sprintf("EXAMPLE-%d", n)
				f.dispatch["/api/v1/issues/"+key] = dispositionIssue(key, fmt.Sprintf("EXAMPLE-%d", n+1), "EXAMPLE")
			}
			f.dispatch["/api/v1/issues/EXAMPLE-140"] = dispositionIssue("EXAMPLE-140", "EXAMPLE-2", "EXAMPLE")
		},
		"dispatch-exit-fails": func(f *dispositionFixture) { f.dispatchFails["/api/v1/issues/EXAMPLE-2"] = true },
		"dispatch-wrong-key": func(f *dispositionFixture) {
			f.dispatch["/api/v1/issues/EXAMPLE-2"] = dispositionIssue("EXAMPLE-9", "EXAMPLE-1", "EXAMPLE")
		},
		"dispatch-no-project": func(f *dispositionFixture) {
			f.dispatch["/api/v1/issues/EXAMPLE-3"] = dispositionIssue("EXAMPLE-3", "EXAMPLE-2", "")
		},
		"dispatch-not-json": func(f *dispositionFixture) { f.dispatch["/api/v1/issues/EXAMPLE-2"] = "NOT_FOUND: not found" },
		"dispatch-field-of-another-type": func(f *dispositionFixture) {
			issue := dispositionIssue("EXAMPLE-3", "EXAMPLE-2", "EXAMPLE")
			issue["labels"] = 7
			f.dispatch["/api/v1/issues/EXAMPLE-3"] = issue
		},
		"parent-not-a-key": func(f *dispositionFixture) {
			f.dispatch["/api/v1/issues/EXAMPLE-1"] = dispositionIssue("EXAMPLE-1", "not-a-key", "EXAMPLE", "legion")
			f.dispatch["/api/v1/issues/not-a-key"] = dispositionIssue("not-a-key", "", "EXAMPLE")
		},
		"last-use-missing": func(f *dispositionFixture) { delete(f.dispatch, "/api/v1/comments/last-use") },
		"last-use-on-another-issue": func(f *dispositionFixture) {
			f.dispatch["/api/v1/comments/last-use"] = dispositionComment("last-use", "EXAMPLE-2", nil)
		},
		"last-use-deleted": func(f *dispositionFixture) {
			f.dispatch["/api/v1/comments/last-use"] = dispositionComment("last-use", "EXAMPLE-1", "2026-12-27T00:00:00Z")
		},
		"last-use-field-of-another-type": func(f *dispositionFixture) {
			ask := dispositionAsk("last-use", "EXAMPLE-1", "answered", true, "")
			ask["ask"].(map[string]any)["answer"] = "Done"
			f.askLastUse(ask)
		},
		"last-use-other-id": func(f *dispositionFixture) {
			f.dispatch["/api/v1/comments/last-use"] = dispositionComment("another", "EXAMPLE-1", nil)
		},
		"last-use-other-kind": func(f *dispositionFixture) {
			f.dispatch["/api/v1/comments/last-use"] = dispositionAsk("last-use", "EXAMPLE-1", "answered", true, "")
		},
		"last-use-ask-open": func(f *dispositionFixture) {
			f.askLastUse(dispositionAsk("last-use", "EXAMPLE-1", "open", false, ""))
		},
		"last-use-ask-withdrawn": func(f *dispositionFixture) {
			f.askLastUse(dispositionAsk("last-use", "EXAMPLE-1", "resolved", false, "withdrawn"))
		},
		"last-use-ask-retracted-after-its-answer": func(f *dispositionFixture) {
			f.askLastUse(dispositionAsk("last-use", "EXAMPLE-1", "resolved", true, "retracted"))
		},
		"last-use-ask-of-an-unknown-state": func(f *dispositionFixture) {
			f.askLastUse(dispositionAsk("last-use", "EXAMPLE-1", "deferred", true, ""))
		},
		"last-use-ask-answered-without-an-answer": func(f *dispositionFixture) {
			f.askLastUse(dispositionAsk("last-use", "EXAMPLE-1", "answered", false, ""))
		},
		"label-part-of":        func(f *dispositionFixture) { f.relabel("app.kubernetes.io/part-of", "another-harness") },
		"label-role":           func(f *dispositionFixture) { f.relabel("dispatch-loadtest/role", "recall") },
		"label-run":            func(f *dispositionFixture) { f.relabel("dispatch-loadtest/run", "another-attempt") },
		"label-recall-attempt": func(f *dispositionFixture) { f.relabel("dispatch-loadtest/recall-attempt", "another-attempt") },
		"terminal-differs": func(f *dispositionFixture) {
			other := f.terminal
			other.JobUID = "another-writer-uid"
			data, _ := json.Marshal(other)
			f.claims[dispositionTarget]["metadata"].(map[string]any)["annotations"].(map[string]string)["dispatch-loadtest/recall-terminal"] = string(data)
		},
		"pods-unreadable": func(f *dispositionFixture) { f.podsUnreadable = true },
		"jobs-unlisted":   func(f *dispositionFixture) { f.jobsUnlisted = true },
		"lock-held": func(f *dispositionFixture) {
			if err := os.MkdirAll(f.operator, 0o700); err != nil {
				f.t.Fatal(err)
			}
			lock, err := os.OpenFile(filepath.Join(f.operator, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				f.t.Fatal(err)
			}
			f.t.Cleanup(func() { _ = lock.Close() })
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				f.t.Fatal(err)
			}
		},
	}
	for _, name := range slices.Sorted(maps.Keys(cases)) {
		t.Run(name, func(t *testing.T) {
			f := newDispositionFixture(t)
			cases[name](f)
			if code, text := f.run(); code == 0 {
				t.Fatalf("%s allowed deletion: %s", name, text)
			}
			f.assertPreserved(t)
		})
	}
}

func TestRecallDispositionResumeReadsTheRootFromDispatchAgain(t *testing.T) {
	f := newDispositionFixture(t)
	f.deleteFailure = true
	if code, text := f.run(); code == 0 {
		t.Fatalf("failed deletion reported success: %s", text)
	}
	f.deleteFailure = false
	f.dispatch["/api/v1/issues/EXAMPLE-1"] = dispositionIssue("EXAMPLE-1", "OTHER-1", "EXAMPLE")
	if code, text := f.run(); code == 0 || !strings.Contains(text, "resuming") || f.deletes != 1 || f.claims[dispositionTarget] == nil {
		t.Fatalf("a resume deleted the claim after Dispatch stopped naming its root the top of the tree: %d %s deletes=%d", code, text, f.deletes)
	}
}

func TestRecallDispositionTakesDispatchsOwnAnswers(t *testing.T) {
	cases := map[string]func(f *dispositionFixture){
		"an-answered-ask": func(f *dispositionFixture) {
			f.askLastUse(dispositionAsk("last-use", "EXAMPLE-1", "answered", true, ""))
		},
		"a-label-in-another-case": func(f *dispositionFixture) {
			f.dispatch["/api/v1/issues/EXAMPLE-1"] = dispositionIssue("EXAMPLE-1", "OTHER-1", "EXAMPLE", "LEGION")
		},
	}
	for _, name := range slices.Sorted(maps.Keys(cases)) {
		t.Run(name, func(t *testing.T) {
			f := newDispositionFixture(t)
			cases[name](f)
			if code, text := f.run(); code != 5 || f.deletes != 1 || f.claims[dispositionTarget] != nil {
				t.Fatalf("Dispatch's own answer was refused: %d %s deletes=%d", code, text, f.deletes)
			}
		})
	}
}

func TestRecallDispositionFinishesAnAcceptedDeletionAfterDispatchChanges(t *testing.T) {
	f := newDispositionFixture(t)
	f.pendingDeletion = true
	if code, text := f.run(); code == 0 || !strings.Contains(text, "not yet confirmed") {
		t.Fatalf("an accepted deletion still under way was not left to a resume: %d %s", code, text)
	}
	f.pendingDeletion = false
	delete(f.claims, dispositionTarget)
	f.dispatch["/api/v1/issues/EXAMPLE-1"] = dispositionIssue("EXAMPLE-1", "OTHER-1", "EXAMPLE")
	f.dispatchFails["/api/v1/comments/last-use"] = true
	if code, text := f.run(); code != 5 {
		t.Fatalf("a resume after the accepted delete did not reach its receipt once Dispatch changed: %d %s", code, text)
	}
	good, err := f.publishReceipt()
	if err != nil {
		t.Fatal(err)
	}
	if code, text := f.run("-publication", good); code != 0 || f.deletes != 1 {
		t.Fatalf("the publication of a confirmed deletion did not finish once Dispatch changed: %d %s deletes=%d", code, text, f.deletes)
	}
}

func TestRecallDispositionRefusesAJournalOfAnotherAttestation(t *testing.T) {
	f := newDispositionFixture(t)
	f.deleteFailure = true
	if code, text := f.run(); code == 0 {
		t.Fatalf("failed deletion reported success: %s", text)
	}
	f.deleteFailure = false
	f.att.RootLastUse.ContentSHA256 = dispositionHash([]byte("a different root last-use reading"))
	if code, text := f.run(); code == 0 || f.deletes != 1 || f.claims[dispositionTarget] == nil {
		t.Fatalf("an operator journal took a different attestation: %d %s deletes=%d", code, text, f.deletes)
	}
	if _, err := os.Stat(filepath.Join(f.operator, "receipt.json")); !os.IsNotExist(err) {
		t.Fatalf("receipt from a reused journal: %v", err)
	}
}

func TestRecallDispositionNeverReceiptsADeletionItDidNotRequest(t *testing.T) {
	f := newDispositionFixture(t)
	f.claims[dispositionTarget]["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-27T00:00:00Z"
	if code, text := f.run(); code == 0 {
		t.Fatalf("a claim already being deleted was taken: %s", text)
	}
	delete(f.claims, dispositionTarget)
	if code, text := f.run(); code == 0 || f.deletes != 0 {
		t.Fatalf("a claim that another deletion removed was reported as this command's: %d %s deletes=%d", code, text, f.deletes)
	}
	if _, err := os.Stat(filepath.Join(f.operator, "receipt.json")); !os.IsNotExist(err) {
		t.Fatalf("a receipt names a deletion this command never requested: %v", err)
	}
}

func TestRecallDispositionResumeNamesADeletionAlreadyUnderway(t *testing.T) {
	f := newDispositionFixture(t)
	f.deleteFailure = true
	if code, text := f.run(); code == 0 {
		t.Fatalf("failed deletion reported success: %s", text)
	}
	f.deleteFailure = false
	f.claims[dispositionTarget]["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-27T00:00:00Z"
	if code, text := f.run(); code == 0 || !strings.Contains(text, "pending confirmation") || f.deletes != 1 {
		t.Fatalf("a claim already being deleted was not reported pending: %d %s deletes=%d", code, text, f.deletes)
	}
}

func TestRecallDispositionRequiresEachPublicationField(t *testing.T) {
	for _, field := range []string{"schema", "unverified", "uri", "version", "content-digest"} {
		t.Run(field, func(t *testing.T) {
			f := newDispositionFixture(t)
			if code, text := f.run(); code != 5 {
				t.Fatalf("deletion did not reach pending publication: %d %s", code, text)
			}
			good, err := f.publishReceipt()
			if err != nil {
				t.Fatal(err)
			}
			publication := dispositionRead[recallDispositionPublication](t, good)
			switch field {
			case "schema":
				publication.Schema = "recall-disposition-publication-v2"
			case "unverified":
				publication.WorkerVerifiedRecord = false
			case "uri":
				publication.Record.URI = "dispatch://EXAMPLE-2/comment/deletion-receipt"
			case "version":
				publication.Record.Version = 0
			case "content-digest":
				publication.Record.ContentSHA256 = strings.Repeat("a", 64)
			}
			bad := filepath.Join(f.root, "bad-publication.json")
			dispositionWrite(t, bad, publication)
			if code, text := f.run("-publication", bad); code == 0 {
				t.Fatalf("publication with a bad %s was accepted: %s", field, text)
			}
			if code, text := f.run("-publication", good); code != 0 || f.deletes != 1 {
				t.Fatalf("the verified publication did not finish after the refused one: %d %s deletes=%d", code, text, f.deletes)
			}
		})
	}
}

func TestPreparedRecallRequiresItsOwnAndRootIssues(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, key := range []string{"", "example-1", "EXAMPLE-0"} {
		if err := checkPreparedRecallConfig(campaignConfig{RecallLauncher: true, RecallRootIssue: key}, dir); err == nil || !strings.Contains(err.Error(), "-recall-root-issue") {
			t.Fatalf("root issue %q was not refused: %v", key, err)
		}
	}
	if err := checkPreparedRecallConfig(campaignConfig{RecallLauncher: true, RecallRootIssue: "EXAMPLE-1"}, dir); err == nil || strings.Contains(err.Error(), "-recall-root-issue") {
		t.Fatalf("a valid root issue did not pass its rule: %v", err)
	}
	for _, key := range []string{"", "example-3", "EXAMPLE-1"} {
		if err := checkPreparedRecallConfig(campaignConfig{RecallLauncher: true, RecallRootIssue: "EXAMPLE-1", Issue: key}, dir); err == nil || !strings.Contains(err.Error(), "requires -issue") {
			t.Fatalf("own issue %q was not refused: %v", key, err)
		}
	}
	if err := checkPreparedRecallConfig(campaignConfig{RecallLauncher: true, RecallRootIssue: "EXAMPLE-1", Issue: "EXAMPLE-3"}, dir); err == nil || strings.Contains(err.Error(), "requires -issue") {
		t.Fatalf("a valid own issue did not pass its rule: %v", err)
	}
}

type dispositionCollector struct {
	files   map[string][]byte
	running bool
	made    int
}

func (d *dispositionCollector) serve(w http.ResponseWriter, args []string) bool {
	pod := dispositionTarget + "-collector"
	switch {
	case len(args) == 3 && args[0] == "create" && args[1] == "-f":
		d.running = true
		d.made++
	case len(args) > 3 && args[0] == "delete" && args[1] == "pod" && args[2] == pod:
		if slices.Contains(args, "--wait=true") {
			d.running = false
		}
	case len(args) > 2 && args[0] == "wait" && args[2] == "pod/"+pod:
	case len(args) == 9 && args[0] == "exec" && args[1] == pod && args[7] == recallSourceStat:
		_, _ = io.WriteString(w, "space 1000\n")
		for _, name := range slices.Sorted(maps.Keys(d.files)) {
			fmt.Fprintf(w, "file %s %d %s\n", name, len(d.files[name]), dispositionHash(d.files[name]))
		}
	case len(args) == 7 && args[0] == "exec" && args[1] == pod && args[5] == "cat":
		_, _ = w.Write(d.files[strings.TrimPrefix(args[6], "/work/recall-private/")])
	default:
		return false
	}
	return true
}

func restoredDispositionFixture(t *testing.T) *dispositionFixture {
	t.Helper()
	f := newDispositionFixture(t)
	i := &f.att.Identity
	dir := filepath.Join(f.state, "runs", i.Attempt)
	collection := dispositionRead[campaignRecallReceipt](t, filepath.Join(dir, "recall-evidence.json"))
	artifacts, err := os.ReadFile(filepath.Join(f.state, "recall-private", i.Attempt, "outcome", "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	f.collector = &dispositionCollector{files: map[string][]byte{}}
	for n, file := range collection.Files {
		data := []byte("synthetic " + file.Name + "\n")
		switch {
		case strings.HasPrefix(file.Name, "source/"):
			data = []byte("public source " + strings.TrimPrefix(file.Name, "source/"))
		case file.Name == "outcome/artifacts":
			data = artifacts
		}
		f.collector.files[file.Name] = data
		collection.Files[n] = recallCollectedFile{Name: file.Name, Bytes: int64(len(data)), SHA256: dispositionHash(data)}
	}
	evidence := f.collector.files["output/evidence.jsonl"]
	collection.Bytes, collection.SHA256 = int64(len(evidence)), dispositionHash(evidence)
	binary := dispositionHash(f.collector.files["executable/meaning-recall.test"])
	collection.BinarySHA256, i.BinarySHA256 = binary, binary
	st := dispositionRead[campaignState](t, filepath.Join(f.state, "state.json"))
	st.Config.Image, st.Config.Repo = "example.invalid/loadtest@sha256:"+strings.Repeat("0", 64), filepath.Join(f.root, "repository")
	args := st.Jobs[0].Args
	args[slices.Index(args, "--check-binary-sha")+1] = binary
	dispositionWrite(t, filepath.Join(f.state, "state.json"), st)
	f.claims[dispositionTarget]["metadata"].(map[string]any)["annotations"].(map[string]string)["dispatch-loadtest/binary-sha256"] = binary
	dispositionWrite(t, filepath.Join(dir, "recall-evidence.json"), collection)
	f.writeOutcome("pass")
	identity, err := json.Marshal(*i)
	if err != nil {
		t.Fatal(err)
	}
	for n := range f.att.PublicRecords {
		if r := &f.att.PublicRecords[n]; r.Kind == "identities" {
			r.SHA256, r.Bytes = dispositionHash(identity), int64(len(identity))
		}
	}
	f.refreshRecords()
	store := &fakeCampaignRecords{}
	if err := store.Make(context.Background(), campaignRecordsOwner{Campaign: i.Campaign, StateDir: f.state}); err != nil {
		t.Fatal(err)
	}
	if err := newCampaignRecords(context.Background(), store, f.state, i.Campaign).save(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(f.state); err != nil {
		t.Fatal(err)
	}
	if err := restoreCampaignRecords(context.Background(), store, i.Campaign, f.state, func(string, campaignRecordsMarker) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.state, "recall-private")); !os.IsNotExist(err) {
		t.Fatalf("the restore gave the private files back (%v), which are never stored", err)
	}
	return f
}

func TestRecallDispositionAfterARestoreCollectsAgainFromTheAttemptsOwnClaim(t *testing.T) {
	t.Run("the retained files are the collected ones", func(t *testing.T) {
		f := restoredDispositionFixture(t)
		if code, text := f.run(); code != 5 || !strings.Contains(text, "publication") || f.claims[dispositionTarget] != nil || f.deletes != 1 {
			t.Fatalf("the disposition after a restore ended %d with %d deletes: %s", code, f.deletes, text)
		}
		got, err := os.ReadFile(filepath.Join(f.state, "recall-private", f.att.Identity.Attempt, "output", "evidence.jsonl"))
		if err != nil || !bytes.Equal(got, f.collector.files["output/evidence.jsonl"]) || f.collector.made != 1 || f.collector.running {
			t.Errorf("the private evidence is %q (%v), collected %d times, its collector left %t", got, err, f.collector.made, f.collector.running)
		}
	})
	for name, change := range map[string]func(*dispositionFixture){
		"another retained byte": func(f *dispositionFixture) { f.collector.files["outcome/stdout"] = []byte("changed\n") },
		"a retained file less":  func(f *dispositionFixture) { delete(f.collector.files, "outcome/stderr") },
	} {
		t.Run(name, func(t *testing.T) {
			f := restoredDispositionFixture(t)
			change(f)
			code, text := f.run()
			if code == 0 || code == 5 || !strings.Contains(text, "differ") {
				t.Fatalf("the disposition of a claim that no longer holds its receipt's files ended %d: %s", code, text)
			}
			f.assertPreserved(t)
			if _, err := os.Stat(filepath.Join(f.state, "recall-private", f.att.Identity.Attempt)); !os.IsNotExist(err) {
				t.Errorf("the refused collection was kept (%v)", err)
			}
		})
	}
	t.Run("another claim of the same name", func(t *testing.T) {
		f := restoredDispositionFixture(t)
		f.claims[dispositionTarget]["metadata"].(map[string]any)["uid"] = "replacement-uid"
		if code, text := f.run(); code == 0 || code == 5 || f.collector.made != 0 {
			t.Fatalf("a claim of another UID was collected %d times and ended %d: %s", f.collector.made, code, text)
		}
		f.assertPreserved(t)
	})
}
