package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	push        = "github.event_name == 'push'"
	provider    = directory + "aws-provider.yaml"
	familyQueue = "${{ github.event_name == 'push' && format('release-production-{0}-{1}', inputs.family, inputs.worker_source) || format('release-test-{0}-{1}', github.run_id, inputs.family) }}"
	planQueue   = "${{ github.event_name == 'push' && 'release-production' || format('release-plan-{0}', github.run_id) }}"
)

type edge struct{ caller, callee, family string }

// Enumerate the direct edges once. A workflow-qualified alias, another job
// calling the same signer or an inherited secret would change this boundary.
var calls = map[edge]string{
	{release, ordered, "worker"}:    "release",
	{release, ordered, "listener"}:  "envoy_release",
	{release, ordered, "infra"}:     "infra_release",
	{release, infra, "nats"}:        "nats_publish",
	{ordered, worker, "worker"}:     "publish",
	{ordered, listener, "listener"}: "envoy_publish",
	{ordered, infra, "infra"}:       "infra_publish",
	{provider, infra, "provider"}:   "publish",
}

var imageJobs = []string{"envoy_image_build", "merge_window_docker", "intake_receiver_docker"}
var independent = slices.Concat(imageJobs, []string{"nats_hub_build", "loadtest_image_build", "worker_source"})

func object(v any) mapping { m, _ := v.(mapping); return m }
func text(v any) string    { s, _ := v.(string); return s }
func list(v any) []any     { s, _ := v.([]any); return s }
func queue(group string) mapping {
	return mapping{"group": group, "cancel-in-progress": false, "queue": "max"}
}

var token = regexp.MustCompile(`(?i)\bsecrets\s*(?:\.\s*github_token\b|\[\s*['"]github_token['"]\s*\])`)
var otherSecrets = regexp.MustCompile(`(?i)(?:^|[^\w./-])secrets\s*(?:\.|\[|\)|\}\})`)
var callerInput = regexp.MustCompile(`(?i)\$\{\{[^}]*\binputs\b`)

func hasSecret(v any) bool {
	return containsText(v, func(s string) bool { return otherSecrets.MatchString(token.ReplaceAllString(s, "")) })
}

func containsText(v any, match func(string) bool) bool {
	switch x := v.(type) {
	case string:
		return match(x)
	case mapping:
		for key, item := range x {
			if match(key) || containsText(item, match) {
				return true
			}
		}
	case []any:
		for _, item := range x {
			if containsText(item, match) {
				return true
			}
		}
	}
	return false
}

