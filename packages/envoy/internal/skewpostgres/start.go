package skewpostgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
)

const sessionLabel = "org.testcontainers.sessionId"

var fullID = regexp.MustCompile(`\A[0-9a-f]{64}\z`)

var errNoContainer = errors.New("no such container")

type request struct {
	image, name string
	env         map[string]string
	cmd         []string
	host        func(*container.HostConfig)
}

type docker interface {
	daemon(ctx context.Context) (string, error)
	start(ctx context.Context, r request) (started, error)
	inspect(ctx context.Context, id string) (container.InspectResponse, error)
	imageID(ctx context.Context, image string) (string, error)
	bridgeAddress(ctx context.Context, name string) (string, error)
	list(ctx context.Context, term, value string) ([]string, error)
	remove(ctx context.Context, name string) error
	session() string
}

type started interface {
	id() string
	address(ctx context.Context) (string, error)
	logs(ctx context.Context) ([]byte, error)
}

type database interface {
	query(ctx context.Context, address, password, statement string) ([][]string, error)
}

func postgresHost(host *container.HostConfig) {
	host.NetworkMode = "bridge"
	host.NanoCPUs = 2e9
	host.Memory = 2 << 30
	host.ShmSize = 1 << 30
	host.Mounts = []mount.Mount{{Type: mount.TypeTmpfs, Target: "/var/lib/postgresql"}}
	host.CgroupnsMode = container.CgroupnsModePrivate
}

func (w world) start(ctx context.Context, o startOptions, stdout io.Writer, out *messages) int {
	if value := w.getenv(reaperOff); value != "true" {
		out.say("%s=%q, so testcontainers-go would start its reaper, Ryuk, whose container publishes a host port Docker chooses: run skew-postgres with %s=true, as its Bazel target does", reaperOff, value, reaperOff)
		return 2
	}
	password, ok := w.envFile(o, out)
	if !ok {
		return 2
	}
	out.keep(password)
	for _, given := range []struct{ flag, value string }{
		{"--image", o.image}, {"--pin", o.pin}, {"--name", o.name}, {"--prefix", o.prefix},
		{"--env-file", o.envFile}, {"--evidence", o.evidence}, {"--private", o.private},
	} {
		if strings.Contains(given.value, password) {
			out.say("%s holds the database password", given.flag)
			return 2
		}
	}
	for _, argument := range o.server {
		if strings.Contains(argument, password) {
			out.say("a server argument holds the database password")
			return 2
		}
	}
	if !strings.HasPrefix(o.name, o.prefix+"-") {
		out.say("the name %s does not start with the prefix %s-", o.name, o.prefix)
		return 2
	}
	for _, file := range []struct{ name, content string }{
		{"password", password + "\n"}, {"env-file", o.envFile + "\n"}, {"intended-container", o.name + "\n"},
	} {
		if err := writePrivate(o.private, file.name, file.content); err != nil {
			out.say("could not write %s in the private directory: %v", file.name, err)
			return 2
		}
	}
	if !w.namedDocker(ctx, out) {
		return 2
	}
	rec := newRecord(o)
	id, address, failure := w.verify(ctx, o, password, rec, out)
	if err := writeEvidence(o.evidence, "postgres-limits.txt", rec.render(failure), password); err != nil && failure == "" {
		failure = "could not write the evidence postgres-limits.txt: " + err.Error()
	}
	if failure == "" {
		if err := writePrivate(o.private, "container", o.name+"\n"); err != nil {
			failure = "could not record the verified container in the private directory: " + err.Error()
			_ = writeEvidence(o.evidence, "postgres-limits.txt", rec.render(failure), password)
		}
	}
	if failure != "" {
		out.say("%s", failure)
		w.discard(ctx, o.name, out)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "id=%s\naddress=%s\n", id, address)
	return 0
}

