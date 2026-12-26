//go:build onemachine

package singlenodetest

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const (
	proofProject       = "SETUP"
	roleServiceAccount = "system:serviceaccount:envoy:role-service"
)

type roleReply struct {
	RawAnswer string                `json:"rawAnswer"`
	Error     string                `json:"error"`
	Subject   string                `json:"subject"`
	Reply     string                `json:"reply"`
	Context   string                `json:"context"`
	Token     string                `json:"token"`
	ExpiresAt string                `json:"expiresAt"`
	Answer    native.RoleSendAnswer `json:"-"`
}

type durableSend struct {
	Key        string
	Generation uint64
	Revision   uint64
	Record     rolelease.SendRecord
}

func (s *scenario) sendRole(t *testing.T, p *process, session, role, publication string, timeout time.Duration) roleReply {
	t.Helper()
	return s.sendRoleProject(t, p, session, proofProject, role, publication, timeout)
}

func (s *scenario) sendRoleProject(t *testing.T, p *process, session, project, role, publication string, timeout time.Duration) roleReply {
	t.Helper()
	op := map[string]any{
		"op":          "role-send",
		"session":     session,
		"role":        role,
		"project":     project,
		"publication": publication,
		"servers":     []string{"nats://127.0.0.1:" + s.published(t, "nats", "4222/tcp")},
	}
	if timeout > 0 {
		op["timeoutMs"] = int(timeout / time.Millisecond)
	}
	var reply roleReply
	p.do(t, op, &reply)
	if reply.RawAnswer != "" {
		answer, err := native.DecodeRoleSendAnswer([]byte(reply.RawAnswer))
		require.NoError(t, err, "role service returned non-canonical answer %q", reply.RawAnswer)
		reply.Answer = answer
	}
	return reply
}

func (s *scenario) answeredRole(t *testing.T, p *process, session, role, publication string) (roleReply, durableSend) {
	t.Helper()
	var reply roleReply
	require.True(t, testwait.Holds(opBound, time.Second, func() bool {
		reply = s.sendRole(t, p, session, role, publication, 0)
		return reply.Error == "" && (reply.Answer.Outcome == "stored" || reply.Answer.Outcome == "delivered")
	}), "the real role service gave no positive answer: %+v", reply)
	require.Equal(t, publication, reply.Answer.PublicationID)
	require.Positive(t, reply.Answer.Sequence)
	caller := native.RoleServiceCaller{Kind: "session", Identity: session, ContextID: reply.Context}
	require.True(t, native.ValidRoleServiceReply(reply.Reply, caller), "request used a foreign original reply")
	verb, parsed, ok := native.ParseRoleServiceSubject(reply.Subject)
	require.True(t, ok)
	require.Equal(t, native.RoleSendVerb, verb)
	require.Equal(t, caller, parsed)
	record, found := s.admission(t, session, publication)
	require.True(t, found, "positive answer has no durable admission")
	require.False(t, record.Record.AnsweredAt.IsZero(), "positive answer preceded its durable first-answer decision")
	require.NotNil(t, record.Record.Copy, "positive answer has no verified stored copy")
	require.Equal(t, record.Record.Copy.Sequence, reply.Answer.Sequence)
	require.Equal(t, reply.Subject, record.Record.OriginSubject)
	require.Equal(t, rolelease.PathAction, record.Record.Path, "proof did not use the pre-first-lease action")
	require.NotNil(t, record.Record.Action)
	return reply, record
}

func (s *scenario) roleStorage(t *testing.T) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	token := strings.TrimSpace(mustSudo(t, "cat", s.volumePath(t, "role-service-token")+"/nats"))
	conn, err := nats.Connect("nats://127.0.0.1:"+s.published(t, "nats", "4222/tcp"),
		nats.UserInfo(natscred.RoleStorageUser, token), nats.CustomInboxPrefix(natsgrant.RoleStorageInbox),
		nats.Name("setup-proof-storage-inspection"), nats.NoReconnect(), nats.ReconnectBufSize(-1), nats.Timeout(10*time.Second))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(nats.MaxWait(10 * time.Second))
	require.NoError(t, err)
	return conn, js
}

