package daemon

// INFRA-6331 Verification v112, check c-mode-switch. A scratch test: job-mode-switch.sh copies it into
// packages/daemon/internal/daemon inside a build Job and runs it there; it is not kept in the tree.
//
// Arm 1: a root's architect registers its spec gate at version 1 and the person approves that version; the
// test reads the design-approved notice the daemon writes for the root's architect (outbox row) and the one it
// publishes to the architect's role topic. Arm 3: the person files a child under that root and hands it to
// Legion; the test reads the composed role prompt the child's architect is launched with. Arm 2: a second
// root's architect asks the person to approve version 1 and registers its gate, so the root waits on the
// person; the person approves; the test reads the resume task the daemon stores for the architect and the
// prompt it delivers on the architect's connection.
//
// Each reading is logged, written as JSON to $INFRA6331_MODE_SWITCH_READING, and fails the test when false.
// The texts it reads for are written below, not taken from the product.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	ms6331OwnsWork    = "You now own this work"
	ms6331KeepsGoals  = "without compromising the spec's goals"
	ms6331ChildSwitch = "Switch from spec-writing to owning the work when the parent architect's review approves your spec."
	ms6331OwningMode  = "**Owning the work.** Deliver the approved spec as fast as possible while preserving its goals."
	ms6331Wait        = 2 * time.Minute
)

func ms6331Owns(text string) bool {
	return strings.Contains(text, ms6331OwnsWork) && strings.Contains(text, ms6331KeepsGoals)
}

// ms6331Tap keeps every byte the daemon writes to one architect's shim connection.
type ms6331Tap struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (p *ms6331Tap) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.buf.Write(b)
}

func (p *ms6331Tap) prompts() []shimwire.Prompt {
	p.mu.Lock()
	data := append([]byte(nil), p.buf.Bytes()...)
	p.mu.Unlock()
	lines := bytes.Split(data, []byte("\n"))
	var prompts []shimwire.Prompt
	for _, line := range lines[:len(lines)-1] {
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		if prompt, ok := frame.(shimwire.Prompt); ok {
			prompts = append(prompts, prompt)
		}
	}
	return prompts
}

type ms6331Published struct {
	Topic   string `json:"topic"`
	Message string `json:"message"`
	Kind    string `json:"kind"`
	Version int    `json:"version"`
	Actor   string `json:"actor"`
	Reason  string `json:"reason"`
	Payload string `json:"payload"`
}

type ms6331ChildPrompt struct {
	Claim         string   `json:"claim"`
	Files         []string `json:"files"`
	FileBytes     []int    `json:"file_bytes"`
	ComposedBytes int      `json:"composed_bytes"`
	SwitchLines   []string `json:"switch_lines"`
	ModeLines     []string `json:"mode_lines"`
}

type ms6331Resume struct {
	SuperviseRow     int64           `json:"supervise_row"`
	SupervisePayload json.RawMessage `json:"supervise_payload"`
	DeliveryID       string          `json:"delivery_id"`
	PromptID         string          `json:"prompt_id"`
	Delivered        string          `json:"delivered"`
	Stored           string          `json:"stored"`
	StoredEqualsSent bool            `json:"stored_equals_delivered"`
}

type ms6331Reading struct {
	Arm      string          `json:"arm"`
	Commit   string          `json:"commit"`
	Started  string          `json:"started"`
	Finished string          `json:"finished"`
	Project  string          `json:"project"`
	RootA    string          `json:"root_a"`
	RootB    string          `json:"root_b"`
	Child    string          `json:"child"`
	Steps    []string        `json:"steps"`
	Reading  map[string]bool `json:"reading"`
	Complete bool            `json:"complete"`
	Failed   bool            `json:"failed"`

	NoticeWritten   []record.Notice   `json:"notice_written"`
	NoticePublished []ms6331Published `json:"notice_published"`
	NoticeReason    string            `json:"notice_reason"`

	AskB                      json.RawMessage `json:"ask_b"`
	WaitingB                  json.RawMessage `json:"waiting_b"`
	Resume                    ms6331Resume    `json:"resume"`
	DesignApprovedOnB         int             `json:"design_approved_rows_on_b"`
	DesignApprovedOnBBeforeOK int             `json:"design_approved_rows_on_b_before_approval"`

	ChildPrompt ms6331ChildPrompt `json:"child_prompt"`
}

