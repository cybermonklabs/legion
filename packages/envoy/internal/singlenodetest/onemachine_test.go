//go:build onemachine

package singlenodetest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

type callReply struct {
	Status    int    `json:"status"`
	Body      string `json:"body"`
	Token     string `json:"token"`
	ExpiresAt string `json:"expiresAt"`
}

type filesReply struct {
	Entries []struct {
		Path string `json:"path"`
		Kind string `json:"kind"`
		Mode string `json:"mode"`
		UID  int    `json:"uid"`
	} `json:"entries"`
}

type readReply struct {
	Results []struct {
		Path string `json:"path"`
		Code string `json:"code"`
	} `json:"results"`
}

type codeReply struct {
	Code string `json:"code"`
}

type natsReply struct {
	Line  string `json:"line"`
	Error string `json:"error"`
	Seen  string `json:"seen"`
}

type httpReply struct {
	Status      int    `json:"status"`
	ContentType string `json:"contentType"`
	Body        string `json:"body"`
	Error       string `json:"error"`
}

type postgresReply struct {
	Kind           string `json:"kind"`
	Authentication int    `json:"authentication"`
	Code           string `json:"code"`
	Message        string `json:"message"`
	Error          string `json:"error"`
}

type tradeReply struct {
	Traded       bool   `json:"traded"`
	SocketStatus int    `json:"socketStatus"`
	Status       int    `json:"status"`
	Code         string `json:"code"`
	Said         string `json:"said"`
}

const hubRefusal = "-ERR 'Authorization Violation'"

func TestOneMachineComposeRoleSend(t *testing.T) {
	s := prepare(t)
	s.installSetup(t)
	s.bringUp(t)
	t.Run("live-holder", s.liveHolder)
	t.Run("no-holder", s.noHolder)
	t.Run("same-id", s.sameID)
	t.Run("both-routes", s.bothRoutes)
	t.Run("no-listener", s.noListener)
	t.Run("forged-hand-over", s.forgedHandOver)
	t.Run("running-hub", s.runningHub)
	t.Run("callout", s.callout)
	t.Run("database-user", s.databaseUser)
	t.Run("provisioning-rerun", s.provisioningRerun)
	t.Run("standalone-dispatch-credential", s.standaloneDispatchCredential)
	t.Run("private-project", s.privateProject)
	t.Run("local-user", s.localUser)
	t.Run("standalone-reconnect", s.standaloneReconnect)
	t.Run("renewal", s.renewal)
	t.Run("restart", s.restart)
}

func (s *scenario) runningHub(t *testing.T) {
	var varz struct {
		JetStream struct {
			Config *struct {
				SyncAlways bool `json:"sync_always"`
			} `json:"config"`
		} `json:"jetstream"`
	}
	s.monitorJSON(t, "/varz", &varz)
	require.NotNil(t, varz.JetStream.Config, "the running hub's /varz reports no JetStream")
	require.True(t, varz.JetStream.Config.SyncAlways, "the running hub's /varz reports no sync on every write: it runs without the configuration init rendered")
	for _, file := range []string{"rendered.conf", "nats.conf"} {
		require.Equal(t, s.exec(t, "nats", "cat", "/etc/envoy-hub/"+file), s.exec(t, "nats", "cat", "/run/envoy-hub-applied/"+file),
			"the hub runs another %s than init rendered", file)
	}
	applied := s.volumePath(t, "hub-applied") + "/rendered.conf"
	mustSudo(t, "truncate", "-s", "-1", applied)
	stdout, stderr, err := command(nil, commandBound, "docker", "start", "-a", s.ids["provision"])
	require.Equal(t, 1, exitCode(err), "the provisioning job ran against a hub on an older configuration: %s%s", stdout, stderr)
	require.Contains(t, stderr, "the hub runs an older configuration than init rendered")
	if stdout, stderr, err := s.composeRun(upBound, "restart", "nats"); err != nil {
		t.Fatalf("docker compose restart nats: %v\n%s%s", err, stdout, stderr)
	}
	s.waitReady(t, readyBound, "after the hub's restart")
	stdout, stderr, err = command(nil, upBound, "docker", "start", "-a", s.ids["provision"])
	require.NoError(t, err, "the provisioning job after the hub's restart: %s%s", stdout, stderr)
}

type hubConnection struct {
	IP    string `json:"ip"`
	Name  string `json:"name"`
	User  string `json:"authorized_user"`
	Start string `json:"start"`
}

func (s *scenario) hubConnections(t *testing.T) []hubConnection {
	t.Helper()
	var connz struct {
		Connections []hubConnection `json:"connections"`
	}
	s.monitorJSON(t, "/connz?auth=1&limit=1024", &connz)
	return connz.Connections
}

func (s *scenario) dispatchConnected(t *testing.T, when string) {
	t.Helper()
	var held []hubConnection
	require.True(t, testwait.Holds(opBound, time.Second, func() bool {
		held = s.hubConnections(t)
		return slices.ContainsFunc(held, func(c hubConnection) bool { return c.Name != "" && c.User == "dispatch/"+dispatchIdentity })
	}), "Dispatch holds no connection through the callout %s: %+v", when, held)
}

func (s *scenario) callout(t *testing.T) {
	users := map[string]string{
		s.address(t, "listener"):     "listener/" + machineID,
		s.address(t, "role-service"): "role-service/" + roleServiceAccount,
	}
	found := map[string][]string{}
	require.True(t, testwait.Holds(30*time.Second, time.Second, func() bool {
		clear(found)
		for _, connection := range s.hubConnections(t) {
			if want, ours := users[connection.IP]; ours {
				require.Equal(t, want, connection.User, "the auth callout's user of the connection %q", connection.Name)
				found[want] = append(found[want], connection.Name)
			}
		}
		return len(found) == len(users)
	}), "the hub holds connections of %v, want one or more of each of %v", found, users)
	require.Len(t, found["role-service/"+roleServiceAccount], 1, "the role service's connections")
	t.Logf("the connections through the callout: %v", found)
}

