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

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/topology"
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

// TestOneMachineComposeRoleSend exercises copied installed releases and separate standalone compatibility.
func TestOneMachineComposeRoleSend(t *testing.T) {
	s := bringUp(t)
	if s.seed != nil {
		name := "seeded-install"
		switch {
		case s.named:
			name = "named-" + name
		case s.host && !s.updaterEnabled:
			name = "host-disabled-" + name
		case s.host:
			name = "host-" + name
		}
		t.Run(name, s.seededInstall)
	}
	if s.named {
		t.Run("named-private", s.namedPrivate)
		t.Run("named-settings", s.namedSettings)
		t.Run("named-unlisted", s.namedScopeRefusals)
		t.Run("standalone-dispatch-credential", s.standaloneCredential)
		t.Run("standalone-reconnect", s.standaloneReconnect)
		return
	}
	if s.host {
		if !s.updaterEnabled {
			t.Run("host-disabled-adoption", s.installedLifecycle)
			t.Run("host-disabled-updater-policy", s.updaterPolicy)
			t.Run("host-disabled-public-authority", s.publicAuthority)
			return
		}
		t.Run("host-adoption", s.installedLifecycle)
		t.Run("host-adoption-delivery-incomplete", s.adoptionDeliveryIncomplete)
		t.Run("host-release-pins", s.releasePins)
		t.Run("host-public-authority", s.publicAuthority)
		t.Run("host-operator-example", s.operatorExample)
		t.Run("host-private-projection-controls", s.privateProjection)
		t.Run("host-authority-routes", s.authorityRoutes)
		t.Run("host-socket-protection", s.socketProtection)
		t.Run("host-socket-transport", s.socketTransport)
		t.Run("host-direct-preflight", s.directPreflight)
		t.Run("host-interrupted-lifecycle", s.interruptedLifecycle)
		t.Run("host-failed-replacement", s.failedReplacement)
		t.Run("host-updater-policy", s.updaterPolicy)
		t.Run("host-concurrent-deploy", s.concurrentDeploy)
		t.Run("host-issuer-required-reads", s.issuerRequiredReads)
		t.Run("host-renewal", s.renewal)
		t.Run("host-restart", s.restart)
		t.Run("host-hub-config-reload", s.hubConfigReload)
		t.Run("host-reset", s.resetIdentity)
		t.Run("host-capture-authority", s.captureAuthority)
		return
	}
	t.Run("installed-lifecycle", s.installedLifecycle)
	t.Run("release-pins", s.releasePins)
	t.Run("straight-send", s.straightSend)
	t.Run("public-authority", s.publicAuthority)
	t.Run("operator-example", s.operatorExample)
	t.Run("private-projection-controls", s.privateProjection)
	t.Run("authority-routes", s.authorityRoutes)
	t.Run("restore", s.restore)
	t.Run("durable-write", s.durableWrite)
	t.Run("running-hub", s.runningHub)
	t.Run("callout", s.callout)
	t.Run("database-user", s.databaseUser)
	t.Run("token-file", s.tokenFile)
	t.Run("direct-preflight", s.directPreflight)
	t.Run("local-user", s.localUser)
	t.Run("same-release", s.sameRelease)
	t.Run("broker-first", s.brokerFirst)
	t.Run("provisioning-rerun", s.provisioningRerun)
	t.Run("renewal", s.renewal)
	t.Run("restart", s.restart)
	t.Run("hub-config-reload", s.hubConfigReload)
	t.Run("reset", s.resetIdentity)
	t.Run("capture-authority", s.captureAuthority)
}

func (s *scenario) durableWrite(t *testing.T) {
	rendered := s.exec(t, "nats", "cat", "/etc/envoy-hub/rendered.conf")
	parsed, err := conf.Parse(rendered)
	require.NoError(t, err, "the hub configuration init rendered does not parse:\n%s", rendered)
	jetstream, ok := parsed["jetstream"].(map[string]any)
	require.True(t, ok, "the hub configuration init rendered has no jetstream block:\n%s", rendered)
	require.Equal(t, "always", jetstream["sync_interval"],
		"JetStream's sync_interval in the hub configuration init rendered: with any other value the hub acknowledges a write before it is on disk")
}

