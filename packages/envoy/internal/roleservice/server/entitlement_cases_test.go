package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/topology"
)

const (
	publicProject = "OTHER"
	everyIssue    = "notifications.dispatch.issue.>"
	nativePath    = "native"
)

var projectOwners = []struct{ project, owner string }{
	{privateProject, privateOwner}, {publicProject, fullMember}, {openProject, fullMember},
}

// TestAPrivateProjectsMessageReachesOnlyASessionThatMaySeeTheProject has one session for each of three persons: the
// owner of the private project, a full member who is not on its list, and a limited member. Each message of the private
// project goes ahead of one that all three may see, so a session that has the later one has all that it will get.
func TestAPrivateProjectsMessageReachesOnlyASessionThatMaySeeTheProject(t *testing.T) {
	t.Parallel()
	p := startMailPrograms(t)
	readers := []*reader{
		p.newReader(t, "ses_owner", privateWorkerAccount, launcherAccount, privateProject, publicProject, openProject),
		p.newReader(t, "ses_full_member", openWorkerAccount, daemonAccount, publicProject, openProject),
		p.newReader(t, "ses_limited_member", limitedWorkerAccount, daemonAccount, openProject),
	}
	for _, r := range readers {
		p.startReader(t, r)
	}
	t.Run("live-mail", func(t *testing.T) {
		comments := p.commentInEachProject(t)
		for _, r := range readers {
			r.getsItsOwn(t, comments)
			r.awaitMailbox(t, "to count a live copy", func(b nativeclient.MailboxStatus) bool { return b.CameLive > 0 })
		}
	})
	t.Run("role-mail", func(t *testing.T) {
		for _, r := range readers {
			var comments []said
			for _, project := range []string{privateProject, openProject} {
				item := commentIn(t, project, r.role)
				answer := p.dispatch.send(t, item)
				require.Contains(t, []string{native.RoleSendOutcomeStored, native.RoleSendOutcomeDelivered}, answer.Outcome, "%+v", answer)
				comments = append(comments, said{project, item.PayloadSummary})
			}
			r.getsItsOwn(t, comments)
		}
	})
	t.Run("missed-mail", func(t *testing.T) {
		for _, r := range readers {
			r.stop(t)
		}
		comments := p.commentInEachProject(t)
		for _, r := range readers {
			p.awaitStored(t, native.MailboxStream, native.SessionMailboxPrefix+r.id+".>", comments[len(comments)-1])
			p.startReader(t, r)
			r.getsItsOwn(t, comments)
			box := r.awaitMailbox(t, "to count each missed copy", func(b nativeclient.MailboxStatus) bool {
				return b.CameLive+b.CameByPage >= uint64(len(r.sees))
			})
			require.Zero(t, box.CameLive, "the live copies of %s", r.id)
		}
	})
}

func startMailPrograms(t *testing.T) *programs {
	t.Helper()
	p := newHub(t, hubServers, func(servers []string) string { return strings.Join(servers, ",") })
	p.makeMailStores(t)
	p.makeRoleStores(t, roles.GroupListener)
	secret := filepath.Join(p.dir, "sign-in")
	require.NoError(t, os.WriteFile(secret, []byte("example"), 0o600))
	p.startAuthService(t, testpg.URL(t),
		"BROKER_SIGNIN=",
		"BROKER_SIGNIN_ISSUER=https://signin.example",
		"BROKER_SIGNIN_CLIENT_ID=example-client",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE="+secret,
		"BROKER_SIGNIN_DOMAIN=example.com",
		"BROKER_MACHINE_LOGIN_URL=https://dispatch.example/credentials/machine",
		"BROKER_NATS_SESSION_PROFILES=legacy,"+nativePath,
		"BROKER_NATS_NEW_SESSION_PATH="+nativePath,
		"BROKER_NATS_NATIVE_INSTALL=example-host 1.2.3",
	)
	p.startDispatch(t)
	p.startRoleService(t, p.tokenFile(t, roleServiceAccount, hubAudience, ""))
	p.startListener(t)
	p.open = p.newSession(t, "ses_open", openWorkerAccount, daemonAccount)
	p.leaveTo(t, roles.Group{Side: roles.GroupService})
	p.dispatch = p.newDispatch(t)
	p.startMailServices(t)
	return p
}