func (s *scenario) databaseUser(t *testing.T) {
	signedIn, err := s.psqlAs("broker-database", "broker", "broker", "SELECT current_user")
	require.NoError(t, err, "the auth service's user signs in to its database with its password file: %s", signedIn)
	require.Equal(t, "broker", strings.TrimSpace(signedIn))
	require.Equal(t, "broker,postgres", s.superuserQuery(t, "postgres",
		"SELECT string_agg(datname, ',' ORDER BY datname) FROM pg_database WHERE NOT datistemplate"), "the setup's databases")
	require.Equal(t, "broker,postgres", s.superuserQuery(t, "postgres",
		"SELECT string_agg(rolname, ',' ORDER BY rolname) FROM pg_roles WHERE rolcanlogin"), "the setup's database users")
	require.Equal(t, "f", s.superuserQuery(t, "postgres", "SELECT has_database_privilege('public', 'broker', 'CONNECT')"),
		"every database user may connect to the auth service's database")
}

func codes(t *testing.T, p *process, op string, paths ...string) map[string]string {
	t.Helper()
	var answered readReply
	p.do(t, map[string]any{"op": op, "paths": paths}, &answered)
	found := map[string]string{}
	for _, result := range answered.Results {
		found[result.Path] = result.Code
	}
	require.Len(t, found, len(paths))
	return found
}

func (s *scenario) closedFiles(t *testing.T) {
	probe, session, starter := s.startAs(t, probeUser), s.startSession(t), s.startAs(t, dispatchUser)
	private := filepath.Dir(s.dispatchDir)
	for path, code := range codes(t, probe, "enter", s.socketDir, private) {
		require.Equal(t, "EACCES", code, "another user of the machine enters %s", path)
	}
	require.Equal(t, "entered", codes(t, session, "enter", s.socketDir)[s.socketDir], "control: the sessions' user enters the socket's directory")
	require.Equal(t, "entered", codes(t, starter, "enter", private)[private], "control: the user who starts Dispatch enters the directory above its tokens")
	for _, row := range []struct {
		who  string
		p    *process
		want string
	}{{"another user of the machine", probe, "EACCES"}, {"control: the sessions' user", session, "connected"}} {
		var reached codeReply
		row.p.do(t, map[string]any{"op": "reach", "path": s.socketPath()}, &reached)
		require.Equal(t, row.want, reached.Code, "%s at the issuer's socket", row.who)
	}

	var files []string
	for _, volume := range []string{"hub-config", "callout-keys", "provision-seed", "issuer-key", "superuser-database", "broker-database"} {
		found := strings.Fields(mustSudo(t, "find", s.volumePath(t, volume), "-type", "f"))
		require.NotEmpty(t, found, "init wrote no file on the volume %s", volume)
		files = append(files, found...)
	}
	users := map[string]*process{"another user of the machine": probe, "the sessions' user": session}
	opened := s.root + "/opened"
	mustSudo(t, "install", "-d", "-m", "0755", opened)
	for i, file := range files {
		alone := fmt.Sprintf("%s/%d", opened, i)
		mustSudo(t, "touch", alone)
		mustSudo(t, "mount", "--bind", file, alone)
		t.Cleanup(func() { mustSudo(t, "umount", alone) })
		for who, p := range users {
			for path, code := range codes(t, p, "read", file, alone) {
				require.Equal(t, "EACCES", code, "%s reads %s at %s", who, file, path)
			}
		}
		mustSudo(t, "chmod", "0644", file)
		code := codes(t, probe, "read", alone)[alone]
		mustSudo(t, "chmod", "0600", file)
		require.Equal(t, "read", code, "control: another user of the machine reads %s with mode 0644", file)
	}
	tokens := []string{s.dispatchDir + "/token", s.settings["ENVOY_ACCOUNT_TOKEN_DIR"] + "/token"}
	for who, p := range users {
		for path, code := range codes(t, p, "read", tokens...) {
			require.Equal(t, "EACCES", code, "%s reads %s", who, path)
		}
	}
}

func (s *scenario) standaloneDispatchCredential(t *testing.T) {
	s.startDispatch(t)
	dispatch := s.dispatchContainer(t)
	require.True(t, dispatch.State.Running, "the Dispatch process is not running")
	require.NotEmpty(t, dispatch.Config.User)
	require.NotContains(t, []string{"0", "0:0", "root"}, dispatch.Config.User, "Dispatch runs as root")
	require.Contains(t, strings.Join(dispatch.Config.Entrypoint, " "), "/usr/local/bin/envoy-dispatch")
	require.Equal(t, "envoy-dispatch", strings.TrimSpace(mustDocker(t, "exec", s.dispatchID, "cat", "/proc/1/comm")))
	require.Equal(t, "/run/dispatch-nats/token", strings.TrimSpace(mustDocker(t, "exec", s.dispatchID, "printenv", "NATS_SERVICE_TOKEN_FILE")))
	require.Equal(t, "/run/envoy-listener/token", strings.TrimSpace(mustDocker(t, "exec", s.dispatchID, "sh", "-c",
		`tr '\0' '\n' </proc/1/environ | while IFS= read -r entry; do case "$entry" in ENVOY_ACCOUNT_TOKEN_FILE=*) printf '%s\n' "${entry#*=}";; esac; done`)))
	binds := map[string]string{}
	for _, mount := range dispatch.Mounts {
		if mount.Type != "bind" {
			require.Equal(t, "/home/envoy/.local/share/dispatch", mount.Destination, "Dispatch mounts another service's volume")
			continue
		}
		require.False(t, mount.RW, "Dispatch has a writable credential bind")
		binds[mount.Destination] = mount.Source
	}
	require.Equal(t, map[string]string{
		"/run/dispatch-nats":             s.dispatchDir,
		"/run/envoy-listener":            s.settings["ENVOY_ACCOUNT_TOKEN_DIR"],
		"/run/envoy-listener-file/token": "/dev/null",
	}, binds, "Dispatch mounts another service's credential or does not bind both directories")
	require.NotEqual(t, binds["/run/dispatch-nats"], binds["/run/envoy-listener"])
	require.Equal(t, []string{"token"}, strings.Fields(mustDocker(t, "exec", s.dispatchID, "find", "/run/dispatch-nats", "-maxdepth", "1", "-type", "f", "!", "-name", ".*", "-printf", "%f\n")))
	require.Equal(t, []string{"token"}, strings.Fields(mustDocker(t, "exec", s.dispatchID, "find", "/run/envoy-listener", "-maxdepth", "1", "-type", "f", "!", "-name", ".*", "-printf", "%f\n")))
	s.evidence(t, "dispatch-token-binds.json", map[string]any{
		"container": s.dispatchID, "user": dispatch.Config.User, "binds": binds,
		"runtime_listener_file": "/run/envoy-listener/token", "runtime_nats_file": "/run/dispatch-nats/token",
	})
	s.dispatchConnected(t, "after its start")
}