func (w world) verify(ctx context.Context, o startOptions, password string, rec *record, out *messages) (string, string, string) {
	r := request{image: o.image, name: o.name, env: map[string]string{"POSTGRES_PASSWORD": password}, cmd: o.server, host: postgresHost}
	c, err := call(ctx, w.limits.start, func(ctx context.Context) (started, error) { return w.docker.start(ctx, r) })
	if err != nil {
		return "", "", "Docker could not start " + o.name + ": " + dockerReason(err, password)
	}
	id := c.id()
	rec.id = id
	if !fullID.MatchString(id) {
		return id, "", "UNKNOWN: Docker did not return a full Postgres container ID"
	}
	if failure := w.dockerRecord(ctx, id, o, password, rec); failure != "" {
		return id, "", failure
	}
	address, err := call(ctx, w.limits.inspect, c.address)
	if err == nil && net.ParseIP(address) == nil {
		err = fmt.Errorf("the address %q is no IP address", address)
	}
	if err != nil {
		reason := "cannot read the address of " + o.name + " on the Docker network bridge: " + dockerReason(err, password)
		rec.bridgeAddress = unknown(reason)
		return id, "", "UNKNOWN: " + reason
	}
	rec.bridgeAddress = address
	if failure := w.ready(ctx, address, password); failure != "" {
		w.showLogs(ctx, c, out)
		return id, address, "UNKNOWN: " + failure
	}
	for _, step := range []func() string{
		func() string { return w.kernel(ctx, address, password, rec) },
		func() string { return w.sessionCheck(ctx, o.name, password, rec) },
		func() string { return w.cleanupControl(ctx, o, password) },
	} {
		if failure := step(); failure != "" {
			return id, address, failure
		}
	}
	return id, address, ""
}

func (w world) dockerRecord(ctx context.Context, id string, o startOptions, password string, rec *record) string {
	info, err := call(ctx, w.limits.inspect, func(ctx context.Context) (container.InspectResponse, error) { return w.docker.inspect(ctx, id) })
	if err == nil && info.HostConfig == nil {
		err = errors.New("no HostConfig in the answer of Docker")
	}
	if err != nil {
		reason := "cannot inspect the container " + o.name + ": " + dockerReason(err, password)
		rec.unreadDocker(unknown(reason))
		return "UNKNOWN: " + reason
	}
	rec.fill(info)
	if info.Image == "" {
		return "UNKNOWN: Docker did not report the image ID of " + o.name
	}
	imageID, err := call(ctx, w.limits.inspect, func(ctx context.Context) (string, error) { return w.docker.imageID(ctx, o.image) })
	if err == nil && imageID == "" {
		err = errors.New("no image ID in the answer of Docker")
	}
	if err != nil {
		return "UNKNOWN: cannot inspect the image " + o.image + ": " + dockerReason(err, password)
	}
	return dockerFailure(info, rec, imageID)
}

func (w world) budget(end time.Time, most time.Duration) (time.Duration, bool) {
	left := time.Until(end) - w.limits.margin
	if left > most {
		left = most
	}
	if left < w.limits.least {
		return 0, false
	}
	return left.Truncate(time.Millisecond), true
}

func (w world) ready(ctx context.Context, address, password string) string {
	end := time.Now().Add(w.limits.ready)
	last := "no query was made"
	for {
		limit, ok := w.budget(end, w.limits.attempt)
		if !ok {
			break
		}
		_, err := w.query(ctx, limit, address, password, "select 1")
		if err == nil {
			return ""
		}
		last = queryReason(err, password)
		if ctx.Err() != nil {
			break
		}
		pause := min(w.limits.pause, time.Until(end))
		if pause > 0 {
			timer := time.NewTimer(pause)
			select {
			case <-ctx.Done():
			case <-timer.C:
			}
			timer.Stop()
		}
	}
	return fmt.Sprintf("Postgres did not answer select 1 at %s within %s: %s", net.JoinHostPort(address, "5432"), seconds(w.limits.ready), last)
}