func (p *programs) makeMailStores(t *testing.T) {
	t.Helper()
	log := rolestoretest.Configs()[bus.Stream]
	log.Subjects = append(log.Subjects, native.SessionListPrefix+">", native.DeadLetterPrefix+">")
	log.Discard, log.DenyDelete, log.DenyPurge = nats.DiscardNew, true, true
	rolestoretest.Make(t, p.cluster, p.admin, log)
	transfers := topology.Store{Bucket: &nats.KeyValueConfig{Bucket: native.TransfersBucket, History: 1, Storage: nats.FileStorage}}
	wanted := []string{
		native.MailboxStream, "KV_" + native.FanoutBucket, "KV_" + topology.FanoutLivenessBucket, "KV_" + topology.SessionRecordsBucket,
		"KV_" + topology.PrivateProjectsBucket, "KV_" + topology.PresenceBucket, "KV_" + native.TransfersBucket,
	}
	for _, store := range append(topology.Declared(), transfers) {
		if slices.Contains(wanted, store.Name()) {
			config := store.Config()
			config.MaxBytes = 64 << 20
			rolestoretest.Make(t, p.cluster, p.admin, config)
		}
	}
	for _, reader := range topology.FanoutReaders() {
		_, err := p.stream.AddConsumer(reader.Stream, &reader.Consumer.Config)
		require.NoError(t, err)
	}
	now := time.Now()
	running, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: now.Add(-time.Hour), Previous: now.Add(-time.Second)})
	require.NoError(t, err)
	rolestoretest.Put(t, p.admin, native.PresenceBucket, native.ReadServiceKey, running)
}

func (p *programs) startMailServices(t *testing.T) {
	t.Helper()
	token := p.tokenFile(t, mailAccount, hubAudience, "")
	p.startMailService(t, "envoy-fanout", "fanout", "ENVOY_FANOUT_HEALTH_PORT", "NATS_URLS="+p.hub, "ENVOY_FANOUT_NATS_TOKEN_FILE="+token)
	p.recordComparedLists(t)
	p.startMailService(t, "envoy-catchup", "catchup", "ENVOY_CATCHUP_HEALTH_PORT", "ENVOY_CATCHUP_NATS_URLS="+p.hub, "ENVOY_CATCHUP_NATS_TOKEN_FILE="+token)
}

func (p *programs) startMailService(t *testing.T, name, directory, portSetting string, settings ...string) {
	t.Helper()
	reservation, port, err := testport.Reserve(&syscall.SockaddrInet4{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Close(reservation) })
	command := exec.Command(program(t, name, directory))
	command.Env = append(settings, portSetting+"="+strconv.Itoa(port))
	showWhenFailed(t, name, cmdtest.Start(t, name, command))
	p.awaitReady(t, name, "http://127.0.0.1:"+strconv.Itoa(port))
}