func (s *scenario) tokenFiles(t *testing.T) {
	session, dispatch := s.startSession(t), s.dispatchContainer(t)
	called := s.call(t, session, "token-files-"+word(t))
	require.Equal(t, 2, called.Status/100, "the listener refused the session's broker token: %d %s", called.Status, called.Body)

	var listed filesReply
	session.do(t, map[string]any{"op": "files", "dir": "/home/" + sessionsUser}, &listed)
	uid := s.uid(t, sessionsUser)
	modes := map[string]string{}
	for _, entry := range listed.Entries {
		modes[entry.Path] = entry.Kind + " " + entry.Mode + " " + strconv.Itoa(entry.UID)
	}
	require.Equal(t, fmt.Sprintf("dir 700 %d", uid), modes[s.keyDir()], "the sessions' key directory")
	require.Equal(t, fmt.Sprintf("file 600 %d", uid), modes[s.keyDir()+"/key.pem"], "the session's key")
	require.Contains(t, modes, s.signInPath, "the person's sign-in record in the session's state directory")

	containers := s.containers(t)
	owners := map[string][]string{}
	var sources []string
	for service, c := range containers {
		for _, mount := range c.Mounts {
			key := mount.Name
			if mount.Type == "bind" {
				key = mount.Source
			}
			owners[key] = append(owners[key], service)
			if !slices.Contains(sources, mount.Source) {
				sources = append(sources, mount.Source)
			}
			require.False(t, strings.HasPrefix(mount.Source, "/home/"+sessionsUser), "%s mounts %s, in the sessions' user's home", service, mount.Source)
		}
	}
	for _, mount := range dispatch.Mounts {
		key := mount.Name
		if mount.Type == "bind" {
			key = mount.Source
		}
		owners[key] = append(owners[key], "dispatch")
		if mount.Source != "/dev/null" && !slices.Contains(sources, mount.Source) {
			sources = append(sources, mount.Source)
		}
		require.False(t, strings.HasPrefix(mount.Source, "/home/"+sessionsUser), "Dispatch mounts the session's home")
	}
	for mount, want := range map[string][]string{
		s.config.Volumes["listener-token"].Name:     {"init", "issuer", "listener"},
		s.config.Volumes["role-service-token"].Name: {"init", "issuer", "role-service"},
		s.config.Volumes["provision-seed"].Name:     {"init", "provision"},
		s.config.Volumes["issuer-key"].Name:         {"init", "issuer"},
		s.dispatchDir:                               {"dispatch", "issuer"},
		s.settings["ENVOY_ACCOUNT_TOKEN_DIR"]:       {"dispatch", "issuer"},
		s.socketDir:                                 {"issuer"},
	} {
		slices.Sort(owners[mount])
		require.Equal(t, want, owners[mount], "the containers that mount %s", mount)
	}

	roleService := containers["role-service"]
	require.Equal(t, s.settings["ENVOY_UID"]+":"+s.settings["ENVOY_GID"], roleService.Config.User, "the role service's user")
	require.Len(t, roleService.Mounts, 1, "the role service mounts more than its token")
	require.False(t, roleService.Mounts[0].RW, "the role service can write its token's volume")

	held := strings.Split(strings.TrimSuffix(mustSudo(t, append(append([]string{"find"}, sources...), "-type", "f", "!", "-name", ".*", "-print0")...), "\x00"), "\x00")
	for _, file := range []string{
		s.volumePath(t, "listener-token") + "/nats",
		s.volumePath(t, "listener-token") + "/broker",
		s.volumePath(t, "role-service-token") + "/nats",
		s.volumePath(t, "provision-seed") + "/buckets.seed",
		s.volumePath(t, "broker-database") + "/pgpass",
		s.volumePath(t, "issuer-key") + "/key.pem",
		s.dispatchDir + "/token",
		s.settings["ENVOY_ACCOUNT_TOKEN_DIR"] + "/token",
	} {
		require.Contains(t, held, file, "the setup holds no file %s", file)
	}
	var read readReply
	session.do(t, map[string]any{"op": "read", "paths": held}, &read)
	require.Len(t, read.Results, len(held))
	for _, result := range read.Results {
		require.Equal(t, "EACCES", result.Code, "the session's read of %s, a file a service of the setup mounts", result.Path)
	}
	s.evidence(t, "dispatch-session-refusals.json", read)
}