func (m *ms6331Reading) step(t *testing.T, format string, args ...any) {
	t.Helper()
	line := time.Now().UTC().Format(time.RFC3339Nano) + " " + fmt.Sprintf(format, args...)
	m.Steps = append(m.Steps, line)
	t.Log(line)
}

func (m *ms6331Reading) read(t *testing.T, name string, holds bool) {
	t.Helper()
	m.Reading[name] = holds
	t.Logf("READING %s=%t", name, holds)
}

func (m *ms6331Reading) write(t *testing.T) {
	m.Finished = time.Now().UTC().Format(time.RFC3339Nano)
	m.Failed = t.Failed()
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Errorf("encode the reading: %v", err)
		return
	}
	t.Logf("MODE-SWITCH-READING-BEGIN\n%s\nMODE-SWITCH-READING-END", data)
	path := os.Getenv("INFRA6331_MODE_SWITCH_READING")
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Errorf("make the reading's directory: %v", err)
		return
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Errorf("write the reading to %s: %v", path, err)
	}
}

// ms6331Launch registers and readies the launched architect of issue as stepRecordsRig.launched does, with a
// tap on the connection so the test reads each prompt the daemon delivers.
func ms6331Launch(r *ownerStepsRig, issue string) (*stepClaimant, *ms6331Tap) {
	t := r.t
	t.Helper()
	token := r.tokenOf(issue, claim.RoleArchitect)
	r.awaitLaunch(token)
	launch := lastLaunch(t, r.rt, token)
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	model := launch.Model
	if model == "" {
		model = stepRecordsModel
	}
	sh := dialCountingShim(t, address, launch.BootToken)
	tap := &ms6331Tap{}
	sh.lines = bufio.NewReader(io.TeeReader(sh.lines, tap))
	c := &stepClaimant{r: r.stepRecordsRig, token: token, issue: issue, tree: launch.Tree, role: claim.RoleArchitect,
		session: r.newSession(string(claim.RoleArchitect)), model: model, setModel: model, bootToken: launch.BootToken, sh: sh,
		prompts: make(chan shimwire.Prompt, 8)}
	c.secret = c.register(launch.BootToken)
	d := r.d
	sh.serve(func() { c.serve(sh, d) })
	c.ready(launch.Generation)
	r.claims[token] = c
	return c, tap
}

func ms6331RegisterGate(r *ownerStepsRig, c *stepClaimant, issue, artifact string) {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/gates/register",
		api.GateRegisterRequest{GrantID: c.grant(), Issue: issue, ArtifactID: artifact, Version: 1}, false)
	if status != http.StatusOK {
		t.Fatalf("harness: the architect's spec gate registration on %s = %d %s, want 200", issue, status, body)
	}
}

func ms6331Publishes(t *testing.T, published []listenerPublish, kind string) []ms6331Published {
	t.Helper()
	var matched []ms6331Published
	for _, p := range published {
		var payload struct {
			Kind    string `json:"kind"`
			Version int    `json:"version"`
			Actor   string `json:"actor"`
			Reason  string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(p.Payload), &payload); err != nil || payload.Kind != kind {
			continue
		}
		matched = append(matched, ms6331Published{Topic: p.Topic, Message: p.Message, Kind: payload.Kind, Version: payload.Version,
			Actor: payload.Actor, Reason: payload.Reason, Payload: p.Payload})
	}
	return matched
}