// The shared credential checker checks every command, checkout, and token.
// This pass also checks which jobs are allowed to pass artifacts and authority.
func checkWorkflows() error {
	files, err := filepath.Glob(directory + "*.y*ml")
	if err != nil {
		return err
	}
	var failures []error
	seen := map[string]bool{}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		var root yaml.Node
		if err := yaml.Unmarshal(data, &root); err != nil {
			return fmt.Errorf("%s is not valid YAML: %w", name, err)
		}
		var doc mapping
		if err := root.Decode(&doc); err != nil {
			return fmt.Errorf("%s is not valid YAML: %w", name, err)
		}
		seen[name] = true
		jobs := object(doc["jobs"])
		report := func(job, message string) {
			line := 1
			if job != "" {
				line = jobLine(&root, job)
				message = "job '" + job + "' " + message
			}
			failures = append(failures, fmt.Errorf("::error::%s:%d: %s", name, line, message))
		}
		switch name {
		case release:
			if doc["run-name"] != `${{ github.event_name == 'workflow_dispatch' && format('Release Packages [{0}] {1} (test)', inputs.publish_test_images || 'none', inputs.request_id || '-') || '' }}` {
				report("", "the release title must bind the test image choice separately from the request ID")
			}
			manual := mapping{"inputs": mapping{"request_id": mapping{"type": "string"}, "publish_test_images": mapping{"type": "choice", "options": []any{"none", "worker", "listener", "all"}, "default": "none"}}}
			if !reflect.DeepEqual(object(doc["on"])["workflow_dispatch"], manual) {
				report("", "workflow_dispatch must accept the string request_id and opt-in test image selection")
			}
			if doc["name"] != "Release Packages" || !reflect.DeepEqual(doc["permissions"], mapping{}) {
				report("", "Release Packages must grant permissions only on its jobs")
			}
			if _, ok := doc["concurrency"]; ok {
				report("", "only release-ordered.yaml may hold the release queue")
			}
			for _, job := range independent {
				build := object(jobs[job])
				checkBuild(job, build, doc, report)
				if _, ok := build["needs"]; ok {
					report(job, "must run independently with no needs")
				}
			}
		case ordered:
			on := object(doc["on"])
			call := object(on["workflow_call"])
			if len(on) != 1 || call == nil {
				report("", "producer may only declare these triggers: workflow_call")
			}
			if !reflect.DeepEqual(call["secrets"], mapping{"PRIVATE_NAME_TERMS": mapping{"required": false}, "DEPLOY_KEY": mapping{"required": false}}) {
				report("", "the ordered workflow must declare exactly its named release secrets as optional")
			}
			if !reflect.DeepEqual(call["inputs"], mapping{"family": mapping{"required": true, "type": "string"}, "worker_source": mapping{"type": "string"}}) {
				report("", "the ordered workflow must accept only its required family and worker source key")
			}
			if !reflect.DeepEqual(doc["concurrency"], queue(familyQueue)) {
				report("", "concurrency must use the family key for production and manual releases with cancel-in-progress: false and queue: max")
			}
			if !reflect.DeepEqual(object(jobs["plan_legion"])["concurrency"], queue(planQueue)) {
				report("", "worker planning must share the production queue")
			}
			checkBuild("worker_image", object(jobs["worker_image"]), doc, report)
		case listener:
			checkIntent(jobs, report)
		case worker:
			checkFreshness(doc, jobs, report)
		}
		for e, id := range calls {
			if e.caller == name {
				e.check(id, object(jobs[id]), report)
			}
		}
		for id, value := range jobs {
			job := object(value)
			if (name == listener || name == worker || name == infra) && id != "publish_test_images" {
				if _, ok := job["concurrency"]; ok {
					report(id, "signer must not take another queue slot")
				}
			}
			call, _, _ := strings.Cut(strings.ToLower(text(job["uses"])), "@")
			if call == "" && (name != release || slices.Contains(independent, id)) {
				continue
			}
			allowed := false
			for e, expected := range calls {
				if name == e.caller && expected == id {
					allowed = true
					break
				}
			}
			if allowed {
				continue
			}
			switch {
			case strings.HasSuffix(call, "/"+ordered):
				report(id, "must call the ordered workflow only from release.yaml's release family jobs")
			case strings.HasSuffix(call, "/"+worker) || strings.HasSuffix(call, "/"+listener) || strings.HasSuffix(call, "/"+infra):
				report(id, "must call the signer from its production workflow")
			case name == release || name == ordered:
				report(id, "is not an allowed reusable call in "+filepath.Base(name))
			}
		}
	}
	for _, name := range []string{release, ordered, listener, infra, worker} {
		if !seen[name] {
			failures = append(failures, fmt.Errorf("%s is missing", name))
		}
	}
	return errors.Join(failures...)
}

func jobLine(root *yaml.Node, job string) int {
	for _, key := range []string{"jobs", job} {
		if root.Kind == yaml.DocumentNode {
			root = root.Content[0]
		}
		for i := 0; i+1 < len(root.Content); i += 2 {
			if root.Content[i].Value == key {
				if key == job {
					return root.Content[i].Line
				}
				root = root.Content[i+1]
				break
			}
		}
	}
	return 1
}

type diagnostic func(job, message string)

func checkBuild(id string, j, doc mapping, report diagnostic) {
	if !reflect.DeepEqual(j["permissions"], mapping{"contents": "read"}) {
		report(id, "must grant contents: read only")
	}
	if _, ok := j["concurrency"]; ok {
		report(id, "must not hold a concurrency slot of its own")
	}
	if hasSecret(j) || hasSecret(doc["env"]) {
		report(id, "may hold no secret but GITHUB_TOKEN")
	}
	for _, name := range []string{"environment", "uses", "secrets", "continue-on-error"} {
		if _, ok := j[name]; ok {
			report(id, "must not set "+name)
		}
	}
	steps := list(j["steps"])
	var last mapping
	if len(steps) > 0 {
		last = object(steps[len(steps)-1])
	}
	if strings.TrimSpace(text(last["run"])) != ".github/scripts/release-push.sh no-credential" || last["if"] != nil || last["continue-on-error"] != nil || last["uses"] != nil {
		report(id, "is a release build, so its last step must be the tripwire")
	}
	for _, s := range []any{last["shell"], object(object(j["defaults"])["run"])["shell"], object(object(doc["defaults"])["run"])["shell"]} {
		if s == nil {
			continue
		}
		if cmd := strings.Fields(text(s)); len(cmd) == 0 || cmd[0] != "bash" && cmd[0] != "sh" {
			report(id, "tripwire requires bash or sh")
		}
		break
	}
}