func (p *programs) recordComparedLists(t *testing.T) {
	t.Helper()
	for slice := range native.FanoutSlices {
		key, err := native.FanoutPlaceKey(slice)
		require.NoError(t, err)
		testwait.Eventually(t, "fan-out's place on slice "+strconv.Itoa(slice), func() bool {
			_, found := p.newest(t, "KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+key)
			return found
		})
	}
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	require.NoError(t, err)
	kept, found := p.newest(t, "KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+key)
	require.True(t, found, "fan-out's name for the log")
	loss, err := native.DecodeFanoutLoss(kept)
	require.NoError(t, err)
	records, err := p.stream.StreamInfo("KV_" + topology.SessionRecordsBucket)
	require.NoError(t, err)
	compared, err := stores.EncodeCompared(stores.Compared{LogID: loss.StreamID + "." + loss.Value, RecordsID: records.Config.Metadata[bus.StreamIDMetadataKey]})
	require.NoError(t, err)
	duty, err := stores.EncodeDuty(stores.Duty{Holder: id.New(), Since: 1, DoneFor: compared, FirstSeen: compared})
	require.NoError(t, err)
	rolestoretest.Put(t, p.admin, topology.SessionRecordsBucket, "duty.lists", duty)
}

func (p *programs) startDispatch(t *testing.T, settings ...string) {
	t.Helper()
	home, held := t.TempDir(), cmdtest.HoldPort(t)
	command := exec.Command(program(t, "envoy-dispatch", "dispatch"))
	command.Dir = home
	p.database, p.issues = testpg.URL(t), "http://"+held.Addr
	command.Env = append([]string{
		"HOME=" + home,
		"TMPDIR=" + home,
		"XDG_CONFIG_HOME=" + home,
		"XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + p.database,
		"DISPATCH_SERVER_URL=" + p.issues,
		"DISPATCH_AGENT_TOKEN=example-agent-token",
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		"DISPATCH_PORT=" + strconv.Itoa(held.Port),
		"DISPATCH_WEB_DIST=" + home,
		"DISPATCH_PRIVATE_SWITCH=" + privateProject,
		"NATS_URLS=" + p.hub,
		natscred.ServiceTokenFileEnvVar + "=" + p.tokenFile(t, dispatchAccount, hubAudience, ""),
		"ENVOY_MACHINE_ID=" + dispatchIdentity,
	}, settings...)
	held.Pass(command, "DISPATCH_LISTEN_FD")
	showWhenFailed(t, "Dispatch", cmdtest.Start(t, "Dispatch", command))
	p.awaitReady(t, "Dispatch", p.issues)
	for _, of := range projectOwners {
		p.askDispatch(t, of.owner, http.MethodPost, "/api/v1/projects", map[string]any{"key": of.project, "name": of.project})
		p.askDispatch(t, of.owner, http.MethodPost, "/api/v1/issues", map[string]any{"project": of.project, "title": "An issue of " + of.project, "force": true})
	}
	p.askDispatch(t, projectOwners[0].owner, http.MethodPut, "/api/v2/projects/"+privateProject+"/access", map[string]any{"visibility": "private"})
}

func (p *programs) askDispatch(t *testing.T, person, method, path string, body any) {
	t.Helper()
	p.sendToDispatch(t, p.http, "X-Dispatch-User", person, method, path, body)
}

func (p *programs) sendToDispatch(t *testing.T, client *http.Client, header, caller, method, path string, body any) {
	t.Helper()
	data, err := json.Marshal(body)
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(testwait.Context(t), method, p.issues+path, bytes.NewReader(data))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(header, caller)
	status, answer, err := answerOf(client, request)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status/100*100, "%s %s by %s: %d %s", method, path, header, status, answer)
}

type said struct{ project, words string }

func (p *programs) commentInEachProject(t *testing.T) []said {
	t.Helper()
	var comments []said
	for _, of := range projectOwners {
		c, issue := said{of.project, "words " + id.New()}, of.project+"-1"
		p.askDispatch(t, of.owner, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": c.words})
		p.awaitStored(t, bus.Stream, contracts.DispatchIssueSubject(of.project, issue, "comment.created"), c)
		comments = append(comments, c)
	}
	return comments
}

func (p *programs) newest(t *testing.T, stream, subject string) (data []byte, found bool) {
	t.Helper()
	message, err := p.stream.GetLastMsg(stream, subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil, false
	}
	require.NoError(t, err)
	return message.Data, true
}

func (p *programs) awaitStored(t *testing.T, stream, subject string, c said) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to hold the comment of %s on %s", stream, c.project, subject), func() (string, bool) {
		data, _ := p.newest(t, stream, subject)
		return string(data), bytes.Contains(data, []byte(c.words))
	})
}

type reader struct {
	id, role string
	sees     []string
	rights   nativeclient.Rights
	servers  []string
	host     *readerHost
	session  *nativeclient.Session
}

func (p *programs) newReader(t *testing.T, sessionID, account, registrar string, sees ...string) *reader {
	t.Helper()
	client := p.signIn(t, sessionID, account, registrar, "legacy", nativePath)
	token, err := client.Token(testwait.Context(t))
	require.NoError(t, err)
	require.Equal(t, nativePath, token.Path, token.PathProblem)
	require.NotNil(t, token.PathPlace)
	scope, err := token.Authority()
	require.NoError(t, err)
	credential, _ := natscred.Session(client)
	rights, err := nativeclient.NewRights(sessionID, scope, credential)
	require.NoError(t, err)
	rights.PathChange = new(uint64(*token.PathPlace))
	r := &reader{id: sessionID, role: p.role(openProject), sees: sees, rights: rights, servers: strings.Split(p.hub, ","), host: &readerHost{
		mail: nativeclient.SessionMail{Changes: []nativeclient.TopicChange{{ID: id.New(), Topic: everyIssue}}, ListConfirmedAt: time.Now(), IsNew: true},
	}}
	t.Cleanup(func() {
		if r.session != nil {
			r.session.Close()
		}
		if t.Failed() {
			t.Logf("%s logged:\n%s", sessionID, &r.host.log)
		}
	})
	return r
}