func (s *scenario) refusedInstall(t *testing.T, reason string, args ...string) {
	t.Helper()
	stdout, stderr, err := command(nil, commandBound, "sudo", append([]string{"-n", s.composeDir + "/single-node-install.sh"}, args...)...)
	t.Logf("sudo single-node-install.sh %s:\n%s%s", strings.Join(args, " "), stdout, stderr)
	require.Equal(t, 1, exitCode(err), "the install script took %s", strings.Join(args, " "))
	require.Contains(t, stderr, "single-node-install: refused: ", "the install script failed without its refusal")
	require.Contains(t, stderr, reason, "the install script refused %s for another reason", strings.Join(args, " "))
}

func (s *scenario) envFileWith(t *testing.T, setting string) string {
	t.Helper()
	staged, refused := filepath.Join(t.TempDir(), "env"), s.composeDir+"/refused.env"
	require.NoError(t, os.WriteFile(staged, []byte(mustSudo(t, "cat", s.envFile)+"\n"+setting+"\n"), 0o600))
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0644", staged, refused)
	t.Cleanup(func() { mustSudo(t, "rm", "-f", refused) })
	return refused
}

func (s *scenario) installRefusals(t *testing.T) {
	users := []string{"--sessions-user", sessionsUser, "--dispatch-user", dispatchUser}
	writable, readable, tmpfs := s.root+"/writable", s.root+"/readable", s.root+"/tmpfs"
	mustSudo(t, "install", "-d", "-o", probeUser, "-g", probeUser, "-m", "0755", writable)
	mustSudo(t, "install", "-d", "-m", "0755", readable, tmpfs)
	mustSudo(t, "mount", "-t", "tmpfs", "-o", "size=1m,mode=0755", "tmpfs", tmpfs)
	defer mustSudo(t, "umount", tmpfs)
	for _, refused := range []struct{ stateDir, reason string }{
		{writable + "/envoy", writable + ", which holds " + writable + "/envoy, can be written by the user " + probeUser},
		{tmpfs + "/envoy", "tmpfs"},
		{fmt.Sprintf("/run/user/%d/envoy", s.uid(t, sessionsUser)), "/run"},
	} {
		s.refusedInstall(t, refused.reason, append(slices.Clone(users), "--state-dir", refused.stateDir)...)
		_, _, err := command(nil, commandBound, "sudo", "-n", "test", "-e", refused.stateDir)
		require.Error(t, err, "the install script made %s, which it refused", refused.stateDir)
	}

	probe := s.startAs(t, probeUser)
	require.Equal(t, "entered", codes(t, probe, "enter", readable)[readable], "control: another user of the machine can read the token directory %s", readable)
	env := s.envFileWith(t, "DISPATCH_NATS_TOKEN_DIR="+readable)
	s.refusedInstall(t, "sets DISPATCH_NATS_TOKEN_DIR to "+readable+", and this installation's is "+s.dispatchDir,
		append(slices.Clone(users), "--state-dir", s.stateDir, "--env-file", env)...)
	s.refusedInstall(t, "is the sessions' user "+sessionsUser, "--sessions-user", sessionsUser, "--dispatch-user", sessionsUser, "--state-dir", s.stateDir)
}

func (s *scenario) localUser(t *testing.T) {
	t.Run("Postgres", s.postgresSignIn)
	t.Run("Docker-group", s.dockerGroup)
	t.Run("closed-files", s.closedFiles)
	t.Run("token-files", s.tokenFiles)
	t.Run("token-scan", s.tokenScan)
	t.Run("install-refusals", s.installRefusals)
	require.True(t, s.dispatchContainer(t).State.Running, "up-dispatch.sh did not leave Dispatch running")
	s.publishedRefusals(t, s.startAs(t, probeUser))

	var traded struct {
		OtherKey tradeReply `json:"otherKey"`
		OwnKey   tradeReply `json:"ownKey"`
	}
	s.startSession(t).do(t, map[string]any{"op": "other-key", "session": "other-key-" + word(t)}, &traded)
	require.Equal(t, 200, traded.OtherKey.SocketStatus, "the issuer's socket did not answer the session a pod token: %s", traded.OtherKey.Said)
	require.False(t, traded.OtherKey.Traded, "the auth service traded the session's pod token for a holder of another key")
	require.GreaterOrEqual(t, traded.OtherKey.Status, 400, "the trade with another key failed without the auth service's refusal: %s", traded.OtherKey.Said)
	t.Logf("the auth service refused the pod token with another key: %d %s %s", traded.OtherKey.Status, traded.OtherKey.Code, traded.OtherKey.Said)
	require.True(t, traded.OwnKey.Traded, "the auth service refused the same session's pod token with its own key: %d %s", traded.OwnKey.Status, traded.OwnKey.Said)
}