// ms6331ResumeRow finds the newest start row the workflow queued for the root's architect with the wait a person
// answered (record.SuperviseRequest.Awaiting), as the outbox recorder copied it.
func ms6331ResumeRow(t *testing.T, pool *store.Pool, issue string) (int64, json.RawMessage, bool) {
	t.Helper()
	var id int64
	var payload []byte
	err := pool.QueryRow(context.Background(), `select id, payload from outbox_written where kind = 'supervise' and issue = $1
		and payload->>'op' = 'start' and payload->>'role' = 'architect' and jsonb_typeof(payload->'awaiting') = 'object'
		order by id desc limit 1`, issue).Scan(&id, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, false
	}
	if err != nil {
		t.Fatalf("harness: read the resume start rows of %s: %v", issue, err)
	}
	return id, payload, true
}

func ms6331StoredTask(t *testing.T, pool *store.Pool, token claim.Token, delivery string) string {
	t.Helper()
	var task string
	err := pool.QueryRow(context.Background(), `select task from pending_task_deliveries where claim_token = $1 and delivery_id = $2`,
		string(token), delivery).Scan(&task)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("harness: read the task %s holds as %s: %v", token, delivery, err)
	}
	return task
}

func ms6331LinesHolding(text, part string) []string {
	var lines []string
	for line := range strings.Lines(text) {
		if strings.Contains(line, part) {
			lines = append(lines, strings.TrimRight(line, "\n"))
		}
	}
	return lines
}