func (s *scenario) runningHub(t *testing.T) {
	var varz struct {
		JetStream struct {
			Config *struct {
				SyncAlways bool  `json:"sync_always"`
				MaxStore   int64 `json:"max_storage"`
			} `json:"config"`
		} `json:"jetstream"`
	}
	s.monitorJSON(t, "/varz", &varz)
	require.NotNil(t, varz.JetStream.Config, "the running hub's /varz reports no JetStream")
	require.True(t, varz.JetStream.Config.SyncAlways, "the running hub's /varz reports no sync on every write: it runs without the configuration init rendered")
	reserved := reconcile.FileStore(topology.Declared())
	require.GreaterOrEqual(t, varz.JetStream.Config.MaxStore, reserved,
		"the running hub's file store limit is below the %d bytes the declared stores reserve", reserved)
}

func (s *scenario) callout(t *testing.T) {
	listener := s.address(t, "listener")
	roleService := s.address(t, "role-service")
	wantRoleRPC := "role-service-rpc/" + roleServiceAccount
	wantRoleStorage := "role-service-storage/" + roleServiceAccount
	var listenerFound, roleRPCFound, roleStorageFound []string
	require.True(t, testwait.Holds(30*time.Second, 500*time.Millisecond, func() bool {
		var connz struct {
			Connections []struct {
				IP   string `json:"ip"`
				Name string `json:"name"`
				User string `json:"authorized_user"`
			} `json:"connections"`
		}
		s.monitorJSON(t, "/connz?auth=1&limit=1024", &connz)
		listenerFound, roleRPCFound, roleStorageFound = nil, nil, nil
		for _, connection := range connz.Connections {
			switch connection.IP {
			case listener:
				listenerFound = append(listenerFound, connection.Name)
				require.Equal(t, "listener/"+machineID, connection.User,
					"the listener's connection %q is not the auth callout's user for the listener of this machine", connection.Name)
			case roleService:
				switch connection.User {
				case wantRoleRPC:
					roleRPCFound = append(roleRPCFound, connection.Name)
				case wantRoleStorage:
					roleStorageFound = append(roleStorageFound, connection.Name)
				default:
					t.Fatalf("the role service's connection %q used unexpected callout user %q", connection.Name, connection.User)
				}
			}
		}
		return len(listenerFound) > 0 && len(roleRPCFound) > 0 && len(roleStorageFound) > 0
	}), "the hub lacked expected callout connections (listener=%v, role-rpc=%v, role-storage=%v)", listenerFound, roleRPCFound, roleStorageFound)
	t.Logf("the listener's connections through the callout: %s; role-service RPC: %s; role-service storage: %s",
		strings.Join(listenerFound, ", "), strings.Join(roleRPCFound, ", "), strings.Join(roleStorageFound, ", "))
}

func (s *scenario) databaseUser(t *testing.T) {
	for _, user := range []struct{ name, volume, own, other, refused string }{
		{"role_service", "role-service-database", "role_generation", "broker", "the role service's user reads the auth service's tables"},
		{"broker", "broker-database", "broker", "role_generation", "the auth service's user writes the generation authority"},
	} {
		signedIn, err := s.psqlAs(user.volume, user.name, user.own, "SELECT current_user")
		require.NoError(t, err, "%s signs in to its own database %s with its password file: %s", user.name, user.own, signedIn)
		require.Equal(t, user.name, strings.TrimSpace(signedIn))
		answer, err := s.psqlAs(user.volume, user.name, user.other, "SELECT count(*) FROM pg_class")
		require.Error(t, err, "%s: %s signed in to %s: %s", user.refused, user.name, user.other, answer)
		require.Contains(t, answer, fmt.Sprintf("permission denied for database %q", user.other),
			"%s's sign-in to %s was refused for another reason than its CONNECT grant", user.name, user.other)
	}
	roleObject := strings.TrimSpace(s.exec(t, "role-service", "printenv", "ENVOY_ROLE_GENERATION_OBJECT"))
	require.Contains(t, roleObject, "postgres://role_service@postgres:5432/role_generation?", "role service does not use its own database user")
	require.Contains(t, roleObject, "passfile=/run/envoy/database/pgpass", "role service does not use its own password file")
	var active string
	require.True(t, testwait.Holds(opBound, time.Second, func() bool {
		active = s.superuserQuery(t, "postgres", "SELECT coalesce(string_agg(DISTINCT usename::text || '@' || datname::text, ','), '') FROM pg_stat_activity WHERE client_addr = '"+s.address(t, "role-service")+"'::inet")
		return active != ""
	}), "the runtime opened no authority connection under its own database identity")
	require.Equal(t, "role_service@role_generation", active, "role service connected to Postgres under unexpected identity")
}