func (s *scenario) publishedRefusals(t *testing.T, probe *process) {
	published := map[string][]string{}
	for service, c := range s.containers(t) {
		for port, bindings := range c.HostConfig.PortBindings {
			for _, binding := range bindings {
				published[service] = append(published[service], port+" on "+binding.HostIP)
			}
		}
	}
	require.Equal(t, map[string][]string{
		"nats":     {"4222/tcp on 127.0.0.1"},
		"broker":   {"9030/tcp on 127.0.0.1"},
		"listener": {"9020/tcp on 127.0.0.1"},
	}, published, "the ports the setup publishes")

	var hub natsReply
	probe.do(t, map[string]any{"op": "nats", "host": "127.0.0.1", "port": s.published(t, "nats", "4222/tcp")}, &hub)
	require.Equal(t, hubRefusal, hub.Line, "the hub's answer to a connection with no credential (error %q, read %q)", hub.Error, hub.Seen)
	var listener httpReply
	probe.do(t, map[string]any{"op": "http", "method": "GET", "url": s.listenerURL(t, "/v1/sessions")}, &listener)
	require.Equal(t, 401, listener.Status, "the listener's answer to a request with no credential: %s %s", listener.Error, listener.Body)
	var listenerRefusal struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(listener.Body), &listenerRefusal), "the listener's 401 is not its own JSON refusal: %s", listener.Body)
	require.Equal(t, "unauthorized", listenerRefusal.Error, "the listener's 401 is not its own refusal: %s", listener.Body)
	var broker httpReply
	probe.do(t, map[string]any{"op": "http", "method": "POST", "url": s.brokerURL(t, "/v1/oauth/token"),
		"form": map[string]string{"grant_type": "urn:ietf:params:oauth:grant-type:token-exchange"}}, &broker)
	require.Contains(t, []int{400, 401}, broker.Status, "the auth service's answer to a token request with no credential: %s %s", broker.Error, broker.Body)
	var oauthRefusal struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(broker.Body), &oauthRefusal), "the auth service's refusal is no OAuth error: %s", broker.Body)
	require.NotEmpty(t, oauthRefusal.Error, "the auth service's refusal names no OAuth error: %s", broker.Body)

	hubAddress := s.address(t, "nats")
	var inside natsReply
	probe.do(t, map[string]any{"op": "nats", "host": hubAddress, "port": "4222"}, &inside)
	require.Equal(t, hubRefusal, inside.Line, "the hub at its address %s on the setup's network (error %q)", hubAddress, inside.Error)
	for _, at := range []string{"http://127.0.0.1:8222/varz", "http://" + hubAddress + ":8222/varz"} {
		var read httpReply
		probe.do(t, map[string]any{"op": "http", "method": "GET", "url": at}, &read)
		require.NotEmpty(t, read.Error, "a process with no credential read the hub's monitor at %s: %d %s", at, read.Status, read.Body)
	}

	hubURL := "nats://127.0.0.1:" + s.published(t, "nats", "4222/tcp")
	dispatchToken := strings.TrimSpace(mustSudo(t, "cat", s.dispatchDir+"/token"))
	admitted, err := nats.Connect(hubURL, nats.UserInfo(natscred.ServiceUser, dispatchToken), nats.NoReconnect(), nats.Timeout(10*time.Second))
	require.NoError(t, err, "the hub refused Dispatch's NATS token, so its refusal of another token proves nothing")
	admitted.Close()
	accountDir := s.settings["ENVOY_ACCOUNT_TOKEN_DIR"]
	require.NotEmpty(t, accountDir, "the env file names no ENVOY_ACCOUNT_TOKEN_DIR")
	listenerToken := strings.TrimSpace(mustSudo(t, "cat", accountDir+"/token"))
	refusedConnection, err := nats.Connect(hubURL, nats.UserInfo(natscred.ServiceUser, listenerToken), nats.NoReconnect(), nats.Timeout(10*time.Second))
	if err == nil {
		refusedConnection.Close()
	}
	require.ErrorIs(t, err, nats.ErrAuthorization, "the hub's answer to Dispatch's listener token, whose audience is not the callout's")
}

func (s *scenario) postgresSignIn(t *testing.T) {
	database := s.address(t, "postgres")
	for user, p := range map[string]*process{sessionsUser: s.startSession(t), probeUser: s.startAs(t, probeUser)} {
		for _, role := range [][2]string{{"postgres", "postgres"}, {"broker", "broker"}} {
			var answer postgresReply
			p.do(t, map[string]any{"op": "postgres", "host": database, "port": "5432", "user": role[0], "database": role[1]}, &answer)
			require.Empty(t, answer.Error, "%s's sign-in to Postgres at %s as %s got no answer from Postgres", user, database, role[0])
			asked := answer.Kind == "R" && slices.Contains([]int{3, 5, 10}, answer.Authentication)
			refused := answer.Kind == "E" && (answer.Code == "28P01" || answer.Code == "28000")
			require.True(t, asked || refused, "Postgres answered %s's sign-in as %s with no password with %+v, neither its password request nor its authentication error", user, role[0], answer)
		}
	}
}

func (s *scenario) dockerGroup(t *testing.T) {
	socket := strings.TrimPrefix(os.Getenv("DOCKER_HOST"), "unix://")
	if socket == "" {
		socket = "/var/run/docker.sock"
	}
	info, err := os.Stat(socket)
	require.NoError(t, err)
	group := strconv.FormatUint(uint64(info.Sys().(*syscall.Stat_t).Gid), 10)
	for user, p := range map[string]*process{sessionsUser: s.startSession(t), probeUser: s.startAs(t, probeUser)} {
		require.NotContains(t, strings.Fields(must(t, "id", "-G", user)), group, "%s is in the group %s, which owns the Docker socket, by the account files", user, group)
		var running struct {
			UID    int      `json:"uid"`
			Groups []string `json:"groups"`
		}
		p.do(t, map[string]any{"op": "groups"}, &running)
		require.Equal(t, s.uid(t, user), running.UID, "%s's process runs under another uid", user)
		require.NotContains(t, running.Groups, group, "%s's running process is in the group %s, which owns the Docker socket", user, group)
	}
}

func (s *scenario) standaloneReconnect(t *testing.T) {
	probe := s.startAs(t, probeUser)
	floor, err := os.ReadFile("/proc/sys/net/ipv4/ip_unprivileged_port_start")
	require.NoError(t, err)
	hubPort := s.published(t, "nats", "4222/tcp")
	port, err := strconv.Atoi(hubPort)
	require.NoError(t, err)
	unprivileged, err := strconv.Atoi(strings.TrimSpace(string(floor)))
	require.NoError(t, err)
	require.Less(t, port, unprivileged, "the hub's published port is not below the floor of unprivileged ports")
	above, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	free := strconv.Itoa(above.Addr().(*net.TCPAddr).Port)
	require.NoError(t, above.Close())
	var squat, control codeReply
	func() {
		mustDocker(t, "stop", s.ids["nats"])
		defer mustDocker(t, "start", s.ids["nats"])
		probe.do(t, map[string]any{"op": "bind", "host": "127.0.0.1", "port": hubPort}, &squat)
		probe.do(t, map[string]any{"op": "bind", "host": "127.0.0.1", "port": free}, &control)
	}()
	s.waitReady(t, readyBound, "after the hub started again")
	require.Equal(t, "bound", control.Code, "the probe could not bind a port above the floor, %s, so its refusal proves nothing", free)
	require.Equal(t, "EACCES", squat.Code, "with the hub stopped, another user's process took its published port %s", hubPort)
	s.dispatchConnected(t, "after the hub started again")
	s.refusedInstall(t, fmt.Sprintf("sets NATS_PORT to %d, at or above net.ipv4.ip_unprivileged_port_start", unprivileged),
		"--sessions-user", sessionsUser, "--dispatch-user", dispatchUser, "--state-dir", s.stateDir,
		"--env-file", s.envFileWith(t, "NATS_PORT="+strconv.Itoa(unprivileged)))
}