func (s *scenario) admission(t *testing.T, session, publication string) (durableSend, bool) {
	t.Helper()
	_, js := s.roleStorage(t)
	hash := rolelease.SendKeyHash(rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: session, Session: session}, publication)
	info, err := js.StreamInfo("KV_"+rolelease.LeaseBucket, &nats.StreamInfoRequest{SubjectsFilter: "$KV." + rolelease.LeaseBucket + ".adm.>"})
	require.NoError(t, err)
	var newest durableSend
	for subject := range info.State.Subjects {
		key := strings.TrimPrefix(subject, "$KV."+rolelease.LeaseBucket+".")
		parsed, err := rolelease.ParseKey(key)
		require.NoError(t, err)
		if parsed.Kind != rolelease.KindAdmission || parsed.IDHash != hash || parsed.Generation <= newest.Generation {
			continue
		}
		msg, err := js.GetLastMsg("KV_"+rolelease.LeaseBucket, subject)
		require.NoError(t, err)
		if msg.Header.Get("KV-Operation") != "" {
			continue
		}
		decoded, err := rolelease.DecodeAdmissionRecord(key, msg.Data)
		require.NoError(t, err)
		require.NotNil(t, decoded.Send)
		newest = durableSend{Key: key, Generation: parsed.Generation, Revision: msg.Sequence, Record: *decoded.Send}
	}
	return newest, newest.Key != ""
}

func (s *scenario) maxGeneration(t *testing.T) uint64 {
	t.Helper()
	_, js := s.roleStorage(t)
	info, err := js.StreamInfo("KV_"+rolelease.LeaseBucket, &nats.StreamInfoRequest{SubjectsFilter: "$KV." + rolelease.LeaseBucket + ".>"})
	require.NoError(t, err)
	var generation uint64
	for subject := range info.State.Subjects {
		key, err := rolelease.ParseKey(strings.TrimPrefix(subject, "$KV."+rolelease.LeaseBucket+"."))
		require.NoError(t, err)
		generation = max(generation, key.Generation)
	}
	return generation
}

func (s *scenario) authorityVersion(t *testing.T) (string, rolegeneration.Body) {
	t.Helper()
	var row struct {
		Token string `json:"token"`
		Body  string `json:"body"`
	}
	raw := s.superuserQuery(t, "role_generation", "SELECT json_build_object('token', v.token::text, 'body', convert_from(v.body, 'UTF8')) FROM role_generation_current c JOIN role_generation_versions v USING(token)")
	require.NoError(t, json.Unmarshal([]byte(raw), &row))
	body, err := rolegeneration.Decode([]byte(row.Body))
	require.NoError(t, err)
	return row.Token, body
}

