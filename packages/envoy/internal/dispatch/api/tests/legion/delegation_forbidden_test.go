//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func delegationUnchanged(t *testing.T, rig *testserver.DelegationAPIRig, before, what string) {
	t.Helper()
	if after := delegationEffectSnapshot(t, rig); before != after {
		t.Fatalf("%s changed domain state, events, request keys or listener sends:\nbefore=%s\nafter=%s", what, before, after)
	}
}

func delegationTextControl(t *testing.T, rig *testserver.DelegationAPIRig, own apitest.ProjectFixture, what string) {
	t.Helper()
	operation := apitest.DelegationOperation{Name: what + " same-project text control", Method: http.MethodPost,
		Path: "/api/v1/issues/" + own.Issue + "/comments", Kind: "comment", Event: "comment.created",
		Body: map[string]any{"body": what + ": text alone remains allowed."}}
	rig.RequireRecordedOperation(t, operation, rig.Send(t, operation.Method, operation.Path, operation.Body, ""))
}

func TestDelegationForbiddenOperations(t *testing.T) {
	t.Parallel()
	t.Run("closed routes", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewDelegationAPIRig(t)
		own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Closed delegation routes")
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			answerMethod, answerPath := http.MethodPost, prefix+"/asks/"+own.Ask+"/answer"
			answerBody := map[string]any{"text": "Not an ask answer.", "expected_edited_at": nil}
			if prefix == "/api/v2" {
				answerMethod, answerPath = http.MethodPut, prefix+"/asks/"+own.Ask+"/state"
				answerBody["state"] = "answered"
			}
			type closedRequest struct {
				name, method, path string
				body               any
			}
			requests := []closedRequest{
				{"issue edit", http.MethodPatch, prefix + "/issues/" + own.Issue, map[string]any{"title": "Forbidden edit"}},
				{"issue document upload", http.MethodPost, prefix + "/issues/" + own.Issue + "/artifacts", map[string]any{"name": "forbidden.md", "content": "Not text alone."}},
				{"project document upload", http.MethodPost, prefix + "/projects/ACME/artifacts", map[string]any{"name": "forbidden.md", "content": "Not text alone."}},
				{"send to agent", http.MethodPost, prefix + "/agents/" + rig.Subject + "/messages", map[string]any{"body": "Not a permitted send.", "delivery": "btw"}},
				{"ask answer", answerMethod, answerPath, answerBody},
				{"document approval", http.MethodPost, prefix + "/artifacts/" + own.Document + "/reviews", map[string]any{"state": "approved"}},
				{"credential mint", http.MethodPost, prefix + "/me/agent-tokens", map[string]any{"name": "must-not-exist"}},
			}
			if prefix == "/api/v2" {
				requests = append(requests, closedRequest{"status", http.MethodPost, prefix + "/issues/" + own.Issue + "/status-writes", map[string]any{
					"status": "done", "expected_sequence": 0, "write_id": "d3206e49-f94a-4d45-8bc2-3f10a122c7e7",
				}})
			}
			for index, request := range requests {
				t.Run(prefix+" "+request.name, func(t *testing.T) {
					testserver.SettlePendingDocuments(t, rig.Database, rig.Served)
					before := delegationEffectSnapshot(t, rig)
					response := rig.Send(t, request.method, request.path, request.body, fmt.Sprintf("forbidden-route-%s-%d", strings.TrimPrefix(prefix, "/api/"), index))
					requireDelegationRefusal(t, request.name, response)
					delegationUnchanged(t, rig, before, request.name)
					delegationTextControl(t, rig, own, request.name)
				})
			}
			for _, upload := range []struct{ name, path string }{
				{"issue picture upload", prefix + "/issues/" + own.Issue + "/artifacts"},
				{"project picture upload", prefix + "/projects/ACME/artifacts"},
				{"agent picture upload", prefix + "/agents/" + rig.Subject + "/artifacts"},
			} {
				t.Run(prefix+" "+upload.name, func(t *testing.T) {
					testserver.SettlePendingDocuments(t, rig.Database, rig.Served)
					before := delegationEffectSnapshot(t, rig)
					response := rig.Serve(rig.Caller.PresentingUpload(t, upload.path, rig.Token, "picture.png", "image/png", []byte("\x89PNG\r\n\x1a\n")))
					requireDelegationRefusal(t, "picture upload", response)
					delegationUnchanged(t, rig, before, "picture upload")
					delegationTextControl(t, rig, own, "picture upload")
				})
			}
		}
	})

	t.Run("state-writing reads beside a served read", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewDelegationAPIRig(t)
		own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "State-writing reads")
		const run = "5f3c2a7e-4b1d-4c8e-9a6f-0d2e8b7c1a90"
		for _, path := range []string{"/api/v2/going-requests/" + run + "/stream"} {
			t.Run(path, func(t *testing.T) {
				before := delegationEffectSnapshot(t, rig)
				requireDelegationRefusal(t, path, rig.Send(t, http.MethodGet, path, nil, ""))
				delegationUnchanged(t, rig, before, path)
				read := strings.Split(path, "/")[2]
				apitest.RequireDelegationStatus(t, "served read beside "+path, rig.Send(t, http.MethodGet, "/api/"+read+"/issues/"+own.Issue, nil, ""), http.StatusOK)
			})
		}
	})

	t.Run("body refusals precede keyed replay", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewDelegationAPIRig(t)
		own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Delegated body boundary")
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			scene := rig.Scene(t, own)
			for _, operation := range delegationOperations(prefix, scene) {
				if operation.Name != "issue comment" && operation.Name != "document anchored comment" && operation.Name != "issue message" &&
					operation.Name != "mention delivery reply" && operation.Name != "message delivery reply" && operation.Name != "resolve thread" {
					continue
				}
				t.Run(prefix+" "+operation.Name, func(t *testing.T) {
					key := "body-gate-" + strings.TrimPrefix(prefix, "/api/") + "-" + strings.ReplaceAll(operation.Name, " ", "-")
					positive := rig.Send(t, operation.Method, operation.Path, operation.Body, key)
					rig.RequireRecordedOperation(t, operation, positive)
					testserver.SettlePendingDocuments(t, rig.Database, rig.Served)
					beforeMultipart := delegationEffectSnapshot(t, rig)
					multipart := rig.Caller.PresentingUpload(t, operation.Path, rig.Token, "picture.png", "image/png", []byte("\x89PNG\r\n\x1a\n"))
					proof := rig.Caller.Presenting(t, operation.Method, operation.Path, rig.Token, nil)
					multipart.Method = operation.Method
					multipart.Header.Set("Authorization", proof.Header.Get("Authorization"))
					multipart.Header.Set("DPoP", proof.Header.Get("DPoP"))
					multipart.Header.Set("Idempotency-Key", key)
					requireDelegationRefusal(t, "multipart on text operation", rig.Serve(multipart))
					delegationUnchanged(t, rig, beforeMultipart, "multipart on text operation")
					type bodyCase struct{ name, member string }
					var cases []bodyCase
					switch operation.Kind {
					case "resolution":
						if prefix == "/api/v1" {
							cases = []bodyCase{{"suggestion", `"suggestion":{"replace_with":"changed"}`}, {"mixed-case suggestion", `"SuGgEsTiOn":{"replace_with":"changed"}`}}
						} else {
							cases = []bodyCase{
								{"open state", `"state":"open"`}, {"accepted state", `"state":"accepted"`}, {"rejected state", `"state":"rejected"`},
								{"mixed-case state", `"STATE":"open"`}, {"duplicate state forbidden first", `"state":"open","state":"resolved"`},
								{"duplicate state forbidden last", `"state":"resolved","STATE":"open"`},
							}
						}
					default:
						if strings.Contains(operation.Name, "delivery") {
							cases = []bodyCase{
								{"error report", `"error":"delivery failed"`}, {"mixed-case error", `"ErRoR":"delivery failed"`},
								{"duplicate error first", `"error":"delivery failed","ERROR":null`},
								{"duplicate error last", `"error":null,"ERROR":"delivery failed"`},
							}
							if operation.Kind == "message" {
								cases = append(cases, bodyCase{"command outcome", `"command_outcome":"ran"`}, bodyCase{"mixed-case command outcome", `"COMMAND_OUTCOME":"ran"`},
									bodyCase{"duplicate command outcome first", `"command_outcome":"ran","COMMAND_OUTCOME":null`},
									bodyCase{"duplicate command outcome last", `"command_outcome":null,"COMMAND_OUTCOME":"ran"`})
							}
						} else {
							cases = []bodyCase{
								{"suggestion", `"suggestion":{"replace_with":"changed"}`}, {"mixed-case suggestion", `"SuGgEsTiOn":{"replace_with":"changed"}`},
								{"duplicate suggestion first", `"suggestion":{"replace_with":"changed"},"SUGGESTION":null`},
								{"duplicate suggestion last", `"suggestion":null,"SUGGESTION":{"replace_with":"changed"}`},
							}
						}
					}
					if operation.Name == "issue message" {
						cases = append(cases,
							bodyCase{"session delivery", `"target":"session:independent-recipient","delivery":"btw"`},
							bodyCase{"role delivery", `"target":"role:ACME-reviewer","delivery":"btw"`},
							bodyCase{"target", `"target":"session:independent-recipient"`},
							bodyCase{"mixed-case target", `"TaRgEt":"session:independent-recipient"`},
							bodyCase{"duplicate target first", `"target":"session:independent-recipient","target":null`},
							bodyCase{"duplicate target last", `"target":null,"TARGET":"session:independent-recipient"`},
							bodyCase{"delivery", `"delivery":"btw"`},
							bodyCase{"mixed-case delivery", `"DeLiVeRy":"btw"`},
							bodyCase{"duplicate delivery first", `"delivery":"btw","delivery":null`},
							bodyCase{"duplicate delivery last", `"delivery":null,"DELIVERY":"btw"`},
							bodyCase{"urgency", `"urgency":"now"`},
							bodyCase{"mixed-case urgency", `"UrGeNcY":"now"`},
							bodyCase{"duplicate urgency first", `"urgency":"now","urgency":null`},
							bodyCase{"duplicate urgency last", `"urgency":null,"URGENCY":"now"`},
						)
					}
					if operation.Kind == "comment" && !strings.Contains(operation.Name, "delivery") {
						cases = append(cases,
							bodyCase{"session mention", `"mentions":[{"target":"session:independent-recipient"}]`},
							bodyCase{"role mention", `"mentions":[{"target":"role:ACME-reviewer"}]`},
							bodyCase{"mixed-case mentions", `"MeNtIoNs":[{"target":"session:independent-recipient"}]`},
							bodyCase{"duplicate mentions first", `"mentions":[{"target":"session:independent-recipient"}],"MENTIONS":null`},
							bodyCase{"duplicate mentions last", `"mentions":null,"MENTIONS":[{"target":"session:independent-recipient"}]`},
							bodyCase{"comment delivery", `"delivery":"btw"`},
							bodyCase{"mixed-case comment delivery", `"DeLiVeRy":"btw"`},
						)
					}
					for _, test := range cases {
						t.Run(test.name, func(t *testing.T) {
							body := maps.Clone(operation.Body)
							if strings.Contains(test.name, "error") {
								delete(body, "body")
							}
							if operation.Kind == "resolution" {
								delete(body, "state")
							}
							base, err := json.Marshal(body)
							if err != nil {
								t.Fatal(err)
							}
							separator := ","
							if len(body) == 0 {
								separator = ""
							}
							raw := json.RawMessage(string(base[:len(base)-1]) + separator + test.member + "}")
							testserver.SettlePendingDocuments(t, rig.Database, rig.Served)
							before := delegationEffectSnapshot(t, rig)
							sendsBefore := rig.Sends.Load()
							for _, presentedKey := range []string{key, "not a valid idempotency key"} {
								requireDelegationRefusal(t, test.name, rig.Send(t, operation.Method, operation.Path, raw, presentedKey))
								delegationUnchanged(t, rig, before, test.name)
								if sends := rig.Sends.Load(); sends != sendsBefore {
									t.Fatalf("%s sent %d listener messages; want none", test.name, sends-sendsBefore)
								}
							}
							control := rig.Send(t, operation.Method, operation.Path, operation.Body, key)
							requireDelegationReplay(t, "same-project text-only keyed control", positive, control)
						})
					}
				})
			}
		}
	})

	t.Run("comment body names no delivered party", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewDelegationAPIRig(t)
		own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Delegated body parties")
		ordinaryToken, ordinaryCaller := delegationOrdinarySubjectToken(t, rig)
		mentionRows := func(t *testing.T, id string) int {
			t.Helper()
			var rows int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from comment_mentions where comment_id = $1`, id).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			return rows
		}
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			issueComments := prefix + "/issues/" + own.Issue + "/comments"
			for _, target := range []struct{ name, path string }{
				{"the issue's comments", issueComments},
				{"the document's comments", prefix + "/artifacts/" + own.Document + "/comments"},
			} {
				for _, mention := range []struct{ name, body string }{
					{"an agent link", "[recipient](dispatch://agent/independent-recipient) please look."},
					{"a role link", "[reviewers](dispatch://role/acme-reviewer) please look."},
					{"a short agent link", "[x](dispatch://agent/a.b) please look."},
				} {
					t.Run(prefix+" "+target.name+" refuse "+mention.name, func(t *testing.T) {
						before := delegationEffectSnapshot(t, rig)
						sendsBefore := rig.Sends.Load()
						refused := rig.Send(t, http.MethodPost, target.path, map[string]any{"body": mention.body}, "")
						requireDelegationRefusal(t, mention.body, refused)
						if reason := apitest.GateRefusalOf(refused).Error; !strings.Contains(reason, "names a session or role outside code") {
							t.Fatalf("refusal of %q = %q; want the body-party narrowing", mention.body, reason)
						}
						delegationUnchanged(t, rig, before, mention.body)
						if sends := rig.Sends.Load(); sends != sendsBefore {
							t.Fatalf("%q sent %d listener messages; want none", mention.body, sends-sendsBefore)
						}
					})
				}
			}
			for _, allowed := range []struct{ name, body string }{
				{"an address in a code span", "The address is `dispatch://agent/independent-recipient`."},
				{"a person link", "[a](dispatch://person/alice@example.com) should see this."},
			} {
				t.Run(prefix+" the issue's comments serve "+allowed.name, func(t *testing.T) {
					sendsBefore := rig.Sends.Load()
					served := rig.Send(t, http.MethodPost, issueComments, map[string]any{"body": allowed.body}, "")
					apitest.RequireDelegationStatus(t, allowed.body, served, http.StatusCreated)
					id := apitest.DecodeBody[model.Comment](t, served).ID
					testserver.AwaitBackgroundWrites(t, rig.Served)
					if rows := mentionRows(t, id); rows != 0 {
						t.Fatalf("%q recorded %d mentions; want none", allowed.body, rows)
					}
					if sends := rig.Sends.Load(); sends != sendsBefore {
						t.Fatalf("%q sent %d listener messages; want none", allowed.body, sends-sendsBefore)
					}
				})
			}
			t.Run(prefix+" the issue's comments deliver an ordinary session mention", func(t *testing.T) {
				mentioned := map[string]any{"body": "An ordinary mention.", "mentions": []map[string]any{{"target": "session:independent-recipient"}}}
				ordinary := rig.Serve(ordinaryCaller.Presenting(t, http.MethodPost, issueComments, ordinaryToken, mentioned))
				apitest.RequireDelegationStatus(t, "ordinary session mention", ordinary, http.StatusCreated)
				attempts := testserver.SettledCommentDeliveries(t, rig.Database, apitest.DecodeBody[model.Comment](t, ordinary).ID)
				if len(attempts) != 1 || attempts[0].Target != "session:independent-recipient" || attempts[0].State != "sent" {
					t.Fatalf("ordinary session mention deliveries = %+v; want one sent to session:independent-recipient", attempts)
				}
			})
		}
	})

	t.Run("role holder is bound to delegated subject", func(t *testing.T) {
		t.Parallel()
		listener := apitest.NewRoleRouteListener(t)
		rig := testserver.NewDelegationAPIRigWithRoles(t, listener)
		own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Delegated role reply authorization")
		holder := delegationSecondSubject(t, rig, "acme-other-role-holder", ciphertest.DelegationAccount)
		if holder.Person != rig.Person {
			t.Fatalf("role holder owner = %q; want the subject's owner %q", holder.Person, rig.Person)
		}
		const role = "acme-delegation-reviewer"
		listener.Claim(role, holder.Subject, true)
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			t.Run(prefix, func(t *testing.T) {
				var message model.Message
				rig.DeliveredMessage(t, func() string {
					message = apitest.CreateIssueMessage(t, rig.Handler, own.Issue, map[string]any{
						"body": "Only the role's session may answer.", "target": "role:" + role, "delivery": "btw",
					}, "alice")
					return message.ID
				})
				read := rig.AsPerson(t, http.MethodGet, "/api/v1/messages/"+message.ID, nil)
				apitest.RequireDelegationStatus(t, "read role message after delivery", read, http.StatusOK)
				message = apitest.DecodeBody[struct {
					Message model.Message `json:"message"`
				}](t, read).Message
				if len(message.Deliveries) != 1 || message.Deliveries[0].SessionID != holder.Subject || message.Deliveries[0].State != "sent" {
					t.Fatalf("role message deliveries = %+v; want one sent to %q", message.Deliveries, holder.Subject)
				}
				suffix := "/reply"
				if prefix == "/api/v2" {
					suffix = "/replies"
				}
				operation := apitest.DelegationOperation{Name: "authorized role holder reply", Method: http.MethodPost,
					Path: prefix + "/messages/" + message.ID + suffix, Kind: "message", Event: "message.answered",
					Body: map[string]any{"attempt": 1, "body": "The session holding the role answers."}}
				before := delegationEffectSnapshot(t, rig)
				apitest.ReplyRefused(t, "another subject's role delivery", rig.Send(t, operation.Method, operation.Path, operation.Body, ""))
				delegationUnchanged(t, rig, before, "another subject's role delivery")
				holder.RequireRecordedOperation(t, operation, holder.Send(t, operation.Method, operation.Path, operation.Body, ""))
			})
		}
	})

	t.Run("strict primary and secondary project targets", func(t *testing.T) {
		t.Parallel()
		out := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if out == "" {
			t.Fatal("missing delegation CPU profile output directory")
		}
		file, err := os.Create(filepath.Join(out, "strict-delegation.cpu.pprof"))
		if err != nil {
			t.Fatal(err)
		}
		if err := pprof.StartCPUProfile(file); err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
		pprof.SetGoroutineLabels(pprof.WithLabels(t.Context(), pprof.Labels("dispatch_case", t.Name())))
		defer func() {
			pprof.StopCPUProfile()
			pprof.SetGoroutineLabels(t.Context())
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}()
		elapsed := make(map[string]time.Duration)
		counts := make(map[string]int)
		begin := func(phase string) func() {
			start := time.Now()
			return func() {
				elapsed[phase] += time.Since(start)
				counts[phase]++
			}
		}
		defer func() {
			for _, phase := range []string{"rig and projects", "scenes", "explicit settle", "before snapshot", "refusal", "unchanged snapshot", "successful control"} {
				t.Logf("strict delegation phase %s: calls=%d elapsed=%s", phase, counts[phase], elapsed[phase])
			}
		}()
		finishSetup := begin("rig and projects")
		rig := testserver.NewDelegationAPIRig(t)
		own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Own project text")
		public := testserver.SeedProject(t, rig.BrokerTokenRig, "OTHER", "Other public project")
		private := testserver.SeedProject(t, rig.BrokerTokenRig, "VAULT", "Other private project")
		by := model.Actor{Kind: "user", ID: "alice"}
		apitest.AccessWrite(t, rig.Database, "make the project private", func(tx pgx.Tx) error {
			if _, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, "VAULT", "alice", by); err != nil {
				return err
			}
			if _, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, "VAULT", model.ProjectPrivate, by); err != nil {
				return err
			}
			return nil
		})
		finishSetup()
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			for _, foreign := range []apitest.ProjectFixture{public, private} {
				t.Run(prefix+" "+foreign.Key, func(t *testing.T) {
					finishScenes := begin("scenes")
					ownScene, foreignScene := rig.Scene(t, own), rig.Scene(t, foreign)
					finishScenes()
					allowed := delegationOperations(prefix, ownScene)
					for index, operation := range delegationOperations(prefix, foreignScene) {
						t.Run(operation.Name, func(t *testing.T) {
							finish := begin("explicit settle")
							testserver.SettlePendingDocuments(t, rig.Database, rig.Served)
							finish()
							finish = begin("before snapshot")
							before := delegationEffectSnapshot(t, rig)
							finish()
							finish = begin("refusal")
							refused := rig.Send(t, operation.Method, operation.Path, operation.Body, "foreign-project-key")
							if foreign.Key == private.Key && operation.Name == "message delivery reply" {
								const nobodysMessage = "2b7f4e1a-9c3d-4e8f-a1b2-c3d4e5f6a7b8"
								missing := rig.Send(t, operation.Method, strings.Replace(operation.Path, foreignScene.Delivered, nobodysMessage, 1),
									operation.Body, "foreign-project-key")
								if refusal := apitest.GateRefusalOf(refused); refused.Code != http.StatusNotFound || refusal.Code != "MESSAGE_NOT_FOUND" {
									t.Fatalf("foreign %s = %d %s; want the gate's 404 MESSAGE_NOT_FOUND", operation.Name, refused.Code, refused.Body.String())
								}
								if differences := apitest.AnswerDifferences(refused, missing, strings.NewReplacer(nobodysMessage, foreignScene.Delivered)); len(differences) > 0 {
									t.Fatalf("foreign %s and a reply to a message nobody holds: %s", operation.Name, strings.Join(differences, "; "))
								}
							} else {
								requireDelegationRefusal(t, "foreign "+operation.Name, refused)
							}
							finish()
							finish = begin("unchanged snapshot")
							delegationUnchanged(t, rig, before, "foreign "+operation.Name)
							finish()
							control := allowed[index]
							finish = begin("successful control")
							rig.RequireRecordedOperation(t, control, rig.Send(t, control.Method, control.Path, control.Body, ""))
							finish()
						})
					}
					for _, reference := range []struct {
						name, path string
						body       map[string]any
					}{
						{"comment parent", prefix + "/issues/" + own.Issue + "/comments", map[string]any{"body": "Cross-owner reply.", "reply_to": foreign.Comment}},
						{"ask thread", prefix + "/issues/" + own.Issue + "/comments", map[string]any{"body": "Cross-owner ask.", "ask_id": foreign.Ask}},
						{"issue anchor", prefix + "/issues/" + own.Issue + "/comments", map[string]any{"body": "Cross-owner anchor.", "anchor": map[string]any{"artifact": foreign.Document, "quote": "A project document."}}},
						{"document parent", prefix + "/artifacts/" + own.Document + "/comments", map[string]any{"body": "Cross-owner document reply.", "reply_to": foreignScene.DocumentComment}},
						{"document anchor", prefix + "/artifacts/" + own.Document + "/comments", map[string]any{"body": "Cross-owner document anchor.", "anchor": map[string]any{"artifact": foreign.Document, "quote": "A project document."}}},
						{"message parent", prefix + "/issues/" + own.Issue + "/messages", map[string]any{"body": "Cross-owner message.", "in_reply_to": foreign.Message}},
					} {
						t.Run("secondary "+reference.name, func(t *testing.T) {
							finish := begin("explicit settle")
							testserver.SettlePendingDocuments(t, rig.Database, rig.Served)
							finish()
							finish = begin("before snapshot")
							before := delegationEffectSnapshot(t, rig)
							finish()
							finish = begin("refusal")
							requireDelegationRefusal(t, "foreign secondary "+reference.name, rig.Send(t, http.MethodPost, reference.path, reference.body, "foreign-secondary-key"))
							finish()
							finish = begin("unchanged snapshot")
							delegationUnchanged(t, rig, before, "foreign secondary "+reference.name)
							finish()
							control := maps.Clone(reference.body)
							kind, event := "comment", "comment.created"
							switch reference.name {
							case "comment parent":
								control["reply_to"] = ownScene.Comment
							case "ask thread":
								control["ask_id"] = ownScene.Ask
							case "issue anchor":
								control["anchor"] = map[string]any{"artifact": "spec", "quote": "A passage."}
							case "document parent":
								control["reply_to"] = ownScene.DocumentComment
							case "document anchor":
								control["anchor"] = map[string]any{"artifact": own.Document, "quote": "A project document."}
							case "message parent":
								control["in_reply_to"] = ownScene.Message
								kind, event = "message", "message.answered"
							}
							operation := apitest.DelegationOperation{Name: "same-project secondary " + reference.name, Method: http.MethodPost,
								Path: reference.path, Body: control, Kind: kind, Event: event}
							finish = begin("successful control")
							rig.RequireRecordedOperation(t, operation, rig.Send(t, operation.Method, operation.Path, operation.Body, ""))
							finish()
						})
					}
				})
			}
		}
	})

	t.Run("own private project document hidden from the subject's person", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewDelegationAPIRig(t)
		own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Own private project")
		by := model.Actor{Kind: "user", ID: "alice"}
		apitest.AccessWrite(t, rig.Database, "make the project private", func(tx pgx.Tx) error {
			if _, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, "ACME", "alice", by); err != nil {
				return err
			}
			if _, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, "ACME", model.ProjectPrivate, by); err != nil {
				return err
			}
			return nil
		})
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			t.Run(prefix, func(t *testing.T) {
				body := map[string]any{"body": "A remark on a document the subject's person does not read."}
				testserver.SettlePendingDocuments(t, rig.Database, rig.Served)
				before := delegationEffectSnapshot(t, rig)
				hidden := rig.Send(t, http.MethodPost, prefix+"/artifacts/"+own.Document+"/comments", body, "")
				missing := rig.Send(t, http.MethodPost, prefix+"/artifacts/"+apitest.MissingDocument+"/comments", body, "")
				requireDelegationRefusal(t, "a hidden document of the delegated project", hidden)
				if differences := apitest.AnswerDifferences(hidden, missing, strings.NewReplacer(apitest.MissingDocument, own.Document)); len(differences) > 0 {
					t.Fatalf("a hidden document of the delegated project and a document nobody holds: %s", strings.Join(differences, "; "))
				}
				delegationUnchanged(t, rig, before, "a hidden document of the delegated project")
			})
		}
	})
}