func (p *programs) startReader(t *testing.T, r *reader) {
	t.Helper()
	role, err := contracts.RoleClaimOf(r.role)
	require.NoError(t, err)
	mail := r.host.stored()
	r.session, err = nativeclient.Start(nativeclient.Config{
		Session: r.id, ClientInstanceID: uuid.NewString(), Host: r.host, Rights: r.rights, Mail: &mail,
		Roles:    []nativeclient.Role{{Project: role.Project, Name: role.Role}},
		Dial:     nativeclient.NATS(nativeclient.NATSConfig{Servers: r.servers, Session: r.id, Name: "example-host"}),
		Presence: func() native.Presence { return native.Presence{Plugin: "example-host", Capabilities: []string{"btw"}} },
		Log:      slog.New(slog.NewJSONHandler(&r.host.log, nil)),
		Times:    nativeclient.Times{Heartbeat: 300 * time.Millisecond},
	})
	require.NoError(t, err)
	testwait.Until(t, r.id+" to follow "+everyIssue+" with no mail missing", func() (string, bool) {
		status, mail := r.session.MailStatus(), r.host.stored()
		return fmt.Sprintf("%+v", status), mail.List != nil && slices.Equal(mail.List.Topics, []string{everyIssue}) &&
			len(mail.Changes) == 0 && !status.NothingMissingAt[r.id].IsZero()
	})
}

func (r *reader) stop(t *testing.T) {
	t.Helper()
	r.host.confirmed(r.session.MailStatus().ListConfirmedAt)
	r.session.Stop(testwait.Context(t))
}

func (r *reader) getsItsOwn(t *testing.T, comments []said) {
	t.Helper()
	var want []string
	for _, c := range comments {
		if slices.Contains(r.sees, c.project) {
			want = append(want, c.project)
		}
	}
	last := comments[len(comments)-1].project
	got := testwait.Until(t, r.id+" to get the comment of "+last, func() ([]string, bool) {
		got := r.host.projectsOf(comments)
		return got, slices.Contains(got, last)
	})
	if !slices.Equal(want, got) {
		t.Errorf("%s got the comments of %q, want those of %q", r.id, got, want)
	}
}

func (r *reader) awaitMailbox(t *testing.T, what string, holds func(nativeclient.MailboxStatus) bool) nativeclient.MailboxStatus {
	t.Helper()
	return testwait.Until(t, r.id+" "+what, func() (nativeclient.MailboxStatus, bool) {
		box := r.session.MailStatus().Mailboxes[r.id]
		return box, holds(box)
	})
}

type readerHost struct {
	log logtest.Buffer

	mu    sync.Mutex
	mail  nativeclient.SessionMail
	known map[string]bool
	texts []string
}

func (h *readerHost) Give(_ context.Context, item nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	message, text := "", fmt.Sprintf("%+v", item)
	switch {
	case item.Copy != nil:
		message, text = item.Copy.ID, item.Copy.Body
	case item.Mail != nil && item.Mail.Message != nil:
		message, text = item.Mail.Message.Mail.MessageID, item.Mail.Message.Mail.Body
	}
	h.mu.Lock()
	if message == "" || !h.known[message] {
		h.texts = append(h.texts, text)
	}
	if h.known == nil {
		h.known = map[string]bool{}
	}
	h.known[message] = true
	h.mu.Unlock()
	answer(nativeclient.Handled)
	return nil
}

func (h *readerHost) Tell(word nativeclient.Word) { fmt.Fprintf(&h.log, "told %+v\n", word) }

func (h *readerHost) Save(_ context.Context, news nativeclient.SessionNews, stored func(error)) {
	fmt.Fprintf(&h.log, "saves %+v\n", news)
	h.mu.Lock()
	h.mail.Changes = slices.DeleteFunc(append(slices.Clone(news.Changes), h.mail.Changes...), func(c nativeclient.TopicChange) bool {
		return slices.Contains(news.Answered, c.ID)
	})
	if news.List != nil {
		h.mail.List, h.mail.IsNew = news.List, false
	}
	if news.PathChangeSaved != "" {
		h.mail.PathChangeSaved = news.PathChangeSaved
	}
	if news.ProjectRecord != "" {
		h.mail.ProjectRecord = news.ProjectRecord
	}
	h.mu.Unlock()
	stored(nil)
}

func (h *readerHost) WholeList(_ context.Context, answer func([]nativeclient.TopicChange, bool, error)) {
	answer(nil, false, nil)
}

func (h *readerHost) confirmed(at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.mail.ListConfirmedAt = at
}

func (h *readerHost) stored() nativeclient.SessionMail {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.mail
}

func (h *readerHost) projectsOf(comments []said) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var projects []string
	for _, text := range h.texts {
		for _, c := range comments {
			if strings.Contains(text, c.words) {
				projects = append(projects, c.project)
			}
		}
	}
	return projects
}
