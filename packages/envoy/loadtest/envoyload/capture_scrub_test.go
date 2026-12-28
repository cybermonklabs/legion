package envoyload

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func writeCaptureTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func scrubRulesOf(t *testing.T, text string) []*privateValue {
	t.Helper()
	declared, err := parseScrubRules(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	return declared
}

func readScrubbed(t *testing.T, dir, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func requireRefused(t *testing.T, in string, declared []*privateValue, absent ...string) error {
	t.Helper()
	out := filepath.Join(t.TempDir(), "captured")
	_, refused := scrubTree(in, out, declared)
	if refused == nil {
		t.Fatal("the scrub passed; want a refusal")
	}
	for _, a := range absent {
		if strings.Contains(strings.ToLower(refused.Error()), strings.ToLower(a)) {
			t.Errorf("the refusal prints %q:\n%v", a, refused)
		}
	}
	if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a refused scrub left %s behind (%v)", out, err)
	}
	entries, err := os.ReadDir(filepath.Dir(out))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		t.Errorf("a refused scrub left %s behind", entries[0].Name())
	}
	return refused
}

func requireFindingAt(t *testing.T, refusal error, file string, line int) {
	t.Helper()
	at := file + ":" + strconv.Itoa(line) + ":"
	for l := range strings.SplitSeq(refusal.Error(), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), at) {
			return
		}
	}
	t.Errorf("the refusal names no finding at %s:%d:\n%v", file, line, refusal)
}