func (e edge) check(id string, j mapping, report diagnostic) {
	if j["uses"] != "./"+e.callee {
		report(id, "must call ./"+e.callee+" directly")
	}
	permissions := mapping{"contents": "write", "packages": "write", "attestations": "write", "id-token": "write"}
	label, rule := e.family, "call the signer from its production workflow"
	if e.callee == ordered || e.callee == listener {
		permissions["actions"] = "read"
		label = "Listener"
	}
	if e.callee == ordered {
		label, rule = "ordered", "call the ordered workflow"
	}
	if !reflect.DeepEqual(j["permissions"], permissions) {
		report(id, "must "+rule+" with only its allowed scopes")
	}
	var secrets mapping
	if e.family == "worker" || e.family == "listener" {
		secrets = mapping{"PRIVATE_NAME_TERMS": "${{ secrets.PRIVATE_NAME_TERMS }}"}
	}
	if e.family == "listener" {
		secrets["DEPLOY_KEY"] = "${{ secrets.DEPLOY_KEY }}"
	}
	if _, exists := j["secrets"]; secrets == nil {
		if exists {
			report(id, "must pass no release secrets")
		}
	} else if !reflect.DeepEqual(j["secrets"], secrets) {
		report(id, "must pass exactly the "+label+" release secrets by name")
	}
	for key, value := range j {
		if key != "secrets" && (hasSecret(key) || hasSecret(value)) {
			report(id, "may only forward release secrets via its secrets mapping")
		}
	}
	if e.caller == ordered {
		if !reflect.DeepEqual(j["concurrency"], queue("release-production")) {
			report(id, "must enter the production queue before publishing and retain pending releases")
		}
		requireTerms(id, j, report, push, "inputs.family == '"+e.family+"'")
		return
	}
	if _, ok := j["concurrency"]; ok {
		report(id, "must not take another queue slot")
	}
	if e.caller != release {
		return
	}
	for key := range j {
		switch key {
		case "name", "if", "needs", "uses", "cache-mode", "secrets", "permissions", "with":
		default:
			report(id, "may only configure the reusable call")
		}
	}
	var needs []string
	terms := []string{"always()", "!cancelled()", push}
	switch e.family {
	case "worker":
		needs = []string{"worker_source"}
		terms = terms[:2]
	case "listener":
		needs = imageJobs
	case "infra":
		terms = terms[2:]
	case "nats":
		needs = []string{"nats_hub_build"}
	}
	for _, dep := range needs {
		terms = append(terms, "needs."+dep+".result == 'success'")
	}
	if e.family == "worker" {
		terms = append(terms, "needs.worker_source.outputs.source != ''")
	}
	got := asList(j["needs"])
	if len(needs) == 0 {
		if _, ok := j["needs"]; ok {
			report(id, "must have no needs")
		}
	} else if !sameSet(got, needs) {
		report(id, "must need "+strings.Join(needs, ", ")+" only")
	}
	if !sameSet(conjuncts(text(j["if"])), terms) {
		report(id, "must use only these conditions: "+strings.Join(terms, " and "))
	}
	if e.family == "nats" {
		if !reflect.DeepEqual(j["with"], mapping{"nats_digest": "${{ needs.nats_hub_build.outputs.digest }}"}) {
			report(id, "must pass only the nats_hub_build digest")
		}
		return
	}
	if j["cache-mode"] != "write" {
		report(id, "must call the ordered workflow with cache-mode: write")
	}
	input := mapping{"family": e.family}
	if e.family == "worker" {
		input["worker_source"] = "${{ needs.worker_source.outputs.source }}"
	}
	if !reflect.DeepEqual(j["with"], input) {
		report(id, "must pass family: "+e.family+" and only its required inputs")
	}
}

func asList(v any) []string {
	if s, ok := v.(string); ok {
		return []string{s}
	}
	var result []string
	for _, s := range list(v) {
		result = append(result, text(s))
	}
	return result
}

func sameSet(actual, want []string) bool {
	if len(actual) != len(want) {
		return false
	}
	for _, s := range want {
		if !slices.Contains(actual, s) {
			return false
		}
	}
	return true
}