func (s *scenario) tokenScan(t *testing.T) {
	session := s.startSession(t)
	id := "token-scan-" + word(t)
	called := s.call(t, session, id)
	require.Equal(t, 2, called.Status/100, "the listener refused the session's broker token: %d %s", called.Status, called.Body)
	var current struct {
		AccessToken string `json:"accessToken"`
	}
	session.do(t, map[string]any{"op": "token", "session": id}, &current)
	require.NotEmpty(t, current.AccessToken)
	var scanned struct {
		Dirs    int      `json:"dirs"`
		Files   int      `json:"files"`
		JWT     []string `json:"jwt"`
		Held    []string `json:"held"`
		Skipped []struct {
			Path string `json:"path"`
			Why  string `json:"why"`
		} `json:"skipped"`
		ListedMs int `json:"listedMs"`
		WalkedMs int `json:"walkedMs"`
		Ms       int `json:"ms"`
	}
	session.doWithin(t, scanBound, map[string]any{
		"op": "scan", "roots": []string{"/", "/dev/shm", "/run", "/tmp", "/var/tmp"},
		"since": s.started.Unix() - 1, "tokens": []string{current.AccessToken},
	}, &scanned)
	t.Logf("the scan listed %d directories the sessions' user owns or can write in %d ms, found %d files in them by %d ms, and read them by %d ms",
		scanned.Dirs, scanned.ListedMs, scanned.Files, scanned.WalkedMs, scanned.Ms)
	for _, skipped := range scanned.Skipped {
		t.Logf("the scan did not read %s: %s", skipped.Path, skipped.Why)
	}
	require.Positive(t, scanned.Files, "the scan found no file the sessions' user owns or wrote")
	require.Empty(t, scanned.JWT, "files the sessions' user can write hold a JWT")
	require.Empty(t, scanned.Held, "files the sessions' user can write hold the session's current access token")
	var keys filesReply
	session.do(t, map[string]any{"op": "files", "dir": s.keyDir()}, &keys)
	var names []string
	for _, entry := range keys.Entries {
		names = append(names, entry.Path)
	}
	require.Equal(t, []string{s.keyDir(), s.keyDir() + "/key.pem"}, names, "the sessions' key directory holds more than the key")
}

func (s *scenario) provisioningRerun(t *testing.T) {
	stores := s.hubStores(t)
	before := s.containers(t)
	stdout, stderr, err := command(nil, upBound, "docker", "start", "-a", s.ids["provision"])
	t.Logf("the provisioning job, run again (error %v):\n%s%s", err, stdout, stderr)
	code, err := strconv.Atoi(strings.TrimSpace(mustDocker(t, "inspect", "-f", "{{.State.ExitCode}}", s.ids["provision"])))
	require.NoError(t, err)
	require.Zero(t, code, "the provisioning job, run again over the store it provisioned, exited %d", code)
	require.Equal(t, stores, s.hubStores(t), "the rerun changed the hub's stores")
	after := s.containers(t)
	for service, c := range before {
		if !c.longRunning() {
			continue
		}
		require.True(t, after[service].State.Running, "%s stopped during the rerun", service)
		require.Equal(t, c.State.StartedAt, after[service].State.StartedAt, "%s started again during the rerun", service)
		require.Equal(t, c.RestartCount, after[service].RestartCount, "%s restarted during the rerun", service)
	}
	s.waitReady(t, readyBound, "after the rerun")
}

