//go:build testhooks

package routes_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var createProofBindings = map[string][]map[string]string{
	"broker.withheld_secrets": {{"name": "=AUTO_TOKEN"}},
	"artifact_retirements":    {{"artifact_id": "named:retired"}},
	"going_request_posts":     {{"request_id": "answer:id"}},
	"going_request_sources":   {{"request_id": "answer:id"}},
	"workflow_task_defects": {
		{"issue_key": "path:key", "receipt": "answer:id"}, {"issue_key": "path:key", "receipt": "body:attempts.*.report.id"}, {"issue_key": "path:key", "receipt": "body:attempt.report.id"},
	},
	"workflow_task_pull_requests":        {{"issue_key": "path:key", "repo": "body:tasks.*.repository", "number": "body:tasks.*.pull_request"}},
	"workflow_plan_cancellation_answers": {{"plan_id": "path:id"}},
	"workflow_task_slots": {
		{"issue_key": "path:key", "task_key": "=default/+body:tasks.*.id"}, {"issue_key": "path:key", "task_key": "=default/+body:plan.tasks.*.id"},
		{"issue_key": "path:key", "task_key": "named:merger"}, {"issue_key": "path:key", "task_key": "named:retro"}, {"issue_key": "path:key", "task_key": "named:selected"},
	},
	"workflow_task_failure_rounds": {{"issue_key": "path:key", "reports": "answer:id"}, {"issue_key": "path:key", "reports": "body:attempts.*.report.id"}, {"issue_key": "path:key", "reports": "body:attempt.report.id"}},
	"workflow_task_ci_failures":    {{"issue_key": "path:key", "source": "path:run", "head": "body:commit", "check_id": "=build"}},
	"workflow_task_attempt_inputs": {
		{"issue_key": "path:key", "attempt": "body:attempts.*.id", "input_attempt": "body:attempts.*.inputs.0.attempt"}, {"issue_key": "path:key", "attempt": "answer:run", "input_attempt": "body:attempt.inputs.*.attempt"},
		{"issue_key": "path:key", "input_attempt": "named:input"},
	},
	"workflow_run_report_acceptances": {{"key_owner": "=alice", "request_key": "key:", "receipt_id": "answer:id"}},
	"going_run_grants":                {{"run_id": "answer:id", "login": "=alice"}},
	"word_questions":                  {{"text_key": "=define:+answer:id", "person": "=alice"}},
	"agent_read_tokens":               {{"id": "answer:id"}},
	"agent_tokens":                    {{"id": "answer:id"}},
	"architecture_snapshots": {
		{"project_key": "path:key", "commit": "answer:last_commit"},
		{"project_key": "path:key", "commit": "answer:items.*.last_commit"},
		{"project_key": "path:key", "commit": "answer:value.*.last_commit"},
	},
	"architecture_sources": {{"project_key": "path:key", "repo": "answer:repo"}},
	"spec_sources":         {{"project_key": "path:key", "repo": "answer:repo"}},
	"artifact_reviews": {
		{"artifact_id": "event artifact.approved:artifact_id", "version": "event artifact.approved:version"},
		{"id": "answer:id", "artifact_id": "path:id", "version": "answer:version"},
		{"id": "answer:reviews.*.id", "artifact_id": "answer:reviews.*.artifact_id", "version": "body:spec_version"},
		{"ask_id": "path:id", "artifact_id": "answer:approval.documents.*.artifact_id", "version": "answer:approval.documents.*.version"},
	},
	"artifact_versions": {
		{"artifact_id": "created artifacts:id", "number": "=1"},
		{"artifact_id": "answer:artifact.id", "number": "answer:version.number"},
		{"artifact_id": "answer:primary_artifact_id", "number": "=1"},
		{"artifact_id": "path:id", "number": "answer:version.number"},
		{"artifact_id": "path:id", "number": "answer:number"},
		{"artifact_id": "answer:anchor.artifact_id", "accepted_from": "path:id"},
		{"artifact_id": "event artifact.version:artifact_id", "number": "event artifact.version:version.number"},
	},
	"artifacts":     {{"id": "event artifact.version:artifact_id"}, {"issue_key": "answer:issue", "is_primary": "=true"}, {"id": "answer:artifact.id", "slug": "answer:artifact.slug"}, {"id": "answer:primary_artifact_id", "issue_key": "answer:key"}},
	"ask_followers": {{"ask_id": "created asks:id", "session_id": "body:actor.id"}, {"ask_id": "body:ask_id", "session_id": "body:actor.id"}, {"ask_id": "answer:ask_id", "session_id": "body:actor.id"}, {"ask_id": "answer:id", "session_id": "=" + apitest.TourSession}, {"ask_id": "created asks:id", "session_id": "=" + apitest.TourSession}, {"ask_id": "path:id", "session_id": "path:session_id"}},
	"ask_rewrites":  {{"ask_id": "path:id"}},
	"asks": {
		{"id": "answer:id"},
		{"id": "answer:ask.id"},
		{"id": "event ask.opened:id", "block_artifact_id": "event ask.opened:block_artifact.id", "block_id": "event ask.opened:block_id"},
	},
	"broadcasts":                           {{"id": "answer:id"}},
	"broker.launcher_credentials":          {{"record_id": "path:id", "id": "answer:credential_id", "operator": "=" + apitest.ContractApprover}, {"record_id": "path:id", "id": "answer:decided.credential_id", "operator": "=" + apitest.ContractApprover}},
	"broker.credential_request_dismissals": {{"record_id": "path:id", "dismissed_by": "=" + apitest.ContractApprover, "dismissed_at": "answer:dismissed_at"}},
	"check_result_retractions":             {{"result_id": "path:id"}},
	"check_result_supersessions":           {{"later_result_id": "path:id", "earlier_result_id": "body:supersedes"}},
	"check_results":                        {{"id": "answer:result.id", "check_issue_key": "path:key", "check_block_id": "body:check"}},
	"comment_deliveries": {
		{"comment_id": "answer:id", "target": "body:mentions.*.target", "attempt": "=1"}, {"comment_id": "path:id", "target": "event comment.delivery:target", "attempt": "event comment.delivery:attempt"},
		{"comment_id": "created comments:id", "target": "event comment.delivery:target", "attempt": "event comment.delivery:attempt"},
	},
	"comment_mentions": {
		{"comment_id": "answer:id", "target": "body:mentions.*.target"}, {"comment_id": "path:id", "target": "event comment.delivery:target"}, {"comment_id": "created comments:id", "target": "event comment.delivery:target"},
	},
	"comment_thread_follows": {{"comment_id": "path:id", "session_id": "path:session_id"}},
	"comments":               {{"id": "answer:id"}, {"id": "event comment.created:id", "issue_key": "event comment.created:issue_key"}},
	"components":             {{"project_key": "path:key", "snapshot_id": "created architecture_snapshots:id"}},
	"component_depends":      {{"project_key": "path:key", "from_id": "=keyed-import", "to_id": "=keyed-store"}},
	"core_outage_effects":    {{"project": "path:key", "item": "body:item", "effect": "body:effect"}},
	"core_outage_items":      {{"project": "path:key", "item": "body:item", "dispatch_issue": "answer:issue"}},
	"decision_keeps":         {{"artifact_id": "event decision.kept:artifact_id", "block_id": "path:block_id", "kept_by": "=alice"}},
	"definitions":            {{"id": "answer:id", "ask_id": "body:ask_id"}},
	"delivery_intents": {
		{"post_id": "answer:id", "target": "body:mentions.*.target", "event_id": "event comment.created:#id"}, {"post_id": "path:id", "attempt": "answer:attempt"}, {"post_id": "answer:id", "attempt": "=1"},
		{"post_id": "created messages:id", "attempt": "=1"}, {"post_id": "created comments:id", "attempt": "=1"}, {"post_id": "path:id", "event_id": "event comment.edited:#id", "target": "created comment_mentions:target"},
	},
	"deploys": {{"id": "answer:id"}, {"id": "answer:deploy.id"}},
	"doc_updates": {
		{"artifact_id": "created artifacts:id", "version": "next:"},
		{"artifact_id": "path:id", "version": "answer:head"},
		{"artifact_id": "answer:anchor.artifact_id", "version": "next:"},
		{"artifact_id": "event artifact.version:artifact_id", "version": "next:"},
		{"artifact_id": "event suggestion.rejected:anchor.artifact_id", "version": "next:"},
		{"artifact_id": "event comment.edited:anchor.artifact_id", "version": "next:"},
	},
	"event_write_ids": {{"issue_key": "path:key", "write_id": "event issue.updated:write_id", "event_id": "event issue.updated:#id"}, {"issue_key": "path:key", "write_id": "event issue.closed:write_id", "event_id": "event issue.closed:#id"}},
	"events": {
		{"id": "answer:write_recipients.event_ids.*", "issue_key": "path:key"},
		{"id": "answer:write_recipients.event_ids.*", "artifact_id": "path:id"},
		{"id": "answer:event_id", "issue_key": "path:key"},
	},
	"going_requests":  {{"id": "answer:id"}},
	"going_run_steps": {{"run_id": "path:id", "kind": "=person"}},
	"going_runs":      {{"id": "answer:id"}},
	"graph_tuples": {
		{"from_kind": "=check", "from_id": "created graph_nodes:id", "kind": "=serves", "to_kind": "=requirement", "to_id": "within:ops", "asserted": "=true"},
		{"from_kind": "=check", "from_id": "within:ops", "kind": "=serves", "to_kind": "=requirement", "to_id": "within:ops", "asserted": "=true"},
		{"from_kind": "=artifact", "from_id": "named:document", "kind": "=moved_to", "to_kind": "=lens", "to_id": "created graph_nodes:id", "asserted": "=true"},
		{"from_kind": "=lens", "from_id": "created graph_nodes:id", "kind": "=has_kind", "to_kind": "=lens_kind", "to_id": "=pre-mortem", "asserted": "=true"},
		{"from_kind": "=risk", "from_id": "created graph_nodes:id", "kind": "=prevented_by", "to_kind": "=block", "to_id": "within:prevented_by", "asserted": "=true"},
		{"from_kind": "=lens", "from_id": "answer:id", "kind": "=has_kind", "to_kind": "=lens_kind", "to_id": "body:kind", "asserted": "=true"},
		{"from_kind": "=block", "from_id": "named:block", "kind": "=kept_by", "to_kind": "=person", "to_id": "=alice", "asserted": "=true"},
		{"from_kind": "=block", "from_id": "named:block", "kind": "=kept_text_sum", "to_kind": "=value", "to_id": "body:text_sha256", "asserted": "=true"},
		{"from_kind": "named:from kind", "from_id": "named:from", "kind": "body:kind", "to_kind": "named:to kind", "to_id": "named:to", "asserted": "=true"},
		{"from_kind": "named:from kind", "from_id": "named:from", "kind": "body:kind", "to_kind": "named:to kind", "to_id": "named:retracted", "asserted": "=false"},
	},
	"handoffs":                {{"id": "answer:id", "issue_key": "path:key"}, {"id": "answer:handoff_id", "issue_key": "path:key"}},
	"design_gates":            {{"issue": "path:key", "step": "body:design_gates.*.step", "artifact_id": "body:design_gates.*.artifact_id"}},
	"issue_component_members": {{"issue_key": "answer:key", "component_id": "body:components.ids.*"}, {"issue_key": "path:key", "component_id": "body:components.ids.*"}, {"issue_key": "named:item", "component_id": "named:target"}},
	"issue_external_links":    {{"issue_key": "path:key", "url": "body:external_links.*.url"}, {"issue_key": "answer:key", "url": "answer:external_links.*.url"}, {"issue_key": "named:item", "url": "named:target"}},
	"issue_links": {
		{"issue_key": "answer:key", "kind": "=blocked_by", "target_key": "body:needs.*"}, {"issue_key": "path:key", "kind": "=blocked_by", "target_key": "body:needs.*"}, {"issue_key": "path:key", "kind": "=blocked_by", "target_key": "body:needs_add.*"},
		{"issue_key": "named:item", "kind": "=blocked_by", "target_key": "named:target"},
	},
	"issue_role_holders": {
		{"issue_key": "path:key", "role": "=implementer", "session": "named:implementer"},
		{"issue_key": "path:key", "role": "=tester", "session": "named:tester"},
	},
	"issue_role_session_holders": {{"issue_key": "path:key", "role": "body:holders.*.role", "session": "body:holders.*.session"}},
	"issues":                     {{"key": "answer:key"}, {"key": "answer:issue"}},
	"legion_fences":              {{"project_key": "path:key", "epoch": "body:epoch"}},
	"message_deliveries":         {{"message_id": "answer:id", "attempt": "=1"}, {"message_id": "created messages:id", "attempt": "=1"}, {"message_id": "path:id", "attempt": "answer:attempt"}},
	"messages":                   {{"id": "created ask_rewrites:question_message"}, {"id": "answer:id"}, {"id": "answer:recipients.*.message.id", "broadcast_id": "answer:id"}, {"id": "event message.created:id", "target": "event message.created:target"}, {"id": "event message.created:id", "issue_key": "path:key", "body": "body:reason"}},
	"post_body_history":          {{"comment_id": "path:id", "body": "prior:body"}, {"message_id": "path:id", "body": "prior:body"}},
	"priority_nodes":             {{"id": "answer:id"}},
	"project_access":             {{"project_key": "path:key", "principal": "path:email", "principal_kind": "=person"}},
	"project_controllers":        {{"project_key": "path:key", "session": "body:session", "status_session": "body:session", "publication_revision": "body:revision"}, {"project_key": "path:key", "status_session": "body:status_session", "publication_revision": "body:revision"}},
	"projects":                   {{"key": "answer:key"}},
	"push_subscriptions":         {{"endpoint": "body:endpoint", "endpoint_id": "answer:id"}},
	"search_opened_hits":         {{"search_id": "path:id", "kind": "body:kind", "item_id": "body:id", "rank": "body:rank"}},
	"spec_check_results":         {{"id": "answer:id", "project_key": "path:key"}},
	"workflow_nodes": {
		{"kind": "=step", "id": "path:id"},
		{"kind": "=plan", "id": "path:id"},
		{"kind": "=plan", "id": "answer:plan_id"},
		{"kind": "named:kind", "id": "named:attestation"},
		{"kind": "=attestation_run", "id": "named:run"},
	},
	"workflow_people_waits": {
		{"issue_key": "path:key", "id": "body:person_wait.id", "ask_id": "body:person_wait.ask_id", "declaration_event": "event workflow.wait.declared:#id"},
		{"issue_key": "path:key", "id": "path:id", "ask_id": "body:ask_id", "declaration_event": "event workflow.wait.declared:#id"},
	},
	"workflow_run_launches": {{"issue_key": "path:key", "run_id": "body:attempts.*.id", "session": "body:attempts.*.launches.0.session"}, {"issue_key": "path:key", "run_id": "answer:run", "launch": "body:attempt.launches.*.number", "session": "body:attempt.launches.*.session"}},
	"workflow_run_reports":  {{"id": "body:attempts.*.report.id", "run_id": "body:attempts.*.id"}, {"id": "body:attempt.report.id", "run_id": "body:attempt.id"}, {"id": "answer:id", "run_id": "path:run", "launch": "body:launch"}},
	"workflow_task_attempts": {
		{"issue_key": "path:key", "id": "body:attempts.*.id", "plan_id": "answer:plan_id"},
		{"issue_key": "path:key", "id": "answer:run", "plan_id": "body:plan_id"},
		{"issue_key": "path:key", "plan_id": "path:id", "task_key": "named:repaired"},
		{"issue_key": "path:key", "plan_id": "named:plan", "task_key": "named:repaired"},
		{"issue_key": "path:key", "plan_id": "answer:plan_id", "task_key": "named:repaired"},
		{"issue_key": "path:key", "plan_id": "body:plan_id", "task_key": "named:repaired"},
	},
	"workflow_task_import_continuations": {{"issue_key": "path:key", "run_id": "answer:run"}},
	"workflow_task_imports":              {{"issue_key": "path:key", "import_id": "body:import_id"}, {"issue_key": "path:key", "import_id": "answer:import_id", "plan_id": "answer:plan_id"}},
	"workflow_task_waits":                {{"issue_key": "path:key", "id": "path:id", "attempt": "body:task_wait.attempt", "launch": "body:task_wait.launch"}},
}