func TestInfra6331ModeSwitchAgainstScratchDispatch(t *testing.T) {
	m := &ms6331Reading{Arm: os.Getenv("INFRA6331_MODE_SWITCH_ARM"), Commit: os.Getenv("INFRA6331_MODE_SWITCH_COMMIT"),
		Started: time.Now().UTC().Format(time.RFC3339Nano), Reading: map[string]bool{}}
	defer m.write(t)

	natsURL := workflowNATS(t)
	r := seededOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: createsStaged}),
		2, config.Project{}, newStepRecordsGitHub(t))
	pool := r.st.Pool()
	recordOutboxWrites(t, pool)
	r.boot()
	rootA, rootB := r.issues[0].key, r.issues[1].key
	specA, specB := r.specs[rootA], r.specs[rootB]
	m.Project, m.RootA, m.RootB = r.cfg.Project, rootA, rootB
	architectA, tapA := ms6331Launch(r, rootA)
	architectB, tapB := ms6331Launch(r, rootB)
	architectB.awaitAlone(1)
	m.step(t, "booted the daemon on project %s against scratch Dispatch %s; roots %s (spec %s) and %s (spec %s), each admitted, its architect registered and ready (%s as %s, %s as %s); %s took %d task(s) alone",
		r.cfg.Project, r.dispatch.base, rootA, specA, rootB, specB, architectA.token, architectA.session, architectB.token, architectB.session,
		architectB.token, architectB.workedAlone())

	// Arm 1: the root's spec gate, approved by the person.
	ms6331RegisterGate(r, architectA, rootA, specA)
	state, _ := settled(t, r.d, "record the design gate of "+rootA, func(s api.State) bool { return s.Issues[rootA].DesignGate != nil })
	if gate := state.Issues[rootA].DesignGate; gate.ApprovedVersion != nil {
		t.Fatalf("harness: the design gate of %s opened at its registration, approved at %d, before the person approved", rootA, *gate.ApprovedVersion)
	}
	m.step(t, "the architect of %s registered its spec gate at version 1; the gate stands closed", rootA)
	var reviewA json.RawMessage
	r.person(http.MethodPost, "/api/v1/artifacts/"+specA+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, &reviewA)
	m.step(t, "the person (X-Dispatch-User step-records) approved version 1 of %s's spec: %s", rootA, reviewA)
	topicA := notify.RoleTopicPrefix + string(architectA.token)
	var written []record.Notice
	var published []ms6331Published
	testwait.Holds(ms6331Wait, 100*time.Millisecond, func() bool {
		written = writtenNotices(t, pool, rootA, "design-approved")
		published = ms6331Publishes(t, r.notices.acceptedOn(topicA), "design-approved")
		return len(written) > 0 && len(published) > 0
	})
	if len(written) == 0 {
		t.Fatalf("harness: the daemon wrote no design-approved notice for %s within %s of the person's approval", rootA, ms6331Wait)
	}
	m.NoticeWritten, m.NoticePublished, m.NoticeReason = written, published, written[0].Reason
	noticeOwns := len(published) > 0
	for _, notice := range written {
		m.step(t, "the daemon wrote a design-approved notice for %s: version %d, actor %s, ref %s, reason %q", rootA, notice.Version, notice.Actor, notice.Ref, notice.Reason)
		noticeOwns = noticeOwns && ms6331Owns(notice.Reason)
	}
	if len(published) == 0 {
		m.step(t, "the daemon published no design-approved notice to %s within %s", topicA, ms6331Wait)
	}
	for _, p := range published {
		m.step(t, "the daemon published message %q to %s with reason %q; payload %s", p.Message, p.Topic, p.Reason, p.Payload)
		noticeOwns = noticeOwns && ms6331Owns(p.Reason)
	}
	m.read(t, "notice_owns", noticeOwns)

	// Arm 3: a child under the approved root, handed to Legion by the person.
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": "A child the root hands out", "parent": rootA},
		http.StatusCreated, &child)
	r.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	m.Child = child.Key
	childArchitect := r.tokenOf(child.Key, claim.RoleArchitect)
	r.awaitLaunch(childArchitect)
	launch := lastLaunch(t, r.rt, childArchitect)
	var roleText strings.Builder
	m.ChildPrompt.Claim, m.ChildPrompt.Files = string(childArchitect), launch.Prompt.RolePromptPaths
	if len(launch.Prompt.RolePromptPaths) == 0 {
		t.Fatalf("harness: the launch of %s names no role prompt file", childArchitect)
	}
	for _, path := range launch.Prompt.RolePromptPaths {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("harness: read the role prompt file %s of %s: %v", path, childArchitect, err)
		}
		m.ChildPrompt.FileBytes = append(m.ChildPrompt.FileBytes, len(text))
		roleText.Write(text)
	}
	composed, err := runtime.ComposePrompt(launch.Prompt)
	if err != nil {
		t.Fatalf("harness: compose the prompt the launch of %s carries: %v", childArchitect, err)
	}
	m.ChildPrompt.ComposedBytes = len(composed)
	m.ChildPrompt.SwitchLines = ms6331LinesHolding(roleText.String(), "Switch from spec-writing")
	m.ChildPrompt.ModeLines = ms6331LinesHolding(roleText.String(), "**Owning the work.**")
	m.step(t, "the person filed %s under %s and handed it to Legion; the daemon launched %s with role prompt files %q (%v bytes; the composed prompt %d bytes)",
		child.Key, rootA, childArchitect, launch.Prompt.RolePromptPaths, m.ChildPrompt.FileBytes, len(composed))
	m.step(t, "the child architect's prompt lines naming its switch: %q", m.ChildPrompt.SwitchLines)
	m.step(t, "the child architect's prompt lines giving the owning-the-work mode: %q", m.ChildPrompt.ModeLines)
	m.read(t, "child_switch", strings.Contains(roleText.String(), ms6331ChildSwitch) && strings.Contains(composed, ms6331ChildSwitch))
	m.read(t, "child_mode", strings.Contains(roleText.String(), ms6331OwningMode) && strings.Contains(composed, ms6331OwningMode))

	// Arm 2: a root waiting on the person, whose approval resumes its architect.
	status, body := r.agent(http.MethodPost, "/api/v1/artifacts/"+specB+"/approval-requests", map[string]any{
		"summary": "Version 1 of the spec is ready for your review.", "actor": map[string]string{"kind": "session", "id": architectB.session}})
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("harness: the approval request of %s's architect = %d %s, want 200 or 201", rootB, status, body)
	}
	m.AskB = body
	m.step(t, "the architect of %s (session %s) asked the person to approve version 1: %s", rootB, architectB.session, body)
	ms6331RegisterGate(r, architectB, rootB, specB)
	m.step(t, "the architect of %s registered its spec gate at version 1", rootB)
	r.waitPhaseOf(rootB, phase.AwaitingPerson)
	waiting, err := json.Marshal(r.d.state().Issues[rootB])
	if err != nil {
		t.Fatalf("harness: encode the state of %s: %v", rootB, err)
	}
	m.WaitingB = waiting
	m.step(t, "%s stands in %s: %s", rootB, phase.AwaitingPerson, waiting)
	m.DesignApprovedOnBBeforeOK = len(writtenNotices(t, pool, rootB, "design-approved"))
	sentBefore := len(tapB.prompts())
	var reviewB json.RawMessage
	r.person(http.MethodPost, "/api/v1/artifacts/"+specB+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, &reviewB)
	m.step(t, "the person approved version 1 of %s's spec while it waits on them: %s", rootB, reviewB)
	var row int64
	var payload json.RawMessage
	var delivered *shimwire.Prompt
	var stored string
	testwait.Holds(ms6331Wait, 10*time.Millisecond, func() bool {
		if row == 0 {
			id, raw, found := ms6331ResumeRow(t, pool, rootB)
			if !found {
				return false
			}
			row, payload = id, raw
		}
		delivery := fmt.Sprintf("%s%d", outboxDeliveryPrefix, row)
		if stored == "" {
			stored = ms6331StoredTask(t, pool, architectB.token, delivery)
		}
		if delivered == nil {
			for _, prompt := range tapB.prompts() {
				if prompt.DeliveryID == delivery {
					delivered = &prompt
					break
				}
			}
		}
		return stored != "" && delivered != nil
	})
	if row == 0 {
		t.Fatalf("harness: the workflow queued no resume start for the architect of %s within %s of the person's approval", rootB, ms6331Wait)
	}
	m.Resume.SuperviseRow, m.Resume.SupervisePayload, m.Resume.DeliveryID = row, payload, fmt.Sprintf("%s%d", outboxDeliveryPrefix, row)
	m.step(t, "the workflow queued the resume start row %d for the architect of %s: %s", row, rootB, payload)
	if delivered == nil {
		var sent []string
		for _, prompt := range tapB.prompts()[sentBefore:] {
			sent = append(sent, prompt.DeliveryID)
		}
		t.Fatalf("harness: the architect of %s was delivered no prompt of %s within %s; deliveries after the approval: %q",
			rootB, m.Resume.DeliveryID, ms6331Wait, sent)
	}
	m.Resume.PromptID, m.Resume.Delivered, m.Resume.Stored = delivered.ID, delivered.Message, stored
	m.Resume.StoredEqualsSent = stored != "" && stored == delivered.Message
	m.step(t, "the architect of %s was delivered %s (prompt %s) on its live connection: %q", rootB, delivered.DeliveryID, delivered.ID, delivered.Message)
	if stored == "" {
		m.step(t, "the claim %s held no stored task of delivery %s while the test read it", architectB.token, m.Resume.DeliveryID)
	} else {
		m.step(t, "the claim %s stores delivery %s with the task %q (equal to the delivered prompt: %t)", architectB.token, m.Resume.DeliveryID, stored,
			m.Resume.StoredEqualsSent)
	}
	m.read(t, "resume_owns", ms6331Owns(delivered.Message) && ms6331Owns(stored))
	m.DesignApprovedOnB = len(writtenNotices(t, pool, rootB, "design-approved"))
	m.step(t, "design-approved notices written for %s: %d before the person's approval, %d after the resume", rootB,
		m.DesignApprovedOnBBeforeOK, m.DesignApprovedOnB)
	m.step(t, "prompts delivered to the architect of %s: %d", rootA, len(tapA.prompts()))

	m.Complete = true
	for _, name := range []string{"notice_owns", "resume_owns", "child_switch", "child_mode"} {
		if !m.Reading[name] {
			t.Errorf("reading %s is false", name)
		}
	}
}