func (s *scenario) roleReady(t *testing.T, bound time.Duration) {
	t.Helper()
	client := http.Client{Timeout: 5 * time.Second}
	require.True(t, testwait.Holds(bound, time.Second, func() bool {
		ip := s.serviceIP(t, "role-service")
		if ip == "" {
			return false
		}
		response, err := client.Get("http://" + ip + ":9040/readyz")
		if err != nil {
			return false
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK
	}), "role service /readyz did not become 200 within %s", bound)
}

func (s *scenario) straightSend(t *testing.T) {
	s.roleReady(t, readyBound)
	client := s.startSession(t)
	session := "straight-" + word(t)
	var publicRead struct {
		RawAnswer string `json:"rawAnswer"`
		Error     string `json:"error"`
	}
	client.do(t, map[string]any{
		"op": "role-send", "verb": "read", "session": session, "role": "proof-public", "project": proofProject,
		"servers": []string{"nats://127.0.0.1:" + s.published(t, "nats", "4222/tcp")},
	}, &publicRead)
	require.Empty(t, publicRead.Error)
	read, err := native.DecodeRoleLeaseRead([]byte(publicRead.RawAnswer))
	require.NoError(t, err)
	require.Equal(t, native.LeaseResultNoLease, read.Result)
	keepRole, keepID := "proof-keep-"+word(t), "proof-keep-"+word(t)
	kept, keep := s.answeredRole(t, client, session, keepRole, keepID)
	require.Equal(t, "stored", kept.Answer.Outcome)
	require.Equal(t, rolelease.ActionKeep, keep.Record.Action.Kind)
	require.Equal(t, []uint64{keep.Record.Copy.Sequence}, s.actionCopies(t, keep.Record), "kept send has no matching physical copy")

	holder, role := "holder-"+word(t), "proof-held-"+word(t)
	var registered struct {
		Session string `json:"session"`
	}
	client.do(t, map[string]any{"op": "register", "session": holder, "url": s.listenerURL(t, "")}, &registered)
	require.Equal(t, holder, registered.Session)
	var claimed callReply
	client.do(t, map[string]any{
		"op":      "call",
		"session": holder,
		"url":     s.listenerURL(t, "/v1/roles/set"),
		"method":  "POST",
		"body":    map[string]string{"session_id": holder, "role": proofProject + "." + role},
	}, &claimed)
	require.Equal(t, 2, claimed.Status/100, "real held-role claim failed: %d %s", claimed.Status, claimed.Body)
	delivered, held := s.answeredRole(t, client, session, role, "proof-held-"+word(t))
	require.Equal(t, "delivered", delivered.Answer.Outcome)
	require.NotNil(t, delivered.Answer.Holder)
	require.Equal(t, holder, delivered.Answer.Holder.Session)
	require.Equal(t, string(rolelease.HolderLive), delivered.Answer.Holder.HolderState)
	require.Equal(t, rolelease.ActionForward, held.Record.Action.Kind)
	require.NotNil(t, held.Record.Action.Holder)
	require.Equal(t, holder, held.Record.Action.Holder.Session)
	require.Equal(t, []uint64{held.Record.Copy.Sequence}, s.actionCopies(t, held.Record), "held send has no matching physical copy")
	var received struct {
		Event    string `json:"event"`
		Sequence uint64 `json:"sequence"`
		Stream   string `json:"stream"`
		Subject  string `json:"subject"`
		Body     string `json:"body"`
	}
	client.do(t, map[string]any{
		"op": "receive-role", "session": holder, "publication": held.Record.PublicationID,
		"url": s.listenerURL(t, ""),
	}, &received)
	require.Equal(t, held.Record.PublicationID, received.Event, "holder received another message")
	require.Equal(t, held.Record.Copy.Sequence, received.Sequence)
	require.Equal(t, held.Record.Copy.StreamID, received.Stream)
	require.Equal(t, held.Record.Action.Target, received.Subject)

	before := held.Record
	replayed, replay := s.answeredRole(t, client, session, role, held.Record.PublicationID)
	require.Equal(t, delivered.Answer, replayed.Answer)
	require.Equal(t, before.CreatedAt, replay.Record.CreatedAt)
	require.Equal(t, before.AnsweredAt, replay.Record.AnsweredAt)
	require.Equal(t, before.Action, replay.Record.Action)
	require.Equal(t, []uint64{held.Record.Copy.Sequence}, s.actionCopies(t, replay.Record), "same-id replay appended a second physical copy")
	s.evidence(t, "role-straight-send.json", map[string]any{
		"kept": keep, "held": held, "replay": replay, "session": session, "holder_received": received,
		"reply": delivered.Reply, "subject": delivered.Subject,
	})
	s.publicScopeRefusals(t, client, session)

	token, _ := s.authorityVersion(t)
	t.Cleanup(func() {
		stdout, stderr, err := command(nil, commandBound, "docker", "exec", s.ids["postgres"], "sh", "-c",
			`PGPASSWORD="$(cat /run/envoy/superuser/password)" exec psql -X -v ON_ERROR_STOP=1 -h 127.0.0.1 -U postgres -d role_generation -tAc "INSERT INTO role_generation_current(one,token) VALUES(true,'`+token+`') ON CONFLICT(one) DO NOTHING"`)
		if err != nil {
			t.Errorf("restore missing authority after control: %v\n%s%s", err, stdout, stderr)
		}
		if stdout, stderr, err := command(nil, commandBound, "docker", "start", s.ids["role-service"]); err != nil {
			t.Errorf("start role service after control: %v\n%s%s", err, stdout, stderr)
		}
	})

	mustDocker(t, "stop", "--time", "30", s.ids["role-service"])
	stoppedID := "proof-stopped-" + word(t)
	stopped := s.sendRole(t, client, session, "proof-stopped", stoppedID, 10*time.Second)
	require.NotEmpty(t, stopped.Error, "a session received an answer with the role service stopped: %+v", stopped)
	_, exists := s.admission(t, session, stoppedID)
	require.False(t, exists, "stopped role service admitted a new send")

	s.superuserQuery(t, "role_generation", "DELETE FROM role_generation_current")
	mustDocker(t, "start", s.ids["role-service"])
	clientHTTP := http.Client{Timeout: 5 * time.Second}
	require.True(t, testwait.Holds(readyBound, time.Second, func() bool {
		ip := s.serviceIP(t, "role-service")
		if ip == "" {
			return false
		}
		response, err := clientHTTP.Get("http://" + ip + ":9040/readyz")
		if err != nil {
			return false
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusServiceUnavailable
	}), "missing authority did not keep readiness at 503")
	healthResponse, err := clientHTTP.Get("http://" + s.address(t, "role-service") + ":9040/healthz")
	require.NoError(t, err)
	require.NoError(t, healthResponse.Body.Close())
	require.Equal(t, http.StatusOK, healthResponse.StatusCode)
	missingID := "proof-missing-" + word(t)
	missing := s.sendRole(t, client, session, "proof-missing", missingID, 10*time.Second)
	require.True(t, missing.Error != "" || missing.Answer.Outcome == "unavailable", "missing authority admitted a terminal answer: %+v", missing)
	_, exists = s.admission(t, session, missingID)
	require.False(t, exists, "missing authority wrote an admission")

	mustDocker(t, "stop", "--time", "30", s.ids["role-service"])
	s.superuserQuery(t, "role_generation", "INSERT INTO role_generation_current(one,token) VALUES(true,'"+token+"')")
	mustDocker(t, "start", s.ids["role-service"])
	s.roleReady(t, readyBound)
	s.evidence(t, "role-controls.json", map[string]any{
		"stopped_error": stopped.Error, "missing_authority_ready_status": 503,
		"missing_authority_answer": missing, "health_status": healthResponse.StatusCode,
	})
}

func (s *scenario) restore(t *testing.T) {
	client := s.startSession(t)
	session, role, answeredID := "restore-"+word(t), "restore-role-"+word(t), "restore-answered-"+word(t)
	firstAnswer, first := s.answeredRole(t, client, session, role, answeredID)
	oldToken, oldBody := s.authorityVersion(t)

	for step := range 2 {
		mustDocker(t, "stop", "--time", "30", s.ids["role-service"])
		stdout, stderr, err := s.composeRun(commandBound, "run", "-T", "--rm", "--no-deps", "--entrypoint", "envoy-infra", "provision",
			"roles", "generation", "advance",
			"--object", "postgres://role_generation@postgres:5432/role_generation?sslmode=disable&passfile=/run/envoy/database/pgpass",
			"--recovery-id", "proof-new-"+strconv.Itoa(step)+"-"+word(t))
		require.NoError(t, err, "advance before restore step %d: %s%s", step, stdout, stderr)
		mustDocker(t, "start", s.ids["role-service"])
		s.roleReady(t, readyBound)
	}
	_, moved := s.answeredRole(t, client, session, role, answeredID)
	require.GreaterOrEqual(t, moved.Generation, uint64(oldBody.Generation)+2, "newer generation keys must lie past old+1")

	proxy := s.completionProxy(t)
	proxy.hold.Store(true)
	openID := "restore-open-" + word(t)
	openAnswer := s.sendRole(t, client, session, role, openID, 12*time.Second)
	var heldCompletion native.RoleCompletionRequest
	select {
	case body := <-proxy.captured:
		var err error
		heldCompletion, err = native.DecodeRoleCompletionRequest(body)
		require.NoError(t, err, "listener attempted malformed completion")
		require.Equal(t, openID, heldCompletion.Action.PublicationID)
		require.Equal(t, "own_copy", heldCompletion.Outcome, "fault did not interrupt a real successful store")
		require.NotNil(t, heldCompletion.Copy)
	case <-time.After(30 * time.Second):
		t.Fatal("listener never attempted its real completion")
	}
	require.True(t, openAnswer.Error != "" || openAnswer.Answer.Outcome == "unavailable", "completion hold still produced terminal answer: %+v", openAnswer)

	open, found := s.admission(t, session, openID)
	require.True(t, found)
	require.Contains(t, []rolelease.SendState{rolelease.SendAccepting, rolelease.SendUncertain}, open.Record.State)
	require.True(t, open.Record.AnsweredAt.IsZero())
	require.Nil(t, open.Record.Copy)
	require.NotNil(t, open.Record.Action)
	copies := s.actionCopies(t, open.Record)
	require.Len(t, copies, 1, "held completion has no unique real stored copy")
	require.Equal(t, copies[0], heldCompletion.Copy.Sequence)
	require.Equal(t, open.Key, heldCompletion.Action.AdmissionKey)
	maximum := s.maxGeneration(t)
	require.GreaterOrEqual(t, maximum, uint64(oldBody.Generation)+2)

	mustDocker(t, "stop", "--time", "30", s.ids["listener"], s.ids["role-service"])
	s.superuserQuery(t, "role_generation", "UPDATE role_generation_current SET token='"+oldToken+"'")
	proxy.hold.Store(false)
	mustDocker(t, "start", s.ids["listener"])
	s.waitListenerReady(t, readyBound, "after restoring an older authority beside newer generation keys")
	mustDocker(t, "start", s.ids["role-service"])
	s.roleReady(t, readyBound)

	_, recoveredBody := s.authorityVersion(t)
	require.Greater(t, uint64(recoveredBody.Generation), maximum, "recovery did not pass every observed generation")

	replayed, recovered := s.answeredRole(t, client, session, role, answeredID)
	require.Equal(t, firstAnswer.Answer, replayed.Answer)
	require.Equal(t, uint64(recoveredBody.Generation), recovered.Generation)
	require.Equal(t, first.Record.CreatedAt, recovered.Record.CreatedAt)
	require.Equal(t, first.Record.AnsweredAt, recovered.Record.AnsweredAt)
	require.Equal(t, first.Record.Action, recovered.Record.Action)

	completedAnswer, completed := s.answeredRole(t, client, session, role, openID)
	require.Equal(t, uint64(recoveredBody.Generation), completed.Generation)
	require.Equal(t, copies[0], completedAnswer.Answer.Sequence)
	require.Equal(t, open.Record.CreatedAt, completed.Record.CreatedAt)
	require.Equal(t, open.Record.Action, completed.Record.Action)
	require.Equal(t, copies, s.actionCopies(t, completed.Record), "replay appended a second physical copy")
	s.evidence(t, "role-restore.json", map[string]any{
		"old_generation":         oldBody.Generation,
		"max_bucket_generation":  maximum,
		"recovered_generation":   recoveredBody.Generation,
		"answered_before":        first,
		"answered_after":         recovered,
		"open_before":            open,
		"completed_after":        completed,
		"physical_copies":        copies,
		"completion_frames_held": proxy.held.Load(),
	})
}

func (s *scenario) publicScopeRefusals(t *testing.T, client *process, session string) {
	t.Helper()
	token := strings.TrimSpace(mustSudo(t, "cat", s.dispatchDir+"/token"))
	conn, err := nats.Connect("nats://127.0.0.1:"+s.published(t, "nats", "4222/tcp"),
		nats.UserInfo(natscred.ServiceUser, token), nats.Name("setup-proof-private-listing"),
		nats.NoReconnect(), nats.Timeout(10*time.Second))
	require.NoError(t, err)
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(10 * time.Second))
	require.NoError(t, err)
	kv, err := js.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	privateProject := "PRIVATEPROOF"
	_, err = kv.Put(privateProject, []byte("private"))
	require.NoError(t, err)
	_, err = kv.Put("synced", []byte(time.Now().UTC().Format(time.RFC3339Nano)))
	require.NoError(t, err)
	defer func() {
		_, err := kv.Put("synced", []byte(time.Now().UTC().Format(time.RFC3339Nano)))
		require.NoError(t, err)
		require.NoError(t, kv.Delete(privateProject))
	}()
	privateID := "private-refusal-" + word(t)
	refused := s.sendRoleProject(t, client, session, privateProject, "private-role", privateID, 0)
	require.Empty(t, refused.Error)
	require.Equal(t, "refused", refused.Answer.Outcome)
	require.Equal(t, "forbidden_caller", refused.Answer.Reason)
	privateRecord, found := s.admission(t, session, privateID)
	require.True(t, found)
	require.Equal(t, rolelease.SendRefused, privateRecord.Record.State)
	require.Nil(t, privateRecord.Record.Copy)
	require.Nil(t, privateRecord.Record.Action)
	var privateRead struct {
		ServiceCode string `json:"serviceCode"`
		Error       string `json:"error"`
	}
	client.do(t, map[string]any{
		"op": "role-send", "verb": "read", "session": session, "role": "private-role", "project": privateProject,
		"servers": []string{"nats://127.0.0.1:" + s.published(t, "nats", "4222/tcp")},
	}, &privateRead)
	require.NotEmpty(t, privateRead.Error)
	require.Equal(t, "403", privateRead.ServiceCode)

	require.NoError(t, kv.Delete("synced"))
	unknownID := "unknown-projects-" + word(t)
	unknown := s.sendRole(t, client, session, "unknown-projects", unknownID, 0)
	require.Empty(t, unknown.Error)
	require.Equal(t, "unavailable", unknown.Answer.Outcome)
	_, found = s.admission(t, session, unknownID)
	require.False(t, found, "unknown private-project authority admitted a send")
	var unknownRead struct {
		ServiceCode string `json:"serviceCode"`
		Error       string `json:"error"`
	}
	client.do(t, map[string]any{
		"op": "role-send", "verb": "read", "session": session, "role": "proof-public", "project": proofProject,
		"servers": []string{"nats://127.0.0.1:" + s.published(t, "nats", "4222/tcp")},
	}, &unknownRead)
	require.NotEmpty(t, unknownRead.Error)
	require.Equal(t, "503", unknownRead.ServiceCode)
	s.evidence(t, "role-project-scope.json", map[string]any{
		"scope": "public", "private_projects": []string{}, "private_send": refused.Answer,
		"private_read_status": privateRead.ServiceCode, "unknown_send": unknown.Answer,
		"unknown_read_status": unknownRead.ServiceCode,
	})
}

func (s *scenario) actionCopies(t *testing.T, record rolelease.SendRecord) []uint64 {
	t.Helper()
	require.NotNil(t, record.Action)
	digest, err := rolelease.RecordDigest(record)
	require.NoError(t, err)
	_, js := s.roleStorage(t)
	info, err := js.StreamInfo("ENVOY_NOTIFICATIONS")
	require.NoError(t, err)
	var copies []uint64
	for seq := info.State.FirstSeq; seq != 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg("ENVOY_NOTIFICATIONS", seq)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		require.NoError(t, err)
		if msg.Subject != record.Action.Target {
			continue
		}
		if msg.Header.Get(native.HeaderPublicationDigest) == digest.String() {
			copies = append(copies, seq)
		}
	}
	return copies
}