func (s *scenario) tokenFile(t *testing.T) {
	session := s.startSession(t)
	called := s.call(t, session, "token-file-"+word(t))
	require.Equal(t, 2, called.Status/100, "the listener refused the session's broker token: %d %s", called.Status, called.Body)
	require.NotEmpty(t, s.dispatchID, "installed lifecycle did not start Dispatch")
	s.freshTokenIsolation(t)
	dispatch := s.dispatchContainer(t)
	require.True(t, dispatch.State.Running, "the Dispatch process is not running")
	require.NotEmpty(t, dispatch.Config.User)
	require.NotContains(t, []string{"0", "0:0", "root"}, dispatch.Config.User, "Dispatch runs as root")
	require.Contains(t, strings.Join(dispatch.Config.Entrypoint, " "), "dispatch-guard")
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
	wantBinds := map[string]string{
		"/run/dispatch-nats":  s.dispatchDir,
		"/run/envoy-listener": s.settings["ENVOY_ACCOUNT_TOKEN_DIR"],
	}
	for target, source := range wantBinds {
		require.Equal(t, source, binds[target], "Dispatch does not bind its credential directory")
	}
	for target := range binds {
		require.Contains(t, []string{"/run/dispatch-nats", "/run/envoy-listener", "/run/envoy-listener-file/token", "/run/envoy/installation", "/run/envoy/host-port-floor"}, target, "Dispatch mounts another service's credential")
	}
	require.NotEqual(t, binds["/run/dispatch-nats"], binds["/run/envoy-listener"])
	require.Equal(t, []string{"token"}, strings.Fields(mustDocker(t, "exec", s.dispatchID, "find", "/run/dispatch-nats", "-maxdepth", "1", "-type", "f", "!", "-name", ".*", "-printf", "%f\n")))
	require.Equal(t, []string{"token"}, strings.Fields(mustDocker(t, "exec", s.dispatchID, "find", "/run/envoy-listener", "-maxdepth", "1", "-type", "f", "!", "-name", ".*", "-printf", "%f\n")))
	s.evidence(t, "dispatch-token-binds.json", map[string]any{
		"container": s.dispatchID, "user": dispatch.Config.User, "binds": binds,
		"runtime_listener_file": "/run/envoy-listener/token", "runtime_nats_file": "/run/dispatch-nats/token",
	})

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
		if s.host {
			owners[key] = append(owners[key], "dispatch")
		}
		if mount.Source != "/dev/null" && !slices.Contains(sources, mount.Source) {
			sources = append(sources, mount.Source)
		}
		require.False(t, strings.HasPrefix(mount.Source, "/home/"+sessionsUser), "Dispatch mounts the session's home")
	}
	roleContainer := containers["role-service"]
	require.True(t, roleContainer.State.Running, "the role service is not running")
	require.Equal(t, s.settings["ENVOY_UID"]+":"+s.settings["ENVOY_GID"], roleContainer.Config.User, "role service runs under unexpected user")
	require.Equal(t, []string{"envoy-role-service"}, roleContainer.Config.Entrypoint, "role service runs unexpected entrypoint")
	roleMounts := map[string]string{}
	for _, mount := range roleContainer.Mounts {
		require.False(t, mount.RW, "role service has a writable mount %s", mount.Destination)
		roleMounts[mount.Destination] = mount.Name
	}
	require.Equal(t, map[string]string{
		"/run/envoy/token":    s.config.Volumes["role-service-token"].Name,
		"/run/envoy/database": s.config.Volumes["role-service-database"].Name,
	}, roleMounts, "role service mounts unexpected volumes")

	for mount, want := range map[string][]string{
		s.config.Volumes["listener-token"].Name:        {"init", "issuer", "listener"},
		s.config.Volumes["provision-token"].Name:       {"init", "issuer", "provision"},
		s.config.Volumes["role-service-token"].Name:    {"init", "issuer", "role-service"},
		s.config.Volumes["role-service-database"].Name: {"database", "init", "role-service"},
		s.config.Volumes["provision-seed"].Name:        {"init", "provision"},
		s.config.Volumes["issuer-key"].Name:            {"init", "issuer"},
		s.dispatchDir:                                  {"dispatch", "issuer"},
		s.settings["ENVOY_ACCOUNT_TOKEN_DIR"]:          {"dispatch", "issuer"},
		s.socketDir:                                    {"issuer"},
	} {
		slices.Sort(owners[mount])
		require.Equal(t, want, owners[mount], "the containers that mount %s", mount)
	}

	held := strings.Split(strings.TrimSuffix(mustSudo(t, append(append([]string{"find"}, sources...), "-type", "f", "!", "-name", ".*", "-print0")...), "\x00"), "\x00")
	for _, file := range []string{
		s.volumePath(t, "listener-token") + "/nats",
		s.volumePath(t, "listener-token") + "/broker",
		s.volumePath(t, "provision-token") + "/nats",
		s.volumePath(t, "role-service-token") + "/nats",
		s.volumePath(t, "provision-seed") + "/buckets.seed",
		s.volumePath(t, "role-service-database") + "/pgpass",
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

	var reached codeReply
	session.do(t, map[string]any{"op": "reach", "path": s.socketPath()}, &reached)
	require.Equal(t, "connected", reached.Code, "the session reaches the issuer's socket")
	probe := s.startAs(t, probeUser)
	probe.do(t, map[string]any{"op": "reach", "path": s.socketPath()}, &reached)
	require.Equal(t, "EACCES", reached.Code, "another user's process reaches the issuer's socket")

	tmpfs := s.root + "/tmpfs"
	mustSudo(t, "install", "-d", "-o", "root", "-g", "root", "-m", "0755", tmpfs)
	mustSudo(t, "mount", "-t", "tmpfs", "-o", "size=1m,mode=0755", "tmpfs", tmpfs)
	defer mustSudo(t, "umount", tmpfs)
	for _, refused := range []struct{ stateDir, reason string }{
		{tmpfs + "/envoy", "tmpfs"},
		{fmt.Sprintf("/run/user/%d/envoy", uid), "/run"},
	} {
		stdout, stderr, err := s.install(refused.stateDir)
		t.Logf("sudo single-node-install.sh --state-dir %s:\n%s%s", refused.stateDir, stdout, stderr)
		require.Equal(t, 1, exitCode(err), "the install script took the state directory %s", refused.stateDir)
		require.Contains(t, stderr, "single-node-install: refused: ", "the install script failed without its refusal")
		require.Contains(t, stderr, refused.reason, "the install script refused %s, but not as a directory on a %s", refused.stateDir, refused.reason)
		_, _, err = command(nil, commandBound, "sudo", "-n", "test", "-e", refused.stateDir)
		require.Error(t, err, "the install script made %s, which it refused", refused.stateDir)
	}
}