func checkIntent(jobs mapping, report diagnostic) {
	reader := object(jobs["test_intent"])
	if !reflect.DeepEqual(reader["permissions"], mapping{"actions": "read"}) || reader["environment"] != nil || hasSecret(reader) {
		report("test_intent", "may only read the run artifacts")
	}
	requireTerms("test_intent", reader, report, "github.event.workflow_run.path == '"+release+"'", "github.event.workflow_run.conclusion == 'success'", "github.event.workflow_run.head_repository.full_name == github.repository", "github.event.workflow_run.head_branch != github.event.repository.default_branch", "github.event.workflow_run.event == 'workflow_dispatch'")
	publish := object(jobs["publish_test_images"])
	if !slices.Equal(asList(publish["needs"]), []string{"test_intent"}) {
		report("publish_test_images", "must wait for the requested image selection")
	}
	requireTerms("publish_test_images", publish, report, "needs.test_intent.result == 'success'", "(needs.test_intent.outputs.selection == 'worker' || needs.test_intent.outputs.selection == 'listener' || needs.test_intent.outputs.selection == 'all')")
}

func checkFreshness(doc, jobs mapping, report diagnostic) {
	proof := object(jobs["freshness"])
	checkBuild("freshness", proof, doc, report)
	if containsText(proof, callerInput.MatchString) {
		report("freshness", "must not trust the caller's build inputs")
	}
	if proof["cache-mode"] != "none" || object(proof["outputs"])["tip"] != "${{ steps.proof.outputs.tip }}" || proof["needs"] != nil {
		report("freshness", "must derive its own source proof without restored state")
	}
	steps := list(proof["steps"])
	if len(steps) != 4 {
		report("freshness", "must not import artifacts or build outputs")
	} else {
		checkout := object(steps[0])
		options := object(checkout["with"])
		if !strings.HasPrefix(text(checkout["uses"]), "actions/checkout@") || options["ref"] != "${{ github.sha }}" ||
			options["fetch-depth"] != 0 || options["persist-credentials"] != false {
			report("freshness", "must use the immutable run source with full history")
		}
		if !reflect.DeepEqual(steps[1], mapping{"uses": "./.github/actions/setup-worker-release"}) ||
			!reflect.DeepEqual(steps[2], mapping{"id": "proof", "shell": "bash", "run": `worker-release proof "$GITHUB_SHA" >> "$GITHUB_OUTPUT"`}) {
			report("freshness", "must derive the checked main tip from worker source ancestry")
		}
	}
	publish := object(jobs["publish"])
	bound := false
	for _, v := range list(publish["steps"]) {
		s := object(v)
		if s["id"] == "source" {
			bound = object(s["env"])["CHECKED_TIP"] == "${{ needs.freshness.outputs.tip }}"
		}
		if strings.Contains(text(s["run"]), "worker-release ") {
			report("publish", "must not run the build planner with signing permissions")
		}
	}
	if !bound || !slices.Equal(asList(publish["needs"]), []string{"freshness"}) {
		report("publish", "must require the read-only source proof")
	}
}

func requireTerms(id string, j mapping, report diagnostic, required ...string) {
	terms := conjuncts(text(j["if"]))
	if len(terms) == 0 {
		report(id, "must use a conjunction for its event condition")
		return
	}
	for _, s := range required {
		if !slices.Contains(terms, s) {
			report(id, "top-level condition lacks "+s)
		}
	}
}

// Reject a top-level alternative even when one arm has every required check.
func conjuncts(raw string) []string {
	if strings.Contains(raw, "${{") {
		if !strings.HasPrefix(raw, "${{") || !strings.HasSuffix(raw, "}}") {
			return nil
		}
		raw = raw[3 : len(raw)-2]
		if strings.Contains(raw, "${{") || strings.Contains(raw, "}}") {
			return nil
		}
	}
	var result []string
	start, depth, quoted := 0, 0, false
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\'' {
			quoted = !quoted
			continue
		}
		if quoted {
			continue
		}
		switch raw[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return nil
			}
		}
		if depth != 0 {
			continue
		}
		if strings.HasPrefix(raw[i:], "||") {
			return nil
		}
		if strings.HasPrefix(raw[i:], "&&") {
			result = append(result, strings.Join(strings.Fields(raw[start:i]), " "))
			i++
			start = i + 1
		}
	}
	if depth != 0 || quoted {
		return nil
	}
	return append(result, strings.Join(strings.Fields(raw[start:]), " "))
}