type completionGate struct {
	hold        atomic.Bool
	held        atomic.Uint64
	captured    chan []byte
	listener    net.Listener
	mu          sync.Mutex
	connections []net.Conn
}

func (s *scenario) completionProxy(t *testing.T) *completionGate {
	t.Helper()
	gateway := strings.TrimSpace(mustDocker(t, "network", "inspect", "-f", "{{(index .IPAM.Config 0).Gateway}}", s.network()))
	require.NotEmpty(t, gateway, "the setup network %s has no bridge gateway", s.network())
	listener, err := net.Listen("tcp", net.JoinHostPort(gateway, "0"))
	require.NoError(t, err)
	gate := &completionGate{listener: listener, captured: make(chan []byte, 1)}
	backend := "127.0.0.1:" + s.published(t, "nats", "4222/tcp")
	go func() {
		for {
			down, err := listener.Accept()
			if err != nil {
				return
			}
			go gate.forward(down, backend)
		}
	}()
	original := s.override
	raw, err := os.ReadFile(original)
	require.NoError(t, err)
	var override map[string]any
	require.NoError(t, json.Unmarshal(raw, &override))
	services := override["services"].(map[string]any)
	service := services["listener"].(map[string]any)
	service["environment"] = map[string]string{"NATS_URLS": "nats://" + listener.Addr().String()}
	path := filepath.Join(t.TempDir(), "completion-proxy.json")
	raw, err = json.Marshal(override)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o600))
	s.override = path
	stdout, stderr, err := s.composeRun(commandBound, "up", "-d", "--no-deps", "--force-recreate", "listener")
	require.NoError(t, err, "start real listener through completion proxy: %s%s", stdout, stderr)
	s.ids["listener"] = s.containers(t)["listener"].ID
	t.Cleanup(func() {
		s.override = original
		if stdout, stderr, err := s.composeRun(commandBound, "up", "-d", "--no-deps", "--force-recreate", "listener"); err != nil {
			t.Errorf("restore direct listener connection: %v\n%s%s", err, stdout, stderr)
		} else if c, ok := s.containers(t)["listener"]; ok {
			s.ids["listener"] = c.ID
		}
		_ = gate.listener.Close()
		gate.mu.Lock()
		for _, conn := range gate.connections {
			_ = conn.Close()
		}
		gate.mu.Unlock()
		s.waitReady(t, readyBound, "after restoring direct listener connection")
	})
	s.waitReady(t, readyBound, "through the completion proxy")
	return gate
}