type createProofWrite struct {
	path         map[string]string
	body, answer any
	prior        createProofPrior
	created      []createProofRow
	events       []createProofEvent
}

type createProofPrior struct {
	body  string
	heads map[string]int
	names map[string]string
	key   string
}

func createProofAttestationNames(t *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) map[string]string {
	t.Helper()
	kind, parts := "attestation", []string{"key", "generation", "task", "attester", "place"}
	if request.Path["number"] != "" {
		kind, parts = "pull_request_attestation", append(parts, "owner", "repo", "number")
	}
	for index, part := range parts {
		parts[index] = request.Path[part]
	}
	body, id := createProofObject(t, request.Body), strings.Join(parts, "/")
	return map[string]string{"kind": kind, "attestation": id, "run": id + "/" + createProofText(body["attempt"]) + "/" + createProofText(body["entry"])}
}

func createProofReadPrior(t *testing.T, database *store.Store, request testserver.TourRequest, rows []createProofRow) createProofPrior {
	t.Helper()
	prior := createProofPrior{heads: map[string]int{}}
	for _, row := range rows {
		if row.Table == "doc_updates" {
			artifact := createProofText(row.Body["artifact_id"])
			prior.heads[artifact] = max(prior.heads[artifact], int(row.Body["version"].(float64)))
		}
	}
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce((select body from comments where id::text = $1), (select body from messages where id::text = $1), '')`,
		request.Path["id"]).Scan(&prior.body); err != nil {
		t.Fatal(err)
	}
	return prior
}

func createProofReadWrite(t *testing.T, request testserver.TourRequest, answer []byte, prior createProofPrior, created []createProofRow, committed []createProofEvent) createProofWrite {
	t.Helper()
	write := createProofWrite{path: request.Path, prior: prior, created: created, events: committed}
	body, err := json.Marshal(request.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &write.body); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(answer, &write.answer); err != nil {
		t.Fatal(err)
	}
	return write
}

func (write createProofWrite) bind(t *testing.T, row createProofRow) map[string]string {
	t.Helper()
	if row.Table == "graph_nodes" {
		return write.bindNode(t, row)
	}
	events := append([]createProofEvent{{}}, write.events...)
	elements := max(createProofLongest(write.answer), createProofLongest(write.body), 1)
	for _, rule := range createProofBindings[row.Table] {
		for _, event := range events {
			for element := range elements {
				if write.Matches(row, rule, event, strconv.Itoa(element)) {
					return rule
				}
			}
		}
	}
	return nil
}

func (write createProofWrite) Matches(row createProofRow, rule map[string]string, event createProofEvent, element string) bool {
	for column, source := range rule {
		stored := row.Body[column]
		if list, ok := stored.([]any); ok && len(list) == 1 {
			stored = list[0]
		}
		if stored == nil || !slices.ContainsFunc(write.Values(row, source, event, element), func(value string) bool {
			return createProofSame(value, createProofText(stored))
		}) {
			return false
		}
	}
	return true
}

func createProofSame(value, stored string) bool {
	if value == stored {
		return true
	}
	at, valueErr := time.Parse(time.RFC3339Nano, value)
	kept, storedErr := time.Parse(time.RFC3339Nano, stored)
	return valueErr == nil && storedErr == nil && at.Equal(kept)
}

func createProofLeaves(value any) []string {
	switch item := value.(type) {
	case []any:
		var leaves []string
		for _, child := range item {
			leaves = append(leaves, createProofLeaves(child)...)
		}
		return leaves
	case map[string]any:
		var leaves []string
		for child := range maps.Values(item) {
			leaves = append(leaves, createProofLeaves(child)...)
		}
		return leaves
	case string:
		return []string{item}
	}
	return nil
}

func (write createProofWrite) Values(row createProofRow, source string, event createProofEvent, element string) []string {
	if literal, ok := strings.CutPrefix(source, "="); ok {
		literal, rest, joined := strings.Cut(literal, "+")
		if !joined {
			return []string{literal}
		}
		values := write.Values(row, rest, event, element)
		for index := range values {
			values[index] = literal + values[index]
		}
		return values
	}
	kind, path, _ := strings.Cut(source, ":")
	path = strings.ReplaceAll(path, "*", element)
	member := func(document any) []string {
		if value, present := createProofJSONPath(document, path); present && value != nil {
			return []string{createProofText(value)}
		}
		return nil
	}
	switch kind {
	case "path":
		return []string{write.path[path]}
	case "body":
		return member(write.body)
	case "within":
		named, _ := createProofJSONPath(write.body, path)
		values := createProofLeaves(named)
		for _, value := range values {
			if _, id, parsed := createProofAddress(value); parsed {
				values = append(values, id)
			}
		}
		return values
	case "answer":
		return member(write.answer)
	case "key":
		return []string{write.prior.key}
	case "named":
		if name, given := write.prior.names[path]; given {
			return []string{name}
		}
		return nil
	case "prior":
		return []string{write.prior.body}
	case "next":
		artifact := createProofText(row.Body["artifact_id"])
		var versions []string
		for _, other := range write.created {
			if other.Table == row.Table && createProofText(other.Body["artifact_id"]) == artifact {
				versions = append(versions, strconv.Itoa(write.prior.heads[artifact]+len(versions)+1))
			}
		}
		return versions
	}
	if table, ok := strings.CutPrefix(kind, "created "); ok {
		var values []string
		for _, other := range write.created {
			if other.Table == table && other.Body[path] != nil {
				values = append(values, createProofText(other.Body[path]))
			}
		}
		return values
	}
	if event.Type == "" || kind != "event "+event.Type {
		return nil
	}
	if path == "#id" {
		return []string{strconv.FormatInt(event.ID, 10)}
	}
	var payload any
	if json.Unmarshal(event.Payload, &payload) != nil {
		return nil
	}
	return member(payload)
}

func createProofLongest(value any) int {
	longest := 0
	switch item := value.(type) {
	case []any:
		longest = len(item)
		for _, child := range item {
			longest = max(longest, createProofLongest(child))
		}
	case map[string]any:
		for child := range maps.Values(item) {
			longest = max(longest, createProofLongest(child))
		}
	}
	return longest
}

func (write createProofWrite) bindNode(t *testing.T, row createProofRow) map[string]string {
	t.Helper()
	kind, id := createProofText(row.Body["kind"]), createProofText(row.Body["id"])
	if kind != graphstore.KindPerson && kind != graphstore.KindSession {
		if createProofAddresses(write.answer, kind, id) {
			return map[string]string{"kind": "answer address", "id": "answer address"}
		}
		return nil
	}
	for _, item := range write.created {
		if item.Table != "graph_nodes" || !createProofAddresses(write.answer, createProofText(item.Body["kind"]), createProofText(item.Body["id"])) {
			continue
		}
		var actor model.Actor
		raw, err := json.Marshal(item.Body["made_by"])
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &actor); err != nil {
			t.Fatal(err)
		}
		if authorKind, authorID, ok := graphstore.AuthorOf(actor); ok && authorKind == kind && authorID == id {
			return map[string]string{"kind": "created graph_nodes:made_by", "id": "created graph_nodes:made_by"}
		}
	}
	return nil
}

// createProofAddress reads the kind and the id that an address names. The address of a requirement or check node names no
// issue, so text.ParseRef does not read it.
func createProofAddress(address string) (kind, id string, parsed bool) {
	if node, dispatch := strings.CutPrefix(address, "dispatch://"); dispatch {
		if kind, id, parsed = strings.Cut(node, "/"); parsed && graphstore.IsConversationKind(kind) {
			return kind, id, true
		}
	}
	ref, parsed := text.ParseRef(address, text.Origins{})
	if !parsed {
		return "", "", false
	}
	return ref.Kind, text.TargetID(ref), true
}

func createProofAddresses(value any, kind, id string) bool {
	switch item := value.(type) {
	case []any:
		return slices.ContainsFunc(item, func(child any) bool { return createProofAddresses(child, kind, id) })
	case map[string]any:
		for child := range maps.Values(item) {
			if createProofAddresses(child, kind, id) {
				return true
			}
		}
	case string:
		addressed, target, parsed := createProofAddress(item)
		return parsed && addressed == kind && target == id
	}
	return false
}