func (s *scenario) renewal(t *testing.T) {
	client := s.startSession(t)
	session := "renewal-" + word(t)
	first := s.call(t, client, session)
	require.Equal(t, 2, first.Status/100, "the listener refused the session's first broker token: %d %s", first.Status, first.Body)
	_, firstSend := s.storedRole(t, client, session, "before the renewal")
	roleTokenFile := s.volumePath(t, "role-service-token") + "/nats"
	roleToken, roleBefore := strings.TrimSpace(mustSudo(t, "cat", roleTokenFile)), s.containers(t)["role-service"]
	traded := time.Now()
	registered := s.registrationEnd(t, session)
	require.Positive(t, registered, "the session's first trade registered no session %s", session)
	end := parseTime(t, first.ExpiresAt, "the end of the session's first access token")
	listenerStarted := parseTime(t, s.containers(t)["listener"].State.StartedAt, "the listener's start")
	require.False(t, s.dispatchEnd.IsZero(), "standalone-dispatch-credential did not record Dispatch's first listener token")
	dispatchBefore := s.dispatchContainer(t)
	dispatchStarted := parseTime(t, dispatchBefore.State.StartedAt, "Dispatch's start")
	for _, other := range []time.Time{traded.Add(issuerLifetime), listenerStarted.Add(2 * issuerLifetime), tokenEnd(t, roleToken), s.dispatchEnd, dispatchStarted.Add(issuerLifetime)} {
		if other.After(end) {
			end = other
		}
	}
	waitPast(t, end.Add(5*time.Second),
		"the end of the session's first access token and pod token, of every service's first token and of the listener's first two tokens")

	second := s.call(t, client, session)
	require.Equal(t, 2, second.Status/100, "after every first token ended, the listener refused the session's current broker token: %d %s", second.Status, second.Body)
	require.NotEqual(t, first.Token, second.Token, "the session presented its first access token again, after it ended")
	renewed := s.registrationEnd(t, session)
	require.Greater(t, renewed, registered, "the session's registration did not move at its trade")
	require.NotEqual(t, roleToken, strings.TrimSpace(mustSudo(t, "cat", roleTokenFile)), "the issuer did not renew the role service's token")
	_, secondSend := s.storedRole(t, client, session, "after the renewal")
	require.NotEqual(t, firstSend.Token, secondSend.Token, "the session sent again under its first access token, after it ended")
	roleAfter := s.containers(t)["role-service"]
	require.Equal(t, roleBefore.State.StartedAt, roleAfter.State.StartedAt, "the role service restarted during token renewal")
	require.Equal(t, roleBefore.RestartCount, roleAfter.RestartCount, "the role service restarted during token renewal")
	s.dispatchConnected(t, "after every first token ended")
	s.dispatchRenewal(t, client, session)
	dispatchAfter := s.dispatchContainer(t)
	require.Equal(t, dispatchBefore.State.StartedAt, dispatchAfter.State.StartedAt, "Dispatch restarted during token renewal")
	require.Equal(t, dispatchBefore.RestartCount, dispatchAfter.RestartCount, "Dispatch restarted during token renewal")

	cleared := "renewal-cleared-" + word(t)
	require.Zero(t, s.registrationEnd(t, cleared), "the session id %s is registered before its first trade", cleared)
	switched := s.call(t, client, cleared)
	require.Equal(t, 2, switched.Status/100, "the listener refused the broker token of the session's new id: %d %s", switched.Status, switched.Body)
	require.NotEqual(t, second.Token, switched.Token, "the session's new id presented its old id's access token")
	require.Positive(t, s.registrationEnd(t, cleared), "the trade under the new id registered no session %s", cleared)
	s.storedRole(t, client, cleared, "under the session's new id")

	var listed filesReply
	client.do(t, map[string]any{"op": "files", "dir": "/home/" + sessionsUser}, &listed)
	held := false
	for _, entry := range listed.Entries {
		held = held || entry.Path == s.signInPath
	}
	require.True(t, held, "the person's sign-in record %s is gone", s.signInPath)
}

func (s *scenario) restart(t *testing.T) {
	client := s.startSession(t)
	session := "restart-" + word(t)
	before := s.call(t, client, session)
	require.Equal(t, 2, before.Status/100, "the listener refused the session's broker token before the stop: %d %s", before.Status, before.Body)
	accessEnd := parseTime(t, before.ExpiresAt, "the end of the access token the session traded before the stop")
	s.storedRole(t, client, session, "answered before the restart")
	waiting, _ := s.storedRole(t, client, session, "before the restart")
	containers := s.containers(t)
	oneShots := map[string]string{}
	for service, c := range containers {
		if !c.longRunning() {
			oneShots[service] = c.State.StartedAt
		}
	}
	if stdout, stderr, err := s.composeRun(upBound, "stop"); err != nil {
		t.Fatalf("docker compose stop: %v\n%s%s", err, stdout, stderr)
	}
	waitPast(t, time.Now().Add(issuerLifetime+10*time.Second), "the end of every token on disk")

	order := startOrder(s.config.Services)
	slices.Reverse(order)
	var started []string
	for _, service := range order {
		if c, found := containers[service]; found && c.longRunning() {
			mustDocker(t, "start", c.ID)
			started = append(started, service)
		}
	}
	t.Logf("started with docker alone, in this order: %s", strings.Join(started, ", "))
	s.waitReady(t, readyBound, "after the restart")
	waitPast(t, accessEnd.Add(5*time.Second), "the end of the access token the session traded before the stop")

	after := s.call(t, client, session)
	require.Equal(t, 2, after.Status/100, "after the restart, the listener refused the session's current broker token: %d %s", after.Status, after.Body)
	require.NotEqual(t, before.Token, after.Token, "the session presented the access token it traded before the stop")
	s.storedRole(t, client, session, "after the restart")
	holder := "restarted-" + word(t)
	holdRole(t, client, s.listenerURL(t, ""), holder, roleProject, waiting.Role)
	requireOne(t, receivedBy(t, client, s.listenerURL(t, ""), holder, waiting.Message), holder, session, waiting.Role)
	now := s.containers(t)
	for service, startedAt := range oneShots {
		require.Equal(t, startedAt, now[service].State.StartedAt, "the one-shot service %s ran again", service)
		require.False(t, now[service].State.Running, "the one-shot service %s runs", service)
	}
}

func (s *scenario) call(t *testing.T, p *process, session string) callReply {
	t.Helper()
	var called callReply
	p.do(t, map[string]any{"op": "call", "session": session, "url": s.listenerURL(t, "/v1/sessions")}, &called)
	t.Logf("session %s: the listener answered %d to access token %s, which ends at %s", session, called.Status, called.Token, called.ExpiresAt)
	return called
}

func (s *scenario) uid(t *testing.T, user string) int {
	t.Helper()
	uid, err := strconv.Atoi(strings.TrimSpace(must(t, "id", "-u", user)))
	require.NoError(t, err)
	return uid
}

func parseTime(t *testing.T, value, what string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	require.NoError(t, err, "%s, %q, is no time", what, value)
	return parsed
}

func (s *scenario) registrationEnd(t *testing.T, session string) float64 {
	t.Helper()
	held := s.superuserQuery(t, "broker", "SELECT coalesce(extract(epoch FROM max(expires_at))::text, '0') FROM oauth_pod_sessions WHERE session = '"+session+"' AND released_at IS NULL")
	end, err := strconv.ParseFloat(held, 64)
	require.NoError(t, err, "the registration's end of %s reads %q", session, held)
	return end
}