func (s *scenario) localUser(t *testing.T) {
	t.Run("Postgres", s.postgresSignIn)
	t.Run("Docker-group", s.dockerGroup)
	t.Run("port-squat", s.portSquat)
	t.Run("port-refusal", s.portRefusal)
	t.Run("token-scan", s.tokenScan)
	require.True(t, s.dispatchContainer(t).State.Running, "installed lifecycle did not leave Dispatch running")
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

func (s *scenario) portRefusal(t *testing.T) {
	floor := strings.TrimSpace(must(t, "cat", "/proc/sys/net/ipv4/ip_unprivileged_port_start"))
	written := mustSudo(t, "cat", s.envFile)
	refused := written + "\nNATS_PORT=" + floor + "\n"
	staged := filepath.Join(t.TempDir(), "env")
	require.NoError(t, os.WriteFile(staged, []byte(refused), 0o600))
	refusedEnv := s.composeDir + "/port-at-the-floor.env"
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0644", staged, refusedEnv)
	defer mustSudo(t, "rm", "-f", refusedEnv)
	stdout, stderr, err := command(nil, commandBound, "sudo", "-n", s.composeDir+"/single-node-install.sh",
		"--sessions-user", sessionsUser, "--dispatch-user", dispatchUser, "--state-dir", s.stateDir, "--env-file", refusedEnv)
	t.Logf("sudo single-node-install.sh with NATS_PORT=%s:\n%s%s", floor, stdout, stderr)
	require.Equal(t, 1, exitCode(err), "the install script took NATS_PORT=%s, at the floor of unprivileged ports", floor)
	require.Contains(t, stderr, "single-node-install: refused: ", "the install script failed without its refusal")
	require.Contains(t, stderr, "sets NATS_PORT to "+floor+", at or above net.ipv4.ip_unprivileged_port_start", "the install script refused NATS_PORT=%s, but not for the floor of unprivileged ports", floor)
	require.Equal(t, refused, mustSudo(t, "cat", refusedEnv), "the install script changed the env file it refused")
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
		"dispatch": {"8766/tcp on 127.0.0.1"},
	}, published, "the ports the setup publishes")
	var dispatch httpReply
	probe.do(t, map[string]any{"op": "http", "method": "GET", "url": s.dispatchURL + "/api/v2/projects/SETUP/membership"}, &dispatch)
	require.Equal(t, http.StatusUnauthorized, dispatch.Status, "integrated Dispatch accepted an unauthenticated membership read: %s", dispatch.Body)
	require.Empty(t, dispatch.Error, "the probe reached no actual Dispatch refusal")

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
		for _, role := range [][2]string{{"postgres", "postgres"}, {"broker", "broker"}, {"role_generation", "role_generation"}, {"role_service", "role_generation"}} {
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

func (s *scenario) portSquat(t *testing.T) {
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
	stores, authority := s.hubStores(t), s.authority(t)
	before := s.containers(t)
	stdout, stderr, err := command(nil, upBound, "docker", "start", "-a", s.ids["provision"])
	require.NoError(t, err, "provisioning command did not finish: %s%s", stdout, stderr)
	t.Logf("the provisioning job, run again (error %v):\n%s%s", err, stdout, stderr)
	code, err := strconv.Atoi(strings.TrimSpace(mustDocker(t, "inspect", "-f", "{{.State.ExitCode}}", s.ids["provision"])))
	require.NoError(t, err)
	require.Zero(t, code, "the provisioning job, run again over the store it provisioned, exited %d", code)
	require.Equal(t, stores, s.hubStores(t), "the rerun changed the hub's stores")
	require.Equal(t, authority, s.authority(t), "the rerun changed the generation authority")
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
	role := "renewal-role-" + word(t)
	first := s.call(t, client, session)
	require.Equal(t, 2, first.Status/100, "the listener refused the session's first broker token: %d %s", first.Status, first.Body)
	firstRole, _ := s.answeredRole(t, client, session, role, "renewal-first-"+word(t))
	traded := time.Now()
	registered := s.registrationEnd(t, session)
	require.Positive(t, registered, "the session's first trade registered no session %s", session)
	end := parseTime(t, first.ExpiresAt, "the end of the session's first access token")
	containers := s.containers(t)
	listenerStarted := parseTime(t, containers["listener"].State.StartedAt, "the listener's start")
	roleBefore := containers["role-service"]
	roleStarted := parseTime(t, roleBefore.State.StartedAt, "the role service's start")
	roleOldToken := strings.TrimSpace(mustSudo(t, "cat", s.volumePath(t, "role-service-token")+"/nats"))
	roleTokenEnd := tokenEnd(t, roleOldToken)
	require.False(t, s.dispatchEnd.IsZero(), "token-file did not record Dispatch's first listener token")
	dispatchBefore := s.dispatchContainer(t)
	dispatchStarted := parseTime(t, dispatchBefore.State.StartedAt, "Dispatch's start")
	roleOldDispatch := s.roleDispatchToken(t)
	roleDispatchEnd := tokenEnd(t, roleOldDispatch)
	for _, other := range []time.Time{traded.Add(issuerLifetime), listenerStarted.Add(2 * issuerLifetime), roleStarted.Add(issuerLifetime), roleTokenEnd, roleDispatchEnd, s.firstDispatchEnd, s.dispatchEnd, dispatchStarted.Add(issuerLifetime)} {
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
	roleCurrentToken := strings.TrimSpace(mustSudo(t, "cat", s.volumePath(t, "role-service-token")+"/nats"))
	require.NotEqual(t, roleOldToken, roleCurrentToken, "the issuer did not renew the role service's token")
	require.True(t, tokenEnd(t, roleCurrentToken).After(time.Now()), "the role service's renewed token is already expired")
	s.roleReady(t, readyBound)
	secondRole, _ := s.answeredRole(t, client, session, role, "renewal-second-"+word(t))
	require.NotEqual(t, firstRole.Token, secondRole.Token, "the session reused its expired access token for the renewed role send")
	currentDispatch := s.roleDispatchToken(t)
	require.NotEqual(t, roleOldDispatch, currentDispatch, "role service Dispatch token did not renew")
	require.True(t, tokenEnd(t, currentDispatch).After(time.Now()))
	s.evidence(t, "renewed-public-delivery.json", s.delivery(t, client, session, proofProject, "renewed-held-"+word(t), "renewed-public"))
	roleAfter := s.containers(t)["role-service"]
	require.Equal(t, roleBefore.State.StartedAt, roleAfter.State.StartedAt, "role service restarted during token renewal")
	require.Equal(t, roleBefore.RestartCount, roleAfter.RestartCount, "role service restarted during token renewal")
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
	switchedRole, _ := s.answeredRole(t, client, cleared, role, "renewal-cleared-"+word(t))
	require.NotEqual(t, secondRole.Token, switchedRole.Token, "the new session id reused the previous session's token for role send")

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
	role := "restart-role-" + word(t)
	before := s.call(t, client, session)
	require.Equal(t, 2, before.Status/100, "the listener refused the session's broker token before the stop: %d %s", before.Status, before.Body)
	beforeRole, _ := s.answeredRole(t, client, session, role, "restart-before-"+word(t))
	accessEnd := parseTime(t, before.ExpiresAt, "the end of the access token the session traded before the stop")
	containers := s.containers(t)
	containers["dispatch"] = s.dispatchContainer(t)
	var external []container
	require.NoError(t, json.Unmarshal([]byte(mustDocker(t, "inspect", s.dispatchPG)), &external))
	require.Len(t, external, 1)
	containers["external-dispatch-postgres"] = external[0]
	services := make(map[string]composeService, len(s.config.Services)+2)
	for name, service := range s.config.Services {
		services[name] = service
	}
	services["dispatch"] = composeService{DependsOn: map[string]json.RawMessage{
		"issuer": nil, "listener": nil, "nats": nil, "external-dispatch-postgres": nil,
	}}
	services["external-dispatch-postgres"] = composeService{}
	oneShots := map[string]string{}
	for service, c := range containers {
		if _, permanent := map[string]bool{"postgres": true, "nats": true, "issuer": true, "broker": true, "role-service": true, "listener": true, "dispatch": true, "external-dispatch-postgres": true}[service]; permanent {
			require.True(t, c.longRunning(), "%s will not restart at Docker boot", service)
		} else {
			oneShots[service] = c.State.StartedAt
		}
	}
	stopOrder := startOrder(services)
	slices.Reverse(stopOrder)
	for _, service := range stopOrder {
		if c, exists := containers[service]; exists {
			mustDocker(t, "stop", "--time", "30", c.ID)
		}
	}
	waitPast(t, time.Now().Add(issuerLifetime+10*time.Second), "the end of every token on disk")
	var started []string
	for _, service := range stopOrder {
		if c, found := containers[service]; found && c.longRunning() {
			mustDocker(t, "start", c.ID)
			started = append(started, service)
		}
	}
	require.Contains(t, started, "dispatch", "actual Dispatch did not take the Docker-only restart")
	require.Contains(t, started, "external-dispatch-postgres")
	require.Contains(t, started, "role-service")
	t.Logf("started with Docker alone, in reverse dependency order: %s", strings.Join(started, ", "))
	s.waitDispatch(t)
	s.waitReady(t, readyBound, "after the restart")
	dispatchAfter := s.dispatchContainer(t)
	require.NotEqual(t, containers["dispatch"].State.StartedAt, dispatchAfter.State.StartedAt)
	waitPast(t, accessEnd.Add(5*time.Second), "the end of the access token the session traded before the stop")

	after := s.call(t, client, session)
	require.Equal(t, 2, after.Status/100, "after the restart, the listener refused the session's current broker token: %d %s", after.Status, after.Body)
	require.NotEqual(t, before.Token, after.Token, "the session presented the access token it traded before the stop")
	afterRole, _ := s.answeredRole(t, client, session, role, "restart-after-"+word(t))
	require.NotEqual(t, beforeRole.Token, afterRole.Token, "the session reused its pre-restart token for the post-restart role send")
	s.evidence(t, "restarted-public-delivery.json", s.delivery(t, client, session, proofProject, "restart-held-"+word(t), "restarted-public"))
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

func (s *scenario) authority(t *testing.T) string {
	t.Helper()
	return s.superuserQuery(t, "role_generation",
		"SELECT (SELECT coalesce(json_agg(c)::text, '[]') FROM role_generation_current c) || ' versions ' || (SELECT count(*) FROM role_generation_versions)")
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