func (g *completionGate) forward(down net.Conn, backend string) {
	defer down.Close()
	up, err := net.DialTimeout("tcp", backend, 10*time.Second)
	if err != nil {
		return
	}
	defer up.Close()
	g.mu.Lock()
	g.connections = append(g.connections, down, up)
	g.mu.Unlock()
	go func() {
		_, _ = io.Copy(down, up)
		_ = down.Close()
	}()
	reader := bufio.NewReader(down)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		var payload []byte
		if len(fields) > 0 && slices.Contains([]string{"PUB", "HPUB"}, fields[0]) {
			if len(fields) < 3 {
				return
			}
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil || size < 0 {
				return
			}
			payload = make([]byte, size+2)
			if _, err = io.ReadFull(reader, payload); err != nil {
				return
			}
			if strings.HasPrefix(fields[1], "envoy.roles.v1.complete.listener.") && g.hold.Load() {
				headerSize := 0
				if fields[0] == "HPUB" {
					headerSize, err = strconv.Atoi(fields[len(fields)-2])
					if err != nil || headerSize < 0 || headerSize > size {
						return
					}
				}
				g.held.Add(1)
				select {
				case g.captured <- slices.Clone(payload[headerSize:size]):
				default:
				}
				continue
			}
		}
		if _, err = io.WriteString(up, line); err != nil {
			return
		}
		if len(payload) > 0 {
			if _, err = up.Write(payload); err != nil {
				return
			}
		}
	}
}