func (s *scenario) hubStores(t *testing.T) map[string]string {
	t.Helper()
	var jsz struct {
		Accounts []struct {
			Name    string `json:"name"`
			Streams []struct {
				Name      string          `json:"name"`
				Created   string          `json:"created"`
				Config    json.RawMessage `json:"config"`
				Consumers []struct {
					Name    string          `json:"name"`
					Created string          `json:"created"`
					Config  json.RawMessage `json:"config"`
				} `json:"consumer_detail"`
			} `json:"stream_detail"`
		} `json:"account_details"`
	}
	s.monitorJSON(t, "/jsz?accounts=true&streams=true&consumers=true&config=true", &jsz)
	stores := map[string]string{}
	for _, account := range jsz.Accounts {
		for _, stream := range account.Streams {
			stores["stream "+account.Name+" "+stream.Name] = stream.Created + " " + string(stream.Config)
			for _, consumer := range stream.Consumers {
				var config struct {
					Durable string `json:"durable_name"`
				}
				require.NoError(t, json.Unmarshal(consumer.Config, &config))
				if config.Durable != "" {
					stores["consumer "+account.Name+" "+stream.Name+" "+consumer.Name] = consumer.Created + " " + string(consumer.Config)
				}
			}
		}
	}
	require.NotEmpty(t, stores, "the hub holds no store the provisioning job made")
	return stores
}

func tokenEnd(t *testing.T, token string) time.Time {
	t.Helper()
	parts := strings.Split(token, ".")
	require.Len(t, parts, 3, "the issuer did not write a JWT")
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	var claims struct {
		Expires int64 `json:"exp"`
	}
	require.NoError(t, json.Unmarshal(payload, &claims))
	require.Positive(t, claims.Expires)
	return time.Unix(claims.Expires, 0)
}

func (s *scenario) dispatchRenewal(t *testing.T, client *process, session string) {
	t.Helper()
	var registered struct {
		Session string `json:"session"`
	}
	client.do(t, map[string]any{"op": "register", "session": session, "url": s.listenerURL(t, "")}, &registered)
	require.Equal(t, session, registered.Session)
	body := map[string]any{
		"target_session": session, "source_session": session, "source": "dispatch",
		"message": "Dispatch listener credential renewal control",
	}
	var refused httpReply
	client.do(t, map[string]any{
		"op": "call", "session": session, "url": s.listenerURL(t, "/v1/messages/send"),
		"method": "POST", "body": body,
	}, &refused)
	require.Equal(t, 403, refused.Status, "a session's broker token may send as Dispatch: %s", refused.Body)
	require.Contains(t, refused.Body, "Dispatch's own principal", "the control was refused for another reason")
	requestBody, err := json.Marshal(body)
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.listenerURL(t, "/v1/messages/send"), strings.NewReader(string(requestBody)))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+s.dispatchOld)
	request.Header.Set("Content-Type", "application/json")
	transport := http.Client{Timeout: 30 * time.Second}
	answer, err := transport.Do(request)
	require.NoError(t, err)
	require.NoError(t, answer.Body.Close())
	expiredStatus := answer.StatusCode
	require.Equal(t, 401, expiredStatus, "the listener accepted Dispatch's expired first listener token")
	now := time.Now()
	require.True(t, now.After(s.dispatchEnd), "Dispatch's first listener token has not expired")
	current := strings.TrimSpace(mustDocker(t, "exec", s.dispatchID, "cat", "/run/envoy-listener/token"))
	require.True(t, s.dispatchOld != current, "Dispatch still sees its first token: a single-file bind does not follow replacement")
	currentEnd := tokenEnd(t, current)
	require.True(t, currentEnd.After(now), "Dispatch's directory bind holds no current listener token")
	var comment struct {
		ID string `json:"id"`
	}
	s.dispatchRequest(t, "/api/v2/issues/"+s.dispatchIssue+"/comments", map[string]any{
		"body": "Dispatch listener token renewal", "actor": map[string]string{"kind": "session", "id": "setup-proof"},
		"mentions": []map[string]string{{"target": "session:" + session}}, "delivery": "steer",
	}, &comment)
	require.NotEmpty(t, comment.ID)
	var accepted json.RawMessage
	require.True(t, testwait.Holds(opBound, time.Second, func() bool {
		logs, stderr, err := command(nil, 10*time.Second, "docker", "logs", "--since", now.Format(time.RFC3339Nano), s.ids["listener"])
		if err != nil {
			return false
		}
		for line := range strings.Lines(logs + stderr) {
			var record struct {
				Route      string `json:"route"`
				Target     string `json:"target_session"`
				Source     string `json:"source"`
				Principal  string `json:"principal"`
				Status     int    `json:"status"`
				Outcome    string `json:"outcome"`
				Credential string `json:"credential"`
			}
			if json.Unmarshal([]byte(line), &record) == nil &&
				record.Route == "/v1/messages/send" && record.Target == session && record.Source == "dispatch" &&
				record.Principal == "system:serviceaccount:envoy:dispatch" && record.Credential == "oidc" &&
				record.Status/100 == 2 && record.Outcome == "accepted" {
				accepted = json.RawMessage(line)
				return true
			}
		}
		return false
	}), "the real Dispatch server made no listener-accepted send after its first listener token expired")
	s.evidence(t, "dispatch-renewal.json", map[string]any{
		"first_listener_token_ends": s.dispatchEnd, "request_started": now, "current_listener_token_ends": currentEnd,
		"comment": comment.ID, "listener_answer": accepted, "expired_first_token_status": expiredStatus,
		"session_as_dispatch_status": 403,
	})
	t.Logf("real Dispatch delivered comment %s through /v1/messages/send after its first listener token ended at %s; see dispatch-renewal.json", comment.ID, s.dispatchEnd.Format(time.RFC3339))
}