func (w world) showLogs(ctx context.Context, c started, out *messages) {
	logs, err := call(ctx, w.limits.logs, c.logs)
	if err != nil {
		out.say("could not read the log of the container: %s", dockerReason(err, out.password()))
		return
	}
	out.say("the log of the container, each run of 32 hexadecimal digits redacted:")
	for _, line := range strings.Split(strings.TrimRight(string(logs), "\n"), "\n") {
		out.say("  %s", hexRun.ReplaceAllString(line, "[redacted]"))
	}
}

func (w world) sessionCheck(ctx context.Context, name, password string, rec *record) string {
	names, err := call(ctx, w.limits.inspect, func(ctx context.Context) ([]string, error) {
		return w.docker.list(ctx, "label", sessionLabel+"="+w.docker.session())
	})
	if err != nil {
		reason := "cannot list the containers of this process's Testcontainers session: " + dockerReason(err, password)
		rec.session = unknown(reason)
		return "UNKNOWN: " + reason
	}
	rec.session = listed(names)
	if len(names) != 1 || names[0] != name {
		return fmt.Sprintf("the containers of this process's Testcontainers session are %s, not %s alone", listed(names), name)
	}
	return ""
}

func (w world) cleanupControl(ctx context.Context, o startOptions, password string) string {
	names, err := call(ctx, w.limits.inspect, func(ctx context.Context) ([]string, error) {
		return w.docker.list(ctx, "name", "^/"+regexp.QuoteMeta(o.prefix)+"-")
	})
	matches := listed(names)
	if err != nil {
		matches = unknown(dockerReason(err, password))
	}
	if err := writeEvidence(o.evidence, "cleanup-control.txt", "docker ps -a matches while Postgres is running: "+matches+"\n", password); err != nil {
		return "could not write the evidence cleanup-control.txt: " + err.Error()
	}
	if err != nil {
		return "UNKNOWN: the cleanup filter could not list the containers named " + o.prefix + "-*: " + dockerReason(err, password)
	}
	if len(names) != 1 || names[0] != o.name {
		return "the cleanup filter did not identify the live Postgres container: it found " + matches
	}
	return ""
}

func (w world) discard(ctx context.Context, name string, out *messages) {
	ctx = context.WithoutCancel(ctx)
	switch _, err := w.removeContainer(ctx, name); {
	case err == nil:
		out.say("removed %s after the failed start", name)
	case errors.Is(err, errNoContainer):
		out.say("no container %s was left to remove", name)
	default:
		out.say("could not remove %s after the failed start: %s", name, dockerReason(err, out.password()))
	}
	_, said := w.gone(ctx, name, out.password())
	out.say("%s", said)
}

func (w world) removeContainer(ctx context.Context, name string) (struct{}, error) {
	return call(ctx, w.limits.removal, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, w.docker.remove(ctx, name)
	})
}

func (w world) gone(ctx context.Context, name, password string) (bool, string) {
	names, err := call(ctx, w.limits.inspect, func(ctx context.Context) ([]string, error) {
		return w.docker.list(ctx, "name", "^/"+regexp.QuoteMeta(name)+"$")
	})
	switch {
	case err != nil:
		return false, "UNKNOWN whether " + name + " is gone: cannot list it: " + dockerReason(err, password)
	case len(names) == 0:
		return true, name + " is gone"
	}
	return false, name + " is still there: docker ps -a lists " + listed(names)
}

func (w world) namedDocker(ctx context.Context, out *messages) bool {
	want := w.getenv("DOCKER_HOST")
	if want == "" {
		out.say("DOCKER_HOST is empty: skew-postgres starts and removes its container only on the Docker that DOCKER_HOST names")
		return false
	}
	got, err := call(ctx, w.limits.inspect, w.docker.daemon)
	switch {
	case err != nil:
		out.say("cannot tell which Docker Testcontainers would use: %s", dockerReason(err, out.password()))
		return false
	case got != want:
		out.say("Testcontainers would use the Docker at %s, not %s, which DOCKER_HOST names: the tc.host of ~/.testcontainers.properties comes before DOCKER_HOST, and Testcontainers moves on to another Docker when one does not answer", got, want)
		return false
	}
	return true
}

func listed(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, " ")
}