// TestTheCaptureScrubberPreservesIdentityJoins: a capture's records join on the node, the bucket,
// the registry, the session and the label domain that its run declares private, and on ids and times
// nobody declared. The scrub gives each private value one placeholder in every file and every path,
// keeps every other byte, and copies a NATS wire capture byte for byte; a private value it cannot
// replace in place (inside a wire frame, a longer word, a JSON escape or an encoded field) is
// refused, never left in or rewritten, and so is a field that names an account, a session or a queue
// nobody declared.
func TestTheCaptureScrubberPreservesIdentityJoins(t *testing.T) {
	t.Parallel()
	const (
		bucket   = "acme-results-bucket"
		domain   = "labels.acme.example"
		registry = "registry.acme.internal.example"
		cluster  = "acme-cluster-7"
		project  = "acme-project"
		session  = "session-fake-4e1b"
		class    = "acme-class"
	)
	rules := scrubRulesOf(t, "# the run's private names\n"+
		"bucket "+bucket+"\n"+
		"domain "+domain+"\n"+
		"host "+registry+"\n"+
		"identity "+cluster+"\n"+
		"identity "+project+"\n"+
		"identity "+project+"\n"+
		"identity "+session+"\n"+
		"identity "+class+"\n")
	const (
		podUID     = "6b0f8f1e-3c2a-4d5e-9f10-2a3b4c5d6e7f"
		generation = "1765311065123456"
		started    = "2026-12-09T20:11:05.123456789Z"
		ended      = "2026-12-09T20:11:35.654321Z"
		digest     = "sha256:5f2c9e0d4b7a61c8e3f9a2b4d6c8e0f1a3b5c7d9e1f3a5b7c9d1e3f5a7b9c1d3"
		node       = "gke-" + cluster + "-pool-1-5f3a"
	)
	wire := "INFO {\"server_id\":\"NDXZ4\",\"server_name\":\"nats-0\",\"host\":\"127.0.0.1\"}\r\n" +
		"MSG _INBOX.capture.capture_accepted 1 24\r\n{\"state\":{\"last_seq\":7}}\r\n"
	raw := map[string]string{
		"manager/complete.json": `{"metadata":{"name":"envoy-spike-x7k2p","uid":"` + podUID + `",` +
			`"labels":{"` + domain + `/omp-session":"` + session + `","owner":"acme-owner"},` +
			`"annotations":{"size.` + domain + `/source":"placeholder"}},` +
			`"spec":{"template":{"spec":{"nodeSelector":{"cloud.google.com/compute-class":"` + class + `"},` +
			`"containers":[{"name":"driver","image":"` + strings.ToUpper(registry[:8]) + registry[8:] + `/` + project + `/worker@` + digest + `"}]}}},` +
			`"status":{"startTime":"` + started + `","conditions":[{"type":"Complete","lastTransitionTime":"` + ended + `"}]},` +
			`"pods":[{"uid":"` + podUID + `","nodeName":"` + node + `"}]}`,
		"storage/insert.json": `{"kind":"storage#object",` +
			`"id":"` + bucket + `/results/run-1/` + podUID + `/object.txt/` + generation + `",` +
			`"selfLink":"https://www.googleapis.com/storage/v1/b/` + bucket + `/o/results%2Frun-1%2F` + podUID + `%2Fobject.txt",` +
			`"name":"results/run-1/` + podUID + `/object.txt","bucket":"` + bucket + `",` +
			`"generation":"` + generation + `","timeCreated":"` + started + `"}`,
		"manifest.jsonl": `{"path":"storage/insert.json","node":"` + node + `","pod_uid":"` + podUID + `","started_at":"` + started + `","ended_at":"` + ended + `"}` + "\n" +
			`{"path":"node/` + node + `/memory.current","node":"` + node + `","pod_uid":"` + podUID + `","started_at":"` + started + `","ended_at":"` + ended + `"}` + "\n",
		"node/" + node + "/memory.current": "73728000\n",
		"taps/server-0/api-success.wire":   wire,
	}
	in := writeCaptureTree(t, raw)
	out := filepath.Join(t.TempDir(), "captured")
	m, err := scrubTree(in, out, rules)
	if err != nil {
		t.Fatal(err)
	}

	const scrubbedNode = "gke-identity-1-pool-1-5f3a"
	var job struct {
		Metadata struct {
			UID         string            `json:"uid"`
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Image string `json:"image"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
		Status struct {
			StartTime  string `json:"startTime"`
			Conditions []struct {
				LastTransitionTime string `json:"lastTransitionTime"`
			} `json:"conditions"`
		} `json:"status"`
		Pods []struct {
			UID      string `json:"uid"`
			NodeName string `json:"nodeName"`
		} `json:"pods"`
	}
	if err := json.Unmarshal([]byte(readScrubbed(t, out, "manager/complete.json")), &job); err != nil {
		t.Fatalf("the scrubbed Job record is no JSON: %v", err)
	}
	var object struct {
		ID, SelfLink, Name, Bucket, Generation, TimeCreated string
	}
	if err := json.Unmarshal([]byte(readScrubbed(t, out, "storage/insert.json")), &object); err != nil {
		t.Fatalf("the scrubbed storage answer is no JSON: %v", err)
	}
	type manifestLine struct {
		Path, Node, PodUID, StartedAt, EndedAt string
	}
	var lines []manifestLine
	for _, line := range strings.Split(strings.TrimSpace(readScrubbed(t, out, "manifest.jsonl")), "\n") {
		var l struct {
			Path      string `json:"path"`
			Node      string `json:"node"`
			PodUID    string `json:"pod_uid"`
			StartedAt string `json:"started_at"`
			EndedAt   string `json:"ended_at"`
		}
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatalf("a scrubbed manifest line is no JSON: %v", err)
		}
		lines = append(lines, manifestLine{l.Path, l.Node, l.PodUID, l.StartedAt, l.EndedAt})
	}

	if len(job.Pods) != 1 || job.Pods[0].NodeName != scrubbedNode {
		t.Errorf("the Job record's node is %+v, want %s", job.Pods, scrubbedNode)
	}
	for _, l := range lines {
		if l.Node != scrubbedNode {
			t.Errorf("a manifest line's node is %q, want %s", l.Node, scrubbedNode)
		}
	}
	if want := "node/" + scrubbedNode + "/memory.current"; len(lines) != 2 || lines[1].Path != want {
		t.Errorf("the manifest names %+v, want its second line on %s", lines, want)
	} else if got := readScrubbed(t, out, want); got != "73728000\n" {
		t.Errorf("the file the manifest names holds %q, want the raw reading", got)
	}
	if object.Bucket != "bucket-1" || !strings.HasPrefix(object.ID, "bucket-1/") || !strings.Contains(object.SelfLink, "/b/bucket-1/o/") {
		t.Errorf("the storage answer names bucket %q, id %q and link %q; want bucket-1 in each", object.Bucket, object.ID, object.SelfLink)
	}
	if job.Metadata.Labels["domain-1/omp-session"] != "identity-3" || job.Metadata.Annotations["size.domain-1/source"] != "placeholder" {
		t.Errorf("labels %v and annotations %v; want their keys under domain-1", job.Metadata.Labels, job.Metadata.Annotations)
	}
	if want := "host-1.example/identity-2/worker@" + digest; len(job.Spec.Template.Spec.Containers) != 1 || job.Spec.Template.Spec.Containers[0].Image != want {
		t.Errorf("the image is %+v, want %s", job.Spec.Template.Spec.Containers, want)
	}
	if job.Metadata.UID != podUID || job.Pods[0].UID != podUID || lines[0].PodUID != podUID || !strings.Contains(object.Name, podUID) {
		t.Errorf("the pod uid did not survive in every record: %q %+v %+v %q", job.Metadata.UID, job.Pods, lines, object.Name)
	}
	if object.Generation != generation || !strings.HasSuffix(object.ID, "/"+generation) {
		t.Errorf("the generation is %q in %q, want %s in both", object.Generation, object.ID, generation)
	}
	if job.Metadata.Labels["owner"] != "acme-owner" {
		t.Errorf("the owner label is %q, want it unchanged", job.Metadata.Labels["owner"])
	}
	if job.Status.StartTime != started || object.TimeCreated != started || lines[0].StartedAt != started ||
		len(job.Status.Conditions) != 1 || job.Status.Conditions[0].LastTransitionTime != ended || lines[1].EndedAt != ended {
		t.Errorf("a time moved: %+v %q %+v", job.Status, object.TimeCreated, lines)
	}
	if got := readScrubbed(t, out, "taps/server-0/api-success.wire"); got != wire {
		t.Errorf("the wire capture changed:\n%q\nwant\n%q", got, wire)
	}

	var manifest scrubManifest
	if err := json.Unmarshal([]byte(readScrubbed(t, out, scrubManifestName)), &manifest); err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, f := range manifest.Files {
		listed[f.Path] = true
	}
	err = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(out, p)
		rel = filepath.ToSlash(rel)
		if rel != scrubManifestName && !listed[rel] {
			t.Errorf("the scrub manifest does not list %s", rel)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, v := range []string{bucket, domain, registry, cluster, project, session, class} {
			if strings.Contains(strings.ToLower(rel+"\n"+string(b)), v) {
				t.Errorf("%s still names %s", rel, v)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Files) != len(raw) || len(m.Files) != len(raw) {
		t.Errorf("the manifest lists %d files, want %d", len(manifest.Files), len(raw))
	}
	want := map[string]bool{"bucket-1": true, "domain-1": true, "host-1.example": true, "identity-1": true, "identity-2": true, "identity-3": true, "identity-4": true}
	for _, p := range manifest.Placeholders {
		if !want[p.Placeholder] || p.Replacements == 0 {
			t.Errorf("placeholder %+v: want one of %v, replaced at least once", p, want)
		}
		delete(want, p.Placeholder)
	}
	if len(want) > 0 {
		t.Errorf("the manifest lacks the placeholders %v", want)
	}

	t.Run("a private value in a wire frame is refused, not rewritten", func(t *testing.T) {
		in := writeCaptureTree(t, map[string]string{
			"taps/server-0/inbox-copies.wire": "INFO {\"server_name\":\"nats-0\"}\r\nMSG " + bucket + ".copies 1 2\r\nok\r\n",
		})
		refused := requireRefused(t, in, rules, bucket)
		requireFindingAt(t, refused, "taps/server-0/inbox-copies.wire", 2)
	})
	t.Run("a private value inside a longer word is refused", func(t *testing.T) {
		in := writeCaptureTree(t, map[string]string{"notes.txt": "first line\nthe " + project + "x registry\n"})
		refused := requireRefused(t, in, rules, project)
		requireFindingAt(t, refused, "notes.txt", 2)
	})
	t.Run("a path that names a private value inside a longer word is refused without printing it", func(t *testing.T) {
		in := writeCaptureTree(t, map[string]string{"a.txt": "a\n", "node/x" + cluster + "/memory.stat": "anon 1\n"})
		requireRefused(t, in, rules, cluster)
	})
	t.Run("a field that names an account, a session, a queue or a class is refused in each form until its value is declared", func(t *testing.T) {
		const account, session, queue, class = "acme.acme-worker", "session-fake-9c2d", "acme-queue", "acme-scratch"
		files := map[string]string{
			"manager/active.json": "{\"metadata\":{\"labels\":{\n" +
				`"example.com/submitter-account": "` + account + `",` + "\n" +
				`"example.com/omp-session": "` + session + `",` + "\n" +
				`"kueue.x-k8s.io/queue-name": "` + queue + `",` + "\n" +
				`"kueue.x-k8s.io/cluster-queue-name": "` + queue + `",` + "\n" +
				`"kueue.x-k8s.io/local-queue-name": "` + queue + `"},"annotations":{` + "\n" +
				`"example.com/omp-session-title": "a title",` + "\n" +
				`"example.com/last-applied":"{\"labels\":{\"example.com/submitter-account\":\"` + account + `\"}}",` + "\n" +
				`"example.com/history":"{\"last\":\"{\\\"example.com/submitter-account\\\":\\\"` + account + `\\\"}\"}"},` + "\n" +
				`"managedFields":[{"f:example.com/submitter-account":{},"f:kueue.x-k8s.io/queue-name":{}}]},` + "\n" +
				`"env":[{"name":"SESSION","value":"` + session + `"},` + "\n" +
				`{"value":"` + session + `","name":"SESSION"}]}` + "\n",
			"manager/job.yaml": "labels:\n  example.com/submitter-account: " + account + "\nenv:\n" +
				"  - {name: SESSION, value: \"" + session + "\"}\n  - name: SESSION\n    value: " + session + "\n",
			"manager/pod.yaml": "nodeSelector:\n  cloud.google.com/compute-class: " + class + "\nspec:\n  storageClassName: \"" + class + "\"\nenv:\n" +
				"  - {name: NATS_STORE_CLASS, value: \"" + class + "\"}\n",
			"cluster/results.json": "{\"store_volume\":{\n\"storage_class\":\"" + class + "\",\"size_gib\":265},\n" +
				"\"object\":{\"storageClass\":\"STANDARD\"}}\n",
		}
		in := writeCaptureTree(t, files)
		refused := requireRefused(t, in, rules, account, session, queue, class)
		named := map[string][]int{"manager/active.json": {2, 3, 4, 5, 6, 8, 9, 11, 12}, "manager/job.yaml": {2, 4, 6},
			"manager/pod.yaml": {2, 4, 6}, "cluster/results.json": {2}}
		found := 0
		for file, lines := range named {
			for _, line := range lines {
				requireFindingAt(t, refused, file, line)
				found++
			}
		}
		if got := strings.Count(refused.Error(), "\n"); got != found {
			t.Errorf("the refusal names %d findings, want %d:\n%v", got, found, refused)
		}

		out := filepath.Join(t.TempDir(), "captured")
		if _, err := scrubTree(in, out, scrubRulesOf(t, "identity "+account+"\nidentity "+session+"\nidentity "+queue+"\nidentity "+class+"\n")); err != nil {
			t.Fatal(err)
		}
		placeholders := strings.NewReplacer(account, "identity-1", session, "identity-2", queue, "identity-3", class, "identity-4")
		for file, text := range files {
			if got, want := readScrubbed(t, out, file), placeholders.Replace(text); got != want {
				t.Errorf("%s scrubs to:\n%s\nwant\n%s", file, got, want)
			}
		}
	})
	t.Run("a value inside a JSON escape or an encoded field is refused, and so is a field that does not decode", func(t *testing.T) {
		encode := base64.StdEncoding.EncodeToString
		private := encode([]byte("builds:\n  - program: " + project + "\n"))
		credential := encode([]byte("settings: {WEBHOOK_SECRET: value-fake-3c4d}\n"))
		var zipped bytes.Buffer
		zw := gzip.NewWriter(&zipped)
		if _, err := zw.Write([]byte("registry: " + registry + "\n")); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		for _, row := range []struct{ name, file, text string }{
			{"an escaped letter of a declared value", "a.json", "{\n\"note\":\"acme\\u002dproject\"}\n"},
			{"an escaped letter of a nested declared value", "a.json", "{\n\"note\":\"{\\\"of\\\":\\\"acme\\\\u002dproject\\\"}\"}\n"},
			{"an escaped slash of a bucket URL", "a.json", "{\n\"at\":\"gs:\\/\\/results\"}\n"},
			{"an escaped name of a credential", "a.json", "{\n\"pass\\u0077ord\":\"value-fake-3c4d\"}\n"},
			{"a declared value in an encoded environment entry", "a.json", "{\"env\":[\n{\"name\":\"RUN_FILE_B64\",\"value\":\"" + private + "\"}]}\n"},
			{"a credential in an encoded environment entry", "a.json", "{\"env\":[\n{\"value\":\"" + credential + "\",\"name\":\"RUN_FILE_B64\"}]}\n"},
			{"a declared value in an encoded entry of the rendered Job", "job.yaml", "env:\n  - {name: RUN_FILE_B64, value: \"" + private + "\"}\n"},
			{"a declared value in an encoded setting", "commands.trace", "+ start\n+ env RUN_FILE_B64=" + private + " envoy-run\n"},
			{"a declared value in an encoded field", "a.json", "{\n\"run_file_b64\":\"" + private + "\"}\n"},
			{"a declared value in an encoded gzip", "a.json", "{\n\"ARCHIVE_BASE64\":\"" + encode(zipped.Bytes()) + "\"}\n"},
			{"a declared value encoded twice", "a.json", "{\n\"RUN_FILE_B64\":\"" + encode([]byte("RUN_FILE_B64="+private+"\n")) + "\"}\n"},
			{"an encoded field that is no base64", "a.json", "{\n\"RUN_FILE_B64\":\"checks: [h-v-job]\"}\n"},
			{"an encoded field that holds no text", "a.json", "{\n\"RUN_FILE_B64\":\"" + encode([]byte{0xff, 0xfe, 0x00}) + "\"}\n"},
		} {
			t.Run(row.name, func(t *testing.T) {
				refused := requireRefused(t, writeCaptureTree(t, map[string]string{row.file: row.text}), rules, project, registry, "value-fake-3c4d", private)
				requireFindingAt(t, refused, row.file, 2)
			})
		}
		clean := map[string]string{
			"a.json": `{"env":[{"name":"RUN_FILE_B64","value":"` + encode([]byte("checks: [h-v-replay]\nknobs:\n  foreign_secret: 1\n")) + `"}],"note":"a \u003cb\u003e",` +
				`"args":["printf '%s' \"$RUN_FILE_B64\" | base64 -d > run.yaml"]}`,
			"commands.trace": "+ env RUN_FILE_B64=$ENCODED envoy-run\n",
		}
		out := filepath.Join(t.TempDir(), "captured")
		if _, err := scrubTree(writeCaptureTree(t, clean), out, rules); err != nil {
			t.Fatal(err)
		}
		for file, text := range clean {
			if got := readScrubbed(t, out, file); got != text {
				t.Errorf("%s scrubs to %q, want it unchanged", file, got)
			}
		}
	})
}

// TestTheCaptureScrubberRemovesCredentials: each form a capture can carry a credential in loses
// the credential and keeps its name and the text around it, so a reader still finds the header,
// the field, the setting or the flag; a byte-exact wire capture that holds one is refused, since
// removing it would break the frame's byte count. An environment setting named as a credential
// loses its value in a command trace, a manifest line and a process's environment array, and in
// escaped quotes inside a JSON string, whose JSON still parses; so do a Kubernetes environment
// entry, its name and value in either order, and a field, in JSON, in JSON inside a JSON string and
// in YAML, where a credential in a block value is refused. An empty value inside a JSON string
// keeps the quote after it, and a bare `token` and a lower-case `*_key` field keep their values.
func TestTheCaptureScrubberRemovesCredentials(t *testing.T) {
	t.Parallel()
	const bearer, cookie, jsonPass, access, urlPass, confPass, flagPass, queryPass = "bearer-fake-6d1e", "cookie-fake-2c7b", "json-pass-4b8c",
		"access-fake-1e5d", "url-pass-9a3f", "conf-pass-7f2a", "flag-pass-3c9e", "query-fake-5a8b"
	const envoyToken, agentToken, apiToken = "envoy-token-fake-4d2a", "agent-token-fake-8b1c", "api-token-fake-2e9f"
	const entrySecret, fieldSecret = "entry-secret-fake-7b3d", "field-secret-fake-1c8e"
	credentials := []string{bearer, cookie, jsonPass, access, urlPass, confPass, flagPass, queryPass, envoyToken, agentToken, apiToken, entrySecret, fieldSecret}
	rules := scrubRulesOf(t, "bucket acme-results-bucket\n")
	in := writeCaptureTree(t, map[string]string{
		"storage/request.txt": "> POST /upload/storage/v1/b/acme-results-bucket/o HTTP/1.1\r\n" +
			"> Authorization: Bearer " + bearer + "\r\n" +
			"> Cookie: sid=" + cookie + "\r\n" +
			"> Content-Type: application/octet-stream\r\n",
		"manager/job.json": `{"env":[{"name":"NATS_URL","value":"nats://capture-accepted:` + urlPass + `@127.0.0.1:14220?access_token=` + queryPass + `"},` +
			`{"name":"ENVOY_GITHUB_WEBHOOK_SECRET","value":"` + entrySecret + `"}],` +
			`"auth":{"user":"capture-accepted","password":"` + jsonPass + `","access_token":"` + access + `","signing_secret":"` + fieldSecret + `"}}`,
		"nats/server-0/nats.conf": "accounts {\n  ENVOY: {\n    users: [\n" +
			"      {user: capture-accepted, password: " + confPass + ", permissions: {publish: {allow: [\"$JS.API.>\"]}}}\n" +
			"    ]\n  }\n}\n",
		"audit/sys-varz.command":       "nats --server nats://127.0.0.1:14220 --user capture-sys --password " + flagPass + " request '$SYS.REQ.SERVER.NDXZ4.VARZ' ''\n",
		"taps/server-0/commands.trace": "+ 2026-12-12T07:06:10.782093123Z env ENVOY_TOKEN=" + envoyToken + " /work/bin/envoy listen\n",
		"manifest.jsonl":               `{"path":"processes/listener-0/process.json","command":"env DISPATCH_AGENT_TOKEN=` + agentToken + ` /work/bin/dispatch serve","exit":0}` + "\n",
		"processes/listener-0/process.json": `{"argv":["/work/bin/envoy","listen"],` +
			`"env":["NATS_URLS=nats://127.0.0.1:14220","ENVOY_API_TOKEN=` + apiToken + `","ENVOY_TOKEN_FILE=/run/envoy/token"]}`,
	})
	out := filepath.Join(t.TempDir(), "captured")
	m, err := scrubTree(in, out, rules)
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, c := range credentials {
			if bytes.Contains(b, []byte(c)) {
				t.Errorf("%s still holds %s", p, c)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	request := readScrubbed(t, out, "storage/request.txt")
	for _, want := range []string{"> Authorization: <removed>\r\n", "> Cookie: <removed>\r\n", "> Content-Type: application/octet-stream\r\n", "/b/bucket-1/o "} {
		if !strings.Contains(request, want) {
			t.Errorf("the scrubbed request lacks %q:\n%s", want, request)
		}
	}
	var job struct {
		Env []struct {
			Value string `json:"value"`
		} `json:"env"`
		Auth map[string]string `json:"auth"`
	}
	if err := json.Unmarshal([]byte(readScrubbed(t, out, "manager/job.json")), &job); err != nil {
		t.Fatalf("the scrubbed Job record is no JSON: %v", err)
	}
	if len(job.Env) != 2 || job.Env[0].Value != "nats://<removed>@127.0.0.1:14220?access_token=<removed>" || job.Env[1].Value != removed {
		t.Errorf("the settings are %+v, want the URL's user info removed and its host kept, and the secret's value removed", job.Env)
	}
	if job.Auth["user"] != "capture-accepted" || job.Auth["password"] != removed || job.Auth["access_token"] != removed || job.Auth["signing_secret"] != removed {
		t.Errorf("the auth object is %v, want the user kept and the three credentials removed", job.Auth)
	}
	if conf := readScrubbed(t, out, "nats/server-0/nats.conf"); !strings.Contains(conf, "{user: capture-accepted, password: <removed>, permissions:") {
		t.Errorf("the scrubbed configuration is:\n%s", conf)
	}
	if cmd := readScrubbed(t, out, "audit/sys-varz.command"); !strings.Contains(cmd, "--user capture-sys --password <removed> request '$SYS.REQ.SERVER.NDXZ4.VARZ'") {
		t.Errorf("the scrubbed command is:\n%s", cmd)
	}
	if trace := readScrubbed(t, out, "taps/server-0/commands.trace"); !strings.Contains(trace, " env ENVOY_TOKEN=<removed> /work/bin/envoy listen\n") {
		t.Errorf("the scrubbed command trace is:\n%s", trace)
	}
	var line struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal([]byte(readScrubbed(t, out, "manifest.jsonl")), &line); err != nil || line.Command != "env DISPATCH_AGENT_TOKEN=<removed> /work/bin/dispatch serve" {
		t.Errorf("the scrubbed manifest line's command is %q (%v), want the token's value removed", line.Command, err)
	}
	var process struct {
		Env []string `json:"env"`
	}
	if err := json.Unmarshal([]byte(readScrubbed(t, out, "processes/listener-0/process.json")), &process); err != nil {
		t.Fatalf("the scrubbed process record is no JSON: %v", err)
	}
	if want := []string{"NATS_URLS=nats://127.0.0.1:14220", "ENVOY_API_TOKEN=<removed>", "ENVOY_TOKEN_FILE=/run/envoy/token"}; !slices.Equal(process.Env, want) {
		t.Errorf("the process's environment is %q, want %q", process.Env, want)
	}
	wantRemoved := map[string]int{"storage/request.txt": 2, "manager/job.json": 6, "nats/server-0/nats.conf": 1, "audit/sys-varz.command": 1,
		"taps/server-0/commands.trace": 1, "manifest.jsonl": 1, "processes/listener-0/process.json": 1}
	for _, f := range m.Files {
		if f.CredentialsRemoved != wantRemoved[f.Path] {
			t.Errorf("%s: %d credentials removed, want %d", f.Path, f.CredentialsRemoved, wantRemoved[f.Path])
		}
	}
	if m.CredentialsRemoved != len(credentials) {
		t.Errorf("%d credentials removed in all, want %d", m.CredentialsRemoved, len(credentials))
	}

	t.Run("a credential in a wire frame is refused, not rewritten", func(t *testing.T) {
		body := "Authorization: Bearer " + bearer + "-0000000"
		in := writeCaptureTree(t, map[string]string{
			"taps/server-0/api-copies.wire": "MSG $JS.API.INFO 1 _INBOX.capture.x " + strconv.Itoa(len(body)) + "\r\n" + body + "\r\n",
		})
		refused := requireRefused(t, in, rules, bearer)
		requireFindingAt(t, refused, "taps/server-0/api-copies.wire", 2)
	})
	t.Run("a credential in a YAML block is refused, not rewritten", func(t *testing.T) {
		for _, text := range []string{
			"env:\n  - name: SIGNING_KEY\n    value: |\n      value-fake-3c4d\n",
			"stringData:\n  password: |-\n    value-fake-3c4d\n",
			"stringData:\n  signing_secret: >2+ # folded\n    value-fake-3c4d\n",
			"stringData:\n  example.com/signing-key: |\n    value-fake-3c4d\n",
		} {
			refused := requireRefused(t, writeCaptureTree(t, map[string]string{"manager/job.yaml": text}), rules, "value-fake-3c4d")
			requireFindingAt(t, refused, "manager/job.yaml", 2)
		}
	})

	t.Run("a setting named as a credential loses its value, and no other name does", func(t *testing.T) {
		t.Parallel()
		natsSeed := "SU" + strings.Repeat("A2", 28)
		for _, row := range []struct{ in, want string }{
			{"ENVOY_TOKEN=" + "token-fake-1a2b\n", "ENVOY_TOKEN=<removed>\n"},
			{"ENVOY_API_TOKEN: token-fake-1a2b\n", "ENVOY_API_TOKEN: <removed>\n"},
			{"knobs:\n  foreign_secret: 1-fake-3c4d\n", "knobs:\n  foreign_secret: <removed>\n"},
			{"export WEBHOOK_SECRET='value fake 3c4d'\n", "export WEBHOOK_SECRET=<removed>\n"},
			{"{WEBHOOK_SECRET: value-fake-3c4d, user: capture}\n", "{WEBHOOK_SECRET: <removed>, user: capture}\n"},
			{`DB_PASSWORD="value fake 5e6f"` + "\n", "DB_PASSWORD=<removed>\n"},
			{"DB_PASSWORD: value-fake-5e6f\n", "DB_PASSWORD: <removed>\n"},
			{"+ 2026-12-12T07:06:10.782093123Z env SIGNING_KEY=key-fake-7a8b /work/bin/envoy listen\n", "+ 2026-12-12T07:06:10.782093123Z env SIGNING_KEY=<removed> /work/bin/envoy listen\n"},
			{"SIGNING_KEY: key-fake-7a8b\n", "SIGNING_KEY: <removed>\n"},
			{`{"script":"ENVOY_TOKEN=` + `token-fake-1a2b\nexec envoy"}`, `{"script":"ENVOY_TOKEN=<removed>\nexec envoy"}`},
			{`["ENVOY_TOKEN=` + `token-fake-1a2b","NATS_URLS=nats://127.0.0.1:14220"]`, `["ENVOY_TOKEN=<removed>","NATS_URLS=nats://127.0.0.1:14220"]`},
			{`{"script":"export DB_PASSWORD=\"x y\" && run"}`, `{"script":"export DB_PASSWORD=<removed> && run"}`},
			{`{"script":"ENVOY_TOKEN=\"token fake 1a2b\" exec envoy"}`, `{"script":"ENVOY_TOKEN=<removed> exec envoy"}`},
			{`{"script":"export password=\"pass fake 9e0f\" && run"}`, `{"script":"export password=<removed> && run"}`},
			{`{"name":"SIGNING_KEY","value":"key \"fake\" 7a8b"}`, `{"name":"SIGNING_KEY","value":"<removed>"}`},
			{`{"value":"value-fake-3c4d","name":"ENVOY_GITHUB_WEBHOOK_SECRET"}`, `{"value":"<removed>","name":"ENVOY_GITHUB_WEBHOOK_SECRET"}`},
			{"{\n  \"name\": \"DB_PASSWORD\",\n  \"value\": \"value fake 5e6f\"\n}", "{\n  \"name\": \"DB_PASSWORD\",\n  \"value\": \"<removed>\"\n}"},
			{`{"applied":"{\"name\":\"API_TOKEN\",\"value\":\"token \\\"fake\\\" 1a2b\"}"}`, `{"applied":"{\"name\":\"API_TOKEN\",\"value\":\"<removed>\"}"}`},
			{`{"applied":"{\"value\":\"value-fake-3c4d\",\n \"name\":\"WEBHOOK_SECRET\"}"}`, `{"applied":"{\"value\":\"<removed>\",\n \"name\":\"WEBHOOK_SECRET\"}"}`},
			{`{"a":"{\"b\":\"{\\\"name\\\":\\\"API_TOKEN\\\",\\\"value\\\":\\\"token-fake-1a2b\\\"}\"}"}`, `{"a":"{\"b\":\"{\\\"name\\\":\\\"API_TOKEN\\\",\\\"value\\\":\\\"<removed>\\\"}\"}"}`},
			{"env:\n  - name: WEBHOOK_SECRET\n    value: value fake, 3c4d\n", "env:\n  - name: WEBHOOK_SECRET\n    value: <removed>\n"},
			{"env:\n  - value: \"value fake 3c4d\"\n    name: WEBHOOK_SECRET\n", "env:\n  - value: <removed>\n    name: WEBHOOK_SECRET\n"},
			{"env:\n  - {name: WEBHOOK_SECRET, value: \"value fake, 3c4d\"}\n", "env:\n  - {name: WEBHOOK_SECRET, value: <removed>}\n"},
			{"env:\n  - {value: value-fake-3c4d, name: WEBHOOK_SECRET}\n", "env:\n  - {value: <removed>, name: WEBHOOK_SECRET}\n"},
			{`{"signing_secret":"value-fake-3c4d"}`, `{"signing_secret":"<removed>"}`},
			{`{"signingSecret" : "value-fake-3c4d"}`, `{"signingSecret" : "<removed>"}`},
			{`{"SLACK_BOT_TOKEN":"token-fake-1a2b"}`, `{"SLACK_BOT_TOKEN":"<removed>"}`},
			{`{"SIGNING_KEY":"key-fake-7a8b"}`, `{"SIGNING_KEY":"<removed>"}`},
			{`{"signing_key":"key-fake-7a8b"}`, `{"signing_key":"<removed>"}`},
			{`{"settings":"{\"db_password\":\"pass fake 9e0f\"}"}`, `{"settings":"{\"db_password\":\"<removed>\"}"}`},
			{`{"annotations":{"example.com/webhook-secret":"value-fake-3c4d"}}`, `{"annotations":{"example.com/webhook-secret":"<removed>"}}`},
			{"signing_secret: value-fake-3c4d\n", "signing_secret: <removed>\n"},
			{"envoy listen --webhook-secret value-fake-3c4d --port 1\n", "envoy listen --webhook-secret <removed> --port 1\n"},
			{"NATS_NKEY_SEED=value-fake-3c4d\n", "NATS_NKEY_SEED=<removed>\n"},
			{`[{"name":"NATS_NKEY_SEED","value":"value-fake-3c4d"}]`, `[{"name":"NATS_NKEY_SEED","value":"<removed>"}]`},
			{"env:\n  - name: NATS_NKEY_SEED\n    value: value-fake-3c4d\n", "env:\n  - name: NATS_NKEY_SEED\n    value: <removed>\n"},
			{"+ env PGPASSWORD=value-fake-3c4d psql\n", "+ env PGPASSWORD=<removed> psql\n"},
			{"[default]\naws_secret_access_key = value-fake-3c4d\n", "[default]\naws_secret_access_key = <removed>\n"},
			{"api_key=value-fake-3c4d\n", "api_key=<removed>\n"},
			{"db_pass: value-fake-3c4d\nmust_pass: true\n", "db_pass: <removed>\nmust_pass: true\n"},
			{`{"WEBHOOK_SECRET_B64":"value-fake-3c4d"}`, `{"WEBHOOK_SECRET_B64":"<removed>"}`},
			{`{"nkey":"` + natsSeed + `"}`, `{"nkey":"<removed>"}`},
			{"the seed " + natsSeed + " signs\n", "the seed <removed> signs\n"},
			{"envoy listen --api-key value-fake-3c4d --port 1\n", "envoy listen --api-key <removed> --port 1\n"},
			{"envoy listen --db-password=value,fake --port 1\n", "envoy listen --db-password=<removed> --port 1\n"},
			{"envoy listen --token_b64=value-fake-3c4d --port 1\n", "envoy listen --token_b64=<removed> --port 1\n"},
			{"GET /v1?at=1&key=value-fake-3c4d HTTP/1.1\n", "GET /v1?at=1&key=<removed> HTTP/1.1\n"},
			{`{"argv":["run","--password","value fake 3c4d","-v"]}`, `{"argv":["run","--password","<removed>","-v"]}`},
			{`{"applied":"{\"args\":[\"--api-key\", \"value-fake-3c4d\"]}"}`, `{"applied":"{\"args\":[\"--api-key\", \"<removed>\"]}"}`},
			{"args:\n  - --api-key\n  - value-fake-3c4d\n  - -v\n", "args:\n  - --api-key\n  - <removed>\n  - -v\n"},
			{"argv: [run, --password, \"value fake 3c4d\", -v]\n", "argv: [run, --password, <removed>, -v]\n"},
			{"GET /v1?at=1&aws_secret_access_key=value-fake-3c4d HTTP/1.1\n", "GET /v1?at=1&aws_secret_access_key=<removed> HTTP/1.1\n"},
		} {
			got, n := removeCredentials([]byte(row.in))
			if string(got) != row.want || n != 1 {
				t.Errorf("%q scrubs to %q with %d removed, want %q with 1", row.in, got, n, row.want)
			}
			if json.Valid([]byte(row.in)) && !json.Valid(got) {
				t.Errorf("%q is JSON, and its scrub %q is not", row.in, got)
			}
			if again, n := removeCredentials(got); string(again) != string(got) || n != 0 {
				t.Errorf("%q scrubs again to %q with %d removed, want it unchanged", got, again, n)
			}
		}
		for _, in := range []string{
			"token=relay-reply-9c0d\n",
			`{"token":"relay-reply-9c0d"}` + "\n",
			"dedupe_key: delivery-1\n",
			"ENVOY_TOKEN_FILE=/run/envoy/token\n",
			`["ENVOY_TOKEN=","NATS_URLS=nats://127.0.0.1:14220"]`,
			`["env A_TOKEN=","B=1"]`,
			`{"command":"env A_TOKEN=","exit":0}`,
			`["sh","-c","export password= ","run"]`,
			`{"command":"env password=","exit":0}`,
			`{"dedupe_key":"delivery-1"}`,
			`{"name":"ENVOY_TOKEN_FILE","value":"/run/envoy/token"}`,
			`{"name":"ENVOY_TOKEN","value":""}`,
			`[{"name":"ENVOY_TOKEN","valueFrom":{"secretKeyRef":{"name":"envoy","key":"listener"}}},{"name":"MODE","value":"capture"}]`,
			`[{"name":"MODE","value":"capture"},{"name":"ENVOY_TOKEN","valueFrom":{"secretKeyRef":{"name":"envoy","key":"listener"}}}]`,
			`{"secretName":"envoy","automountServiceAccountToken":false}`,
			"automountServiceAccountToken: false\nmust_pass: true\n",
			`{"name":"dedupe_key","value":"delivery-1"}`,
			"kv_key=session.load-1\n",
			`{"key":"listener","seed":"20261201"}`,
			"seed: 20261201\nPYTHONHASHSEED=0\n",
			"revoke_credential: load-session-00000001\n",
			"envoy_auth_total{credential=\"shared_token\"} 3\n",
			"Speculation_Store_Bypass:\tthread vulnerable\n",
			`["go","test","-run","TestToken","-v"]`,
			"envoy listen --token-file /run/envoy/token\n",
		} {
			if got, n := removeCredentials([]byte(in)); string(got) != in || n != 0 {
				t.Errorf("%q scrubs to %q with %d removed, want it unchanged", in, got, n)
			}
		}
	})
	t.Run("one rule names a credential in each form and in a run file", func(t *testing.T) {
		t.Parallel()
		names := []string{"NATS_NKEY_SEED", "APIKEY", "AUTHTOKEN", "api_key", "aws_secret_access_key", "authToken", "apiKey", "clientSecret", "dbPassword"}
		for _, word := range []string{"PASSWORD", "PASSWD", "PASS", "PWD", "TOKEN", "SECRET", "KEY"} {
			names = append(names, "DB"+word, "PG"+word, "EXAMPLE_"+word)
		}
		for _, word := range []string{"password", "passwd", "pass", "pwd", "token", "secret"} {
			names = append(names, "example_"+word)
		}
		for _, name := range names {
			for _, form := range []string{
				"%s=value-fake-3c4d\n",
				"%s = value-fake-3c4d\n",
				"%s: value-fake-3c4d\n",
				"export %s='value-fake-3c4d'\n",
				`{"%s":"value-fake-3c4d"}`,
				`["%s=value-fake-3c4d"]`,
				`{"script":"env %s=value-fake-3c4d run"}`,
				`{"name":"%s","value":"value-fake-3c4d"}`,
				`{"value":"value-fake-3c4d","name":"%s"}`,
				"env:\n  - name: %s\n    value: value-fake-3c4d\n",
				"env:\n  - {name: %s, value: value-fake-3c4d}\n",
				"run --%s value-fake-3c4d\n",
				"run --%s=value-fake-3c4d\n",
				`["--%s","value-fake-3c4d"]`,
				"http://127.0.0.1:1/?%s=value-fake-3c4d\n",
			} {
				in := fmt.Sprintf(form, name)
				got, n := removeCredentials([]byte(in))
				if bytes.Contains(got, []byte("value-fake-3c4d")) || n != 1 {
					t.Errorf("%q scrubs to %q with %d removed, want its value removed", in, got, n)
				}
				if json.Valid([]byte(in)) && !json.Valid(got) {
					t.Errorf("%q is JSON, and its scrub %q is not", in, got)
				}
			}
			rf := runTestFile(t, jobTestExternalRun)
			rf.ExternalTest.Env[name] = "value-fake-3c4d"
			if _, err := RenderJobManifest(jobTestOptions(runTestYAML(t, rf))); err == nil || !strings.Contains(err.Error(), "external_test.env "+name) {
				t.Errorf("the render of an external test's variable %s: %v, want a refusal naming it", name, err)
			}
		}
	})
}

// TestCaptureReturnsABadFlagsError: a flag the scrub does not know is an error Capture returns to
// its caller, never an exit of the process from inside the call, and it writes nothing to stdout.
func TestCaptureReturnsABadFlagsError(t *testing.T) {
	t.Parallel()
	var stdout bytes.Buffer
	err := Capture([]string{"scrub", "-no-such-flag"}, &stdout)
	if err == nil || !strings.Contains(err.Error(), "no-such-flag") {
		t.Fatalf("Capture with an unknown flag = %v, want the flag's error", err)
	}
	if stdout.Len() > 0 {
		t.Errorf("Capture with an unknown flag wrote to stdout:\n%s", stdout.String())
	}
}
