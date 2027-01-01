package skewpostgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
)

const unread = "UNKNOWN (not read: the start stopped before this step)"

const goodEventsLine = "low 0; high 0; max 0; oom 0; oom_kill 0; oom_group_kill 0"

const tmpfsMounts = `[{"Type":"tmpfs","Target":"/var/lib/postgresql"}]`

var sampleStamp = regexp.MustCompile(`\Asample_utc\t[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z\z`)

func (f *fixture) quick() {
	f.limits.start = 300 * time.Millisecond
	f.limits.inspect = 300 * time.Millisecond
	f.limits.ready = 800 * time.Millisecond
	f.limits.attempt = 200 * time.Millisecond
	f.limits.pause = 50 * time.Millisecond
	f.limits.read = 300 * time.Millisecond
	f.limits.logs = 300 * time.Millisecond
	f.limits.removal = 300 * time.Millisecond
}

func (f *fixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) has(name, line string) {
	f.t.Helper()
	if !slices.Contains(strings.Split(f.read(f.evidence, name), "\n"), line) {
		f.t.Errorf("%s has no line %q:\n%s", name, line, f.read(f.evidence, name))
	}
}

func (f *fixture) said(text string) {
	f.t.Helper()
	if !strings.Contains(f.stderr.String(), "skew-postgres: "+text+"\n") {
		f.t.Errorf("standard error does not say %q:\n%s", text, f.stderr)
	}
}

func (f *fixture) change(do func(d *fakeDocker)) {
	f.docker.mu.Lock()
	defer f.docker.mu.Unlock()
	do(f.docker)
}

func (f *fixture) removedNames() []string {
	f.docker.mu.Lock()
	defer f.docker.mu.Unlock()
	return slices.Clone(f.docker.removed)
}

func (f *fixture) passwordsGiven() []string {
	f.db.mu.Lock()
	defer f.db.mu.Unlock()
	return slices.Clone(f.db.passwords)
}

func (f *fixture) noneLeft() {
	f.t.Helper()
	if left := f.docker.left(); len(left) != 0 {
		f.t.Errorf("left the containers %v, want none", left)
	}
}

func (f *fixture) final(key, want string) {
	f.t.Helper()
	if got := f.lines("postgres-final.txt", key); !slices.Equal(got, []string{want}) {
		f.t.Errorf("postgres-final.txt holds %s=%q, want %q:\n%s", key, got, want, f.read(f.evidence, "postgres-final.txt"))
	}
}

func validLimits(name string) string {
	good := strings.Split(mountinfoText("good"), "\n")
	lines := []string{
		"container=" + name,
		"id=" + fixtureID,
		"image_pin=" + fixturePin,
		"image_id=" + fixtureImageID,
		"NanoCpus=2000000000",
		"Memory=2147483648",
		"MemorySwap=4294967296",
		"ShmSize=1073741824",
		"CgroupnsMode=private",
		"Tmpfs=null",
		"Mounts=" + tmpfsMounts,
		"NetworkMode=bridge",
		"PortBindings={}",
		"bridge_address=" + fixtureAddress,
		"kernel_reader=pg_read_file in the Postgres server process",
		"cgroup_view=0::/",
		"cpu.max=200000 100000",
		"memory.max=2147483648",
		"memory.peak=107757568",
		"data_directory=/var/lib/postgresql/18/docker",
	}
	for _, line := range good {
		lines = append(lines, "mountinfo="+line)
	}
	lines = append(lines,
		"data_mount_resolution=ok", "data_mount_chain=492 504", "data_mount="+good[3],
		"shm_mount_resolution=ok", "shm_mount_chain=492 495 500", "shm_mount="+good[2],
		"max_connections=1039", "real_query=select count(*) from pg_database returned 3", "session_containers="+name,
	)
	return strings.Join(lines, "\n") + "\n"
}

func TestAValidStartPassesEveryCheckAndTheRemovalTakesTheFinalEvidence(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	intended := ""
	f.docker.onStart = func() { intended = f.read(f.private, "intended-container") }
	f.mustStart()
	if got, want := f.stdout.String(), "id="+fixtureID+"\naddress="+fixtureAddress+"\n"; got != want {
		t.Errorf("standard output is %q, want %q", got, want)
	}
	if intended != f.name+"\n" {
		t.Errorf("the private directory named %q as the intended container when Docker started it, want %q", intended, f.name+"\n")
	}
	for _, file := range []struct{ dir, name, want string }{
		{f.evidence, "env-file.txt", "env_file_mode=600\nenv_file_form=one line POSTGRES_PASSWORD=<32 hexadecimal digits>\n"},
		{f.evidence, "cleanup-control.txt", "docker ps -a matches while Postgres is running: " + f.name + "\n"},
		{f.evidence, "postgres-limits.txt", validLimits(f.name)},
		{f.private, "password", f.password + "\n"},
		{f.private, "env-file", f.envFile + "\n"},
		{f.private, "intended-container", f.name + "\n"},
		{f.private, "container", f.name + "\n"},
	} {
		if got := f.read(file.dir, file.name); got != file.want {
			t.Errorf("%s is\n%s\nwant\n%s", file.name, got, file.want)
		}
	}
	for _, name := range []string{"password", "env-file", "intended-container", "container"} {
		info, err := os.Stat(filepath.Join(f.private, name))
		if err != nil {
			t.Errorf("the private file %s: %v", name, err)
			continue
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("the private file %s has mode %o, want 600", name, info.Mode().Perm())
		}
	}
	f.docker.mu.Lock()
	requests := slices.Clone(f.docker.requests)
	f.docker.mu.Unlock()
	if len(requests) != 1 {
		t.Fatalf("asked Docker for %d containers, want 1", len(requests))
	}
	r := requests[0]
	if r.image != fixtureImage || r.name != f.name || !slices.Equal(r.cmd, f.server) {
		t.Errorf("the request runs image %q as %q with the command %q, want %q as %q with %q", r.image, r.name, r.cmd, fixtureImage, f.name, f.server)
	}
	if !maps.Equal(r.env, map[string]string{"POSTGRES_PASSWORD": f.password}) {
		t.Errorf("the request's environment holds %d values, want POSTGRES_PASSWORD alone with the env file's password", len(r.env))
	}
	var host container.HostConfig
	r.host(&host)
	want := container.HostConfig{
		NetworkMode:  "bridge",
		ShmSize:      1073741824,
		Mounts:       []mount.Mount{{Type: mount.TypeTmpfs, Target: "/var/lib/postgresql"}},
		CgroupnsMode: container.CgroupnsModePrivate,
		Resources:    container.Resources{NanoCPUs: 2000000000, Memory: 2147483648},
	}
	if !reflect.DeepEqual(host, want) {
		t.Errorf("the request's host configuration is %+v, want %+v", host, want)
	}
	if got, want := f.docker.called(), []string{"daemon", "start", "inspect", "image", "address", "session", "prefix"}; !slices.Equal(got, want) {
		t.Errorf("asked Docker %v, want %v", got, want)
	}
	if got, want := statements["cgroup"], "select coalesce(pg_read_file('/proc/self/cgroup', true), 'UNKNOWN (no such file in the container)')"; got != want {
		t.Errorf("reads the kernel with %q, want %q", got, want)
	}
	startQueries := []string{
		"select 1", statements["cgroup"], statements["cpu.max"], statements["memory.max"], statements["memory.peak"],
		statements["data_directory"], statements["mountinfo"], statements["max_connections"], realStatement,
	}
	if got := f.db.asked(); !slices.Equal(got, startQueries) {
		t.Errorf("asked Postgres %q, want %q", got, startQueries)
	}

	if code := f.remove(); code != 0 {
		t.Fatalf("the removal exited %d, want 0:\n%s", code, f.stderr)
	}
	wantFinal := regexp.MustCompile(`\Amemory\.peak=107757568\nmemory\.events=` + goodEventsLine + `\npg_stat_database=3 rows in pg-stat-final\.tsv\nfinal_reads_ms=[0-9]+\n\z`)
	if got := f.read(f.evidence, "postgres-final.txt"); !wantFinal.MatchString(got) {
		t.Errorf("postgres-final.txt is\n%s\nwant it to match %s", got, wantFinal)
	}
	tsv := strings.SplitN(f.read(f.evidence, "pg-stat-final.tsv"), "\n", 2)
	rows := "datname\tnumbackends\txact_commit\ttup_inserted\ttup_returned\npostgres\t1\t23\t0\t2209\ntemplate0\t0\t0\t0\t0\ntemplate1\t0\t905\t17958\t73792\n"
	if len(tsv) != 2 || !sampleStamp.MatchString(tsv[0]) || tsv[1] != rows {
		t.Errorf("pg-stat-final.tsv is %q, want a sample_utc line and then %q", tsv, rows)
	}
	wantQueries := append(slices.Clone(startQueries), statements["memory.peak"], statements["memory.events"], sampleStatement)
	if got := f.db.asked(); !slices.Equal(got, wantQueries) {
		t.Errorf("asked Postgres %q, want %q", got, wantQueries)
	}
	for _, password := range f.passwordsGiven() {
		if password != f.password {
			t.Errorf("gave the database driver a password other than the env file's")
		}
	}
	if got := f.removedNames(); !slices.Equal(got, []string{f.name}) {
		t.Errorf("removed %v, want %s", got, f.name)
	}
	f.noneLeft()
	f.said(f.name + " is gone")
}

func TestAStartInADockerThatRecordsNoSwapLimitPasses(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.docker.edit = func(info *container.InspectResponse) { info.HostConfig.MemorySwap = -1 }
	f.mustStart()
	f.has("postgres-limits.txt", "MemorySwap=-1")
}

func TestTheCommandLineIsRefusedBeforeDocker(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		args func(f *fixture) []string
		want string
	}{
		{"no command", func(*fixture) []string { return nil }, "name a command, start or remove"},
		{"another command", func(*fixture) []string { return []string{"stop"} }, "the command is start or remove"},
		{"a start without --", func(f *fixture) []string {
			a := f.startArgs()
			return a[:len(a)-len(f.server)-1]
		}, "start: give the server's arguments after --"},
		{"a start without a server argument", func(f *fixture) []string {
			a := f.startArgs()
			return a[:len(a)-len(f.server)]
		}, "start: give the server's arguments after --"},
		{"a start without --private", func(f *fixture) []string {
			a := f.startArgs()
			i := slices.Index(a, "--private")
			return slices.Delete(a, i, i+2)
		}, "start: give --private"},
		{"an unknown flag", func(f *fixture) []string {
			return slices.Insert(f.startArgs(), 1, "--volume", "data")
		}, "start: argument 1 is none of the flags --image, --pin, --name, --prefix, --env-file, --evidence, --private"},
		{"a flag given twice", func(f *fixture) []string {
			a := f.startArgs()
			return slices.Insert(a, slices.Index(a, "--"), "--name", "other")
		}, "start: --name is given twice"},
		{"a pin that is no digest", func(f *fixture) []string {
			a := f.startArgs()
			a[slices.Index(a, "--pin")+1] = "ghcr.io/cybermonklabs/legion/ci:pgvector-textsearch-9521c4ab"
			return a
		}, "start: --pin is no digest reference <repository>@sha256:<64 hexadecimal digits>"},
		{"a remove without --name", func(f *fixture) []string {
			return []string{"remove", "--evidence", f.evidence, "--private", f.private}
		}, "remove: give --name"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.refused(f.run(c.args(f)...), "skew-postgres: "+c.want)
			if f.exists(f.evidence, "env-file.txt") {
				t.Errorf("wrote env-file.txt for a refused command line")
			}
		})
	}
}

func TestTheStartRefusesBeforeDockerWithoutTheReaperOff(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "false", "1"} {
		t.Run(fmt.Sprintf("%s=%q", reaperOff, value), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.env[reaperOff] = value
			f.refused(f.start(), fmt.Sprintf("skew-postgres: %s=%q, so testcontainers-go would start its reaper, Ryuk, whose container publishes a host port Docker chooses: run skew-postgres with %s=true", reaperOff, value, reaperOff))
			if f.exists(f.evidence, "env-file.txt") || f.exists(f.private, "password") {
				t.Errorf("read the env file before it refused the reaper")
			}
		})
	}
}

func TestTheStartRefusesAnEnvFileThatIsNotOneLineOfMode0600(t *testing.T) {
	t.Parallel()
	const formUnknown = "env_file_mode=600\nenv_file_form=UNKNOWN (not one line POSTGRES_PASSWORD=<32 hexadecimal digits>)\n"
	const notForm = "the env file must hold one line POSTGRES_PASSWORD=<32 hexadecimal digits>"
	const notPath = "the env file must be an absolute path whose base name is postgres.env"
	for _, c := range []struct {
		name   string
		setup  func(f *fixture)
		reason string
		record string
	}{
		{"a relative path", func(f *fixture) { f.envFile = "postgres.env" }, notPath, ""},
		{"another base name", func(f *fixture) {
			other := filepath.Join(filepath.Dir(f.envFile), "other.env")
			f.must(os.Rename(f.envFile, other))
			f.envFile = other
		}, notPath, ""},
		{"a symbolic link", func(f *fixture) {
			target := filepath.Join(filepath.Dir(f.envFile), "target.env")
			f.must(os.Rename(f.envFile, target))
			f.must(os.Symlink(target, f.envFile))
		}, "is not a regular file", ""},
		{"a directory", func(f *fixture) {
			f.must(os.Remove(f.envFile))
			f.must(os.Mkdir(f.envFile, 0o700))
		}, "is not a regular file", ""},
		{"a missing file", func(f *fixture) { f.must(os.Remove(f.envFile)) }, "cannot read the env file", ""},
		{"mode 0644", func(f *fixture) { f.must(os.Chmod(f.envFile, 0o644)) }, "the env file must have mode 0600",
			"env_file_mode=644\nenv_file_form=one line POSTGRES_PASSWORD=<32 hexadecimal digits>\n"},
		{"mode 0400", func(f *fixture) { f.must(os.Chmod(f.envFile, 0o400)) }, "the env file must have mode 0600",
			"env_file_mode=400\nenv_file_form=one line POSTGRES_PASSWORD=<32 hexadecimal digits>\n"},
		{"a second line", func(f *fixture) { f.writeEnv("POSTGRES_PASSWORD=" + f.password + "\nOTHER=1\n") }, notForm, formUnknown},
		{"uppercase digits", func(f *fixture) { f.writeEnv("POSTGRES_PASSWORD=ABCDEF0123456789ABCDEF0123456789\n") }, notForm, formUnknown},
		{"31 digits", func(f *fixture) { f.writeEnv("POSTGRES_PASSWORD=" + f.password[1:] + "\n") }, notForm, formUnknown},
		{"another key first", func(f *fixture) { f.writeEnv("OTHER=1\nPOSTGRES_PASSWORD=" + f.password + "\n") }, notForm, formUnknown},
		{"no newline", func(f *fixture) { f.writeEnv("POSTGRES_PASSWORD=" + f.password) }, notForm, formUnknown},
		{"a carriage return", func(f *fixture) { f.writeEnv("POSTGRES_PASSWORD=" + f.password + "\r\n") }, notForm, formUnknown},
		{"a NUL byte", func(f *fixture) { f.writeEnv("POSTGRES_PASSWORD=" + f.password + "\n\x00OTHER=1\n") }, notForm, formUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			c.setup(f)
			f.refused(f.start(), c.reason)
			if c.record == "" {
				if f.exists(f.evidence, "env-file.txt") {
					t.Errorf("wrote env-file.txt for an env file it did not read:\n%s", f.read(f.evidence, "env-file.txt"))
				}
			} else if got := f.read(f.evidence, "env-file.txt"); got != c.record {
				t.Errorf("env-file.txt is\n%s\nwant\n%s", got, c.record)
			}
			if f.exists(f.private, "password") {
				t.Errorf("kept a private copy of a password it refused")
			}
		})
	}
}

func TestTheStartRefusesThePasswordInAnArgument(t *testing.T) {
	t.Parallel()
	set := func(flag string, value func(f *fixture) string) func(f *fixture) []string {
		return func(f *fixture) []string {
			a := f.startArgs()
			a[slices.Index(a, flag)+1] = value(f)
			return a
		}
	}
	for _, c := range []struct {
		name string
		args func(f *fixture) []string
		want string
	}{
		{"--image", set("--image", func(f *fixture) string { return "fixture/postgres:" + f.password }), "--image holds the database password"},
		{"--pin", set("--pin", func(f *fixture) string { return "ghcr.io/cybermonklabs/legion/ci@sha256:" + f.password + f.password }), "--pin holds the database password"},
		{"--name", set("--name", func(f *fixture) string { return f.prefix + "-" + f.password }), "--name holds the database password"},
		{"--prefix", set("--prefix", func(f *fixture) string { return f.password }), "--prefix holds the database password"},
		{"a server argument", func(f *fixture) []string {
			return append(f.startArgs(), "-c", "application_name="+f.password)
		}, "a server argument holds the database password"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.refused(f.run(c.args(f)...), "skew-postgres: "+c.want+"\n")
			if f.exists(f.private, "password") || f.exists(f.private, "intended-container") {
				t.Errorf("wrote the private directory before it refused the arguments")
			}
		})
	}
}

func TestTheStartRefusesANameWithoutThePrefix(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.name = "other-0a1b2c3d"
	f.refused(f.start(), "skew-postgres: the name other-0a1b2c3d does not start with the prefix skew-fixture-pass-\n")
}

func TestTheStartRefusesBeforeDockerWhenItCannotWriteItsFiles(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(f *fixture)
		want  string
	}{
		{"env-file.txt", func(f *fixture) { f.must(os.Mkdir(filepath.Join(f.evidence, "env-file.txt"), 0o700)) }, "could not write the evidence env-file.txt"},
		{"the private directory", func(f *fixture) { f.must(os.RemoveAll(f.private)) }, "could not write password in the private directory"},
		{"intended-container", func(f *fixture) { f.must(os.Mkdir(filepath.Join(f.private, "intended-container"), 0o700)) }, "could not write intended-container in the private directory"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			c.setup(f)
			f.refused(f.start(), "skew-postgres: "+c.want)
		})
	}
}

func TestAStartThatDockerFailsRemovesWhatItLeft(t *testing.T) {
	t.Parallel()
	const conflict = "Error response from daemon: Conflict. The container name is already in use"
	for _, c := range []struct {
		name  string
		setup func(f *fixture)
		want  string
		said  string
	}{
		{"a start that fails", func(f *fixture) { f.docker.fail["start"] = errors.New(conflict) },
			"Docker could not start " + fixtureName + ": " + conflict, "no container " + fixtureName + " was left to remove"},
		{"a start that fails after it made the container", func(f *fixture) {
			f.docker.fail["start"] = errors.New(conflict)
			f.docker.leaves = true
		}, "Docker could not start " + fixtureName + ": " + conflict, "removed " + fixtureName + " after the failed start"},
		{"a start that hangs", func(f *fixture) { f.docker.hang["start"] = true },
			"Docker could not start " + fixtureName + ": timed out after 0.3 s", "no container " + fixtureName + " was left to remove"},
		{"a start whose error holds the password", func(f *fixture) {
			f.docker.fail["start"] = fmt.Errorf("create container: env POSTGRES_PASSWORD=%s refused", f.password)
		}, "Docker could not start " + fixtureName + ": create container: env POSTGRES_PASSWORD=[redacted] refused", "no container " + fixtureName + " was left to remove"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.quick()
			c.setup(f)
			f.failedStart(f.start(), c.want)
			f.said(c.said)
			f.said(f.name + " is gone")
			f.has("postgres-limits.txt", "id="+unread)
			if got := f.read(f.private, "intended-container"); got != f.name+"\n" {
				t.Errorf("intended-container is %q, want %q", got, f.name+"\n")
			}
		})
	}
}

func TestEachWrongDockerRecordFailsTheStartAndRemovesTheContainer(t *testing.T) {
	t.Parallel()
	bindings := network.PortMap{network.MustParsePort("5432/tcp"): {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: "32768"}}}
	bind := []mount.Mount{{Type: mount.TypeBind, Source: "/srv/pg", Target: "/var/lib/postgresql"}}
	two := []mount.Mount{{Type: mount.TypeTmpfs, Target: "/var/lib/postgresql"}, {Type: mount.TypeTmpfs, Target: "/tmp"}}
	other := "sha256:" + strings.Repeat("2", 64)
	for _, c := range []struct {
		name string
		edit func(info *container.InspectResponse)
		want string
	}{
		{"NanoCpus", func(i *container.InspectResponse) { i.HostConfig.NanoCPUs = 1000000000 }, "Docker records NanoCpus=1000000000, not 2000000000"},
		{"Memory", func(i *container.InspectResponse) { i.HostConfig.Memory = 4294967296 }, "Docker records Memory=4294967296, not 2147483648"},
		{"ShmSize", func(i *container.InspectResponse) { i.HostConfig.ShmSize = 536870912 }, "Docker records ShmSize=536870912, not 1073741824"},
		{"image", func(i *container.InspectResponse) { i.Image = other }, "Postgres runs image " + other + ", not " + fixtureImageID},
		{"no mount", func(i *container.InspectResponse) { i.HostConfig.Mounts = []mount.Mount{} }, "Docker records the mounts [], not " + tmpfsMounts},
		{"a bind mount", func(i *container.InspectResponse) { i.HostConfig.Mounts = bind },
			`Docker records the mounts [{"Type":"bind","Source":"/srv/pg","Target":"/var/lib/postgresql"}], not ` + tmpfsMounts},
		{"a second mount", func(i *container.InspectResponse) { i.HostConfig.Mounts = two },
			`Docker records the mounts [{"Type":"tmpfs","Target":"/var/lib/postgresql"},{"Type":"tmpfs","Target":"/tmp"}], not ` + tmpfsMounts},
		{"cgroup namespace", func(i *container.InspectResponse) { i.HostConfig.CgroupnsMode = container.CgroupnsModeHost },
			"Docker records the cgroup namespace mode 'host', not private"},
		{"network", func(i *container.InspectResponse) { i.HostConfig.NetworkMode = "host" }, "Docker records the network mode 'host', not bridge"},
		{"a port binding", func(i *container.InspectResponse) { i.HostConfig.PortBindings = bindings },
			"Docker records the port bindings " + jsonText(bindings) + ", not none"},
		{"every port published", func(i *container.InspectResponse) { i.HostConfig.PublishAllPorts = true }, "Docker records PublishAllPorts=true, not false"},
		{"a published port", func(i *container.InspectResponse) {
			i.NetworkSettings.Ports = network.PortMap{network.MustParsePort("5432/tcp"): {{HostIP: netip.MustParseAddr("0.0.0.0"), HostPort: "32768"}}}
		}, "Docker published the host ports 5432/tcp on 0.0.0.0:32768, not none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.docker.edit = c.edit
			f.failedStart(f.start(), c.want)
			f.said(f.name + " is gone")
			f.has("postgres-limits.txt", "bridge_address="+unread)
		})
	}
}

func TestEachFailedDockerReadingFailsTheStartAndRemovesTheContainer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		setup  func(f *fixture)
		want   string
		memory string
	}{
		{"a short container ID", func(f *fixture) { f.docker.id = "0f1e2d3c" }, "UNKNOWN: Docker did not return a full Postgres container ID", unread},
		{"an inspect that fails", func(f *fixture) { f.docker.fail["inspect"] = errors.New("Error response from daemon: inspect refused") },
			"UNKNOWN: cannot inspect the container " + fixtureName + ": Error response from daemon: inspect refused",
			"UNKNOWN (cannot inspect the container " + fixtureName + ": Error response from daemon: inspect refused)"},
		{"an inspect that hangs", func(f *fixture) { f.docker.hang["inspect"] = true },
			"UNKNOWN: cannot inspect the container " + fixtureName + ": timed out after 0.3 s",
			"UNKNOWN (cannot inspect the container " + fixtureName + ": timed out after 0.3 s)"},
		{"an answer without HostConfig", func(f *fixture) { f.docker.edit = func(i *container.InspectResponse) { i.HostConfig = nil } },
			"UNKNOWN: cannot inspect the container " + fixtureName + ": no HostConfig in the answer of Docker",
			"UNKNOWN (cannot inspect the container " + fixtureName + ": no HostConfig in the answer of Docker)"},
		{"no image ID", func(f *fixture) { f.docker.edit = func(i *container.InspectResponse) { i.Image = "" } },
			"UNKNOWN: Docker did not report the image ID of " + fixtureName, "2147483648"},
		{"an image inspect that fails", func(f *fixture) { f.docker.fail["image"] = errors.New("No such image: " + fixtureImage) },
			"UNKNOWN: cannot inspect the image " + fixtureImage + ": No such image: " + fixtureImage, "2147483648"},
		{"an image without an ID", func(f *fixture) { f.docker.localID = "" },
			"UNKNOWN: cannot inspect the image " + fixtureImage + ": no image ID in the answer of Docker", "2147483648"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.quick()
			c.setup(f)
			f.failedStart(f.start(), c.want)
			f.said(f.name + " is gone")
			f.has("postgres-limits.txt", "Memory="+c.memory)
		})
	}
}

func TestAMissingBridgeAddressFailsTheStart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(f *fixture)
		why   string
	}{
		{"no address", func(f *fixture) {
			f.docker.fail["address"] = errors.New("container has no address on the Docker network bridge")
		},
			"container has no address on the Docker network bridge"},
		{"an address that is no IP address", func(f *fixture) { f.docker.address = "not-an-address" }, `the address "not-an-address" is no IP address`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			c.setup(f)
			reason := "cannot read the address of " + fixtureName + " on the Docker network bridge: " + c.why
			f.failedStart(f.start(), "UNKNOWN: "+reason)
			f.has("postgres-limits.txt", "bridge_address=UNKNOWN ("+reason+")")
			f.has("postgres-limits.txt", "cgroup_view="+unread)
			if asked := f.db.asked(); len(asked) != 0 {
				t.Errorf("asked Postgres %q without its address", asked)
			}
		})
	}
}

func TestTheStartWaitsForPostgresToAnswer(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.quick()
	f.db.answers[statements["ready"]].failFirst = 2
	f.mustStart()
	probes := 0
	for _, statement := range f.db.asked() {
		if statement == "select 1" {
			probes++
		}
	}
	if probes != 3 {
		t.Errorf("asked select 1 %d times, want 3", probes)
	}
}

func TestAPostgresThatNeverAnswersFailsTheStartWithItsRedactedLog(t *testing.T) {
	t.Parallel()
	t.Run("a refused connection", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.quick()
		f.db.fail("ready", errors.New("connection refused"))
		f.docker.logText = "database system is ready\npassword " + f.password + " and ABCDEF0123456789ABCDEF0123456789\n"
		f.failedStart(f.start(), "UNKNOWN: Postgres did not answer select 1 at 192.0.2.7:5432 within 0.8 s: the query failed: connection refused")
		f.said("the log of the container, each run of 32 hexadecimal digits redacted:")
		f.said("  database system is ready")
		f.said("  password [redacted] and [redacted]")
		if strings.Contains(f.stderr.String(), "ABCDEF0123456789ABCDEF0123456789") {
			t.Errorf("standard error holds a run of 32 hexadecimal digits from the log:\n%s", f.stderr)
		}
		if slices.ContainsFunc(f.db.asked(), func(s string) bool { return s != "select 1" }) {
			t.Errorf("read the kernel of a Postgres that never answered: %q", f.db.asked())
		}
	})
	t.Run("a probe that hangs", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.quick()
		f.db.hangOn("ready")
		begin := time.Now()
		code := f.start()
		took := time.Since(begin)
		if code != 1 {
			t.Errorf("the start exited %d, want 1:\n%s", code, f.stderr)
		}
		want := regexp.MustCompile(`(?m)^verification failed: UNKNOWN: Postgres did not answer select 1 at 192\.0\.2\.7:5432 within 0\.8 s: the query timed out after 0\.[0-9]+ s$`)
		if !want.MatchString(f.read(f.evidence, "postgres-limits.txt")) {
			t.Errorf("postgres-limits.txt does not match %s:\n%s", want, f.read(f.evidence, "postgres-limits.txt"))
		}
		if took > 3*time.Second {
			t.Errorf("the start took %s with a readiness limit of 0.8 s", took)
		}
		f.noneLeft()
	})
	t.Run("a log that cannot be read", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.quick()
		f.db.fail("ready", errors.New("connection refused"))
		f.docker.fail["logs"] = errors.New("logs refused")
		f.failedStart(f.start(), "UNKNOWN: Postgres did not answer select 1 at 192.0.2.7:5432 within 0.8 s: the query failed: connection refused")
		f.said("could not read the log of the container: logs refused")
	})
}

func TestEachWrongKernelValueFailsTheStart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, key, value, want string }{
		{"one CPU", "cpu.max", "100000 100000", "the container's kernel cpu.max is 100000 100000, not two CPUs"},
		{"no CPU limit", "cpu.max", "max 100000", "the container's kernel cpu.max is max 100000, not two CPUs"},
		{"a quota with a leading zero", "cpu.max", "0200000 100000", "the container's kernel cpu.max is 0200000 100000, not two CPUs"},
		{"a period with a leading zero", "cpu.max", "200000 0100000", "the container's kernel cpu.max is 200000 0100000, not two CPUs"},
		{"two CPUs only in octal", "cpu.max", "010 4", "the container's kernel cpu.max is 010 4, not two CPUs"},
		{"4 GiB", "memory.max", "4294967296", "the container's kernel memory.max is 4294967296, not 2 GiB"},
		{"no memory limit", "memory.max", "max", "the container's kernel memory.max is max, not 2 GiB"},
		{"a peak of 0", "memory.peak", "0", "the container's kernel memory.peak is 0"},
		{"a nested cgroup", "cgroup", "0::/docker/abc", "Postgres's /proc/self/cgroup is 0::/docker/abc, not the root 0::/ of its private cgroup namespace"},
		{"a two-line cgroup", "cgroup", "12:memory:/docker/abc\n0::/", "Postgres's /proc/self/cgroup is 12:memory:/docker/abc; 0::/, not the root 0::/ of its private cgroup namespace"},
		{"a relative data directory", "data_directory", "pgdata", "Postgres's data_directory is pgdata"},
		{"100 connections", "max_connections", "100", "Postgres allows 100 connections, not 1039"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.db.value(c.key, c.value+"\n")
			f.failedStart(f.start(), c.want)
			if c.key == "cgroup" {
				if got, want := f.lines("postgres-limits.txt", "cgroup_view"), strings.Split(c.value, "\n"); !slices.Equal(got, want) {
					t.Errorf("records the cgroup lines %q, want %q", got, want)
				}
			}
		})
	}
}

func TestARealQueryThatReturnsNoCountFailsTheStart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(f *fixture)
		value string
	}{
		{"a failed query", func(f *fixture) { f.db.fail("real", errors.New("relation pg_database does not exist")) },
			"UNKNOWN (the query failed: relation pg_database does not exist)"},
		{"no row", func(f *fixture) { f.db.answers[realStatement] = &answer{} },
			"UNKNOWN (select count(*) from pg_database returned 0 rows, not one positive count)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			c.setup(f)
			f.failedStart(f.start(), "UNKNOWN real query: "+c.value)
			f.has("postgres-limits.txt", "real_query="+c.value)
		})
	}
}

func TestEachUnreadableKernelValueFailsTheStartWithThePasswordRedacted(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ key, label, record string }{
		{"cgroup", "/proc/self/cgroup", "cgroup_view"},
		{"cpu.max", "cpu.max", "cpu.max"},
		{"memory.peak", "memory.peak", "memory.peak"},
		{"data_directory", "data_directory", "data_directory"},
		{"mountinfo", "/proc/self/mountinfo", "mountinfo"},
		{"max_connections", "max_connections", "max_connections"},
	} {
		t.Run(c.key, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.db.fail(c.key, fmt.Errorf("FATAL: password authentication failed for postgres://postgres:%s@192.0.2.7:5432 token %s", f.password, f.password))
			value := "UNKNOWN (the query failed: FATAL: password authentication failed for postgres://postgres:[redacted]@192.0.2.7:5432 token [redacted])"
			f.failedStart(f.start(), "UNKNOWN "+c.label+": "+value)
			f.has("postgres-limits.txt", c.record+"="+value)
		})
	}
	t.Run("memory.max", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.db.value("memory.max", "UNKNOWN (no such file in the container)")
		f.failedStart(f.start(), "UNKNOWN memory.max: UNKNOWN (no such file in the container)")
	})
}

func TestAKernelReadingThatHangsEndsAtItsDeadline(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.quick()
	f.db.hangOn("memory.peak")
	begin := time.Now()
	code := f.start()
	took := time.Since(begin)
	f.failedStart(code, "UNKNOWN memory.peak: UNKNOWN (the query timed out after 0.3 s)")
	if took > 3*time.Second {
		t.Errorf("the start took %s with a read limit of 0.3 s", took)
	}
}

func TestEachMountinfoLayoutIsAcceptedOrRefusedAsTheShimDid(t *testing.T) {
	t.Parallel()
	const data = "/var/lib/postgresql/18/docker"
	for _, c := range []struct{ layout, refused, status string }{
		{"good", "", "ok"},
		{"grade-pod", "", "ok"},
		{"root-self-parent", "", "ok"},
		{"dash-source", "", "ok"},
		{"stacked-tmpfs-over-ext4-ok", "", "ok"},
		{"tmpfs-on-the-ancestor-mount-ok", "", "ok"},
		{"ancestor-ext4-over-var-lib", data, "ok"},
		{"root-self-parent-ancestor-ext4", data, "ok"},
		{"data-not-tmpfs", data, "ok"},
		{"deeper-volume", data, "ok"},
		{"deeper-tmpfs", data, "ok"},
		{"no-root", data, "no root"},
		{"two-roots", data, "no root"},
		{"two-roots-second-complete", data, "no root"},
		{"orphan-data-parent", data, "ok"},
		{"sibling-mounts-ambiguous", data, "ambiguous"},
		{"similar-prefix", data, "ok"},
		{"stacked-ext4-over-data", data, "ok"},
		{"ancestor-over-dev-hides-shm", shmMountPoint, "ambiguous"},
		{"stacked-shm-512m", shmMountPoint, "ok"},
		{"root-self-parent-shm-512m", shmMountPoint, "ok"},
		{"shm-512m", shmMountPoint, "ok"},
	} {
		t.Run(c.layout, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.db.value("mountinfo", mountinfoText(c.layout)+"\n")
			code := f.start()
			if c.refused == "" {
				if code != 0 {
					t.Fatalf("the start exited %d, want 0:\n%s", code, f.stderr)
				}
				f.has("postgres-limits.txt", "data_mount_resolution=ok")
				f.has("postgres-limits.txt", "shm_mount_resolution=ok")
				switch c.layout {
				case "good":
					f.has("postgres-limits.txt", "data_mount_chain=492 504")
					f.has("postgres-limits.txt", "shm_mount_chain=492 495 500")
				case "grade-pod":
					f.has("postgres-limits.txt", "data_mount_chain=3931 3963")
					f.has("postgres-limits.txt", "shm_mount_chain=3931 3940 3959")
				}
				return
			}
			if code != 1 {
				t.Errorf("the start exited %d, want 1:\n%s", code, f.stderr)
			}
			failed := regexp.MustCompile(`(?m)^verification failed: the kernel serves ` + regexp.QuoteMeta(c.refused) + ` from mount `)
			if !failed.MatchString(f.read(f.evidence, "postgres-limits.txt")) {
				t.Errorf("postgres-limits.txt does not name the path %s the wrong mount serves:\n%s", c.refused, f.read(f.evidence, "postgres-limits.txt"))
			}
			label := "data"
			if c.refused == shmMountPoint {
				label = "shm"
			}
			f.has("postgres-limits.txt", label+"_mount_resolution="+c.status)
			f.noneLeft()
		})
	}
}

func TestASessionThatHoldsAnotherContainerFailsTheStart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		setup  func(f *fixture)
		want   string
		record string
	}{
		{"the reaper beside it", func(f *fixture) { f.docker.lists["session"] = []string{"reaper_fixture-session", fixtureName} },
			"the containers of this process's Testcontainers session are reaper_fixture-session " + fixtureName + ", not " + fixtureName + " alone",
			"reaper_fixture-session " + fixtureName},
		{"no container", func(f *fixture) { f.docker.lists["session"] = []string{} },
			"the containers of this process's Testcontainers session are none, not " + fixtureName + " alone", "none"},
		{"a listing that fails", func(f *fixture) { f.docker.fail["session"] = errors.New("list refused") },
			"UNKNOWN: cannot list the containers of this process's Testcontainers session: list refused",
			"UNKNOWN (cannot list the containers of this process's Testcontainers session: list refused)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			c.setup(f)
			f.failedStart(f.start(), c.want)
			f.has("postgres-limits.txt", "session_containers="+c.record)
		})
	}
}

func TestTheCleanupFilterMustFindTheContainerAlone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		setup   func(f *fixture)
		want    string
		matches string
	}{
		{"nothing", func(f *fixture) { f.docker.lists["prefix"] = []string{} },
			"the cleanup filter did not identify the live Postgres container: it found none", "none"},
		{"another container too", func(f *fixture) { f.docker.lists["prefix"] = []string{fixtureName, "skew-fixture-pass-ffffffff"} },
			"the cleanup filter did not identify the live Postgres container: it found " + fixtureName + " skew-fixture-pass-ffffffff",
			fixtureName + " skew-fixture-pass-ffffffff"},
		{"a listing that fails", func(f *fixture) { f.docker.fail["prefix"] = errors.New("list refused") },
			"UNKNOWN: the cleanup filter could not list the containers named skew-fixture-pass-*: list refused", "UNKNOWN (list refused)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			c.setup(f)
			f.failedStart(f.start(), c.want)
			if got, want := f.read(f.evidence, "cleanup-control.txt"), "docker ps -a matches while Postgres is running: "+c.matches+"\n"; got != want {
				t.Errorf("cleanup-control.txt is %q, want %q", got, want)
			}
		})
	}
}

func TestUnwritableFilesAfterTheStartRemoveTheContainer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, dir, file, want string }{
		{"postgres-limits.txt", "evidence", "postgres-limits.txt", "could not write the evidence postgres-limits.txt: "},
		{"cleanup-control.txt", "evidence", "cleanup-control.txt", "could not write the evidence cleanup-control.txt: "},
		{"the verified container", "private", "container", "could not record the verified container in the private directory: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			dir := map[string]string{"evidence": f.evidence, "private": f.private}[c.dir]
			f.must(os.Mkdir(filepath.Join(dir, c.file), 0o700))
			if code := f.start(); code != 1 {
				t.Errorf("the start exited %d, want 1:\n%s", code, f.stderr)
			}
			if !strings.Contains(f.stderr.String(), "skew-postgres: "+c.want) {
				t.Errorf("standard error does not name the failed write %q:\n%s", c.want, f.stderr)
			}
			if f.stdout.String() != "" {
				t.Errorf("printed %q on standard output after a failed start", f.stdout)
			}
			if got := f.removedNames(); !slices.Equal(got, []string{f.name}) {
				t.Errorf("removed %v, want %s", got, f.name)
			}
			f.noneLeft()
			if code := f.remove(); code != 0 {
				t.Errorf("the removal exited %d, want 0:\n%s", code, f.stderr)
			}
			f.said("no container " + f.name + " to remove")
			if f.exists(f.evidence, "postgres-final.txt") {
				t.Errorf("took final evidence of a container that was never verified")
			}
		})
	}
}

func TestAFailedStartSaysWhenItCannotRemoveTheContainer(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.docker.edit = func(i *container.InspectResponse) { i.HostConfig.Memory = 4294967296 }
	f.docker.fail["remove"] = errors.New("removal refused")
	if code := f.start(); code != 1 {
		t.Errorf("the start exited %d, want 1:\n%s", code, f.stderr)
	}
	f.has("postgres-limits.txt", "verification failed: Docker records Memory=4294967296, not 2147483648")
	f.said("could not remove " + f.name + " after the failed start: removal refused")
	f.said(f.name + " is still there: docker ps -a lists " + f.name)
}

func TestAFinalReadingThatFailsIsRecordedAndTheRemovalStillHappens(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.mustStart()
	f.db.fail("memory.peak", errors.New("connection refused"))
	f.db.fail("sample", errors.New("connection refused"))
	if code := f.remove(); code != 0 {
		t.Fatalf("the removal exited %d, want 0:\n%s", code, f.stderr)
	}
	f.final("memory.peak", "UNKNOWN (the query failed: connection refused)")
	f.final("memory.events", goodEventsLine)
	f.final("pg_stat_database", "UNKNOWN (the query failed: connection refused)")
	if f.exists(f.evidence, "pg-stat-final.tsv") {
		t.Errorf("wrote pg-stat-final.tsv for a sample that failed")
	}
	f.noneLeft()
}

func TestHungFinalReadingsEndWithinTheRemovalBudget(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.mustStart()
	f.db.hangEverything()
	begin := time.Now()
	code := f.remove()
	took := time.Since(begin)
	if code != 0 {
		t.Errorf("the removal exited %d, want 0:\n%s", code, f.stderr)
	}
	if took > 6*time.Second {
		t.Errorf("the removal took %s, want at most 6 s", took)
	}
	f.final("memory.peak", "UNKNOWN (the query timed out after 1.5 s)")
	f.final("memory.events", "UNKNOWN (the query timed out after 1 s)")
	sample := regexp.MustCompile(`\AUNKNOWN \((the query timed out after [0-9.]+ s|not read: no time left of the 4\.5 s removal budget)\)\z`)
	if got := f.lines("postgres-final.txt", "pg_stat_database"); len(got) != 1 || !sample.MatchString(got[0]) {
		t.Errorf("postgres-final.txt holds pg_stat_database=%q, want it to match %s", got, sample)
	}
	if got := f.removedNames(); !slices.Equal(got, []string{f.name}) {
		t.Errorf("removed %v, want %s", got, f.name)
	}
}

func TestAHungAddressLookupEndsWithinTheRemovalBudget(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.mustStart()
	f.change(func(d *fakeDocker) { d.hang["bridge"] = true })
	begin := time.Now()
	code := f.remove()
	took := time.Since(begin)
	if code != 0 {
		t.Errorf("the removal exited %d, want 0:\n%s", code, f.stderr)
	}
	if took > 6*time.Second {
		t.Errorf("the removal took %s, want at most 6 s", took)
	}
	reason := "UNKNOWN (cannot read the address of " + f.name + " on the Docker network bridge: timed out after 1.5 s)"
	f.final("memory.peak", reason)
	f.final("memory.events", reason)
	f.final("pg_stat_database", reason)
	f.noneLeft()
}

func TestNoTimeLeftOfTheBudgetReadsNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.mustStart()
	calls, asked := len(f.docker.called()), len(f.db.asked())
	f.limits.final = 250 * time.Millisecond
	if code := f.remove(); code != 0 {
		t.Errorf("the removal exited %d, want 0:\n%s", code, f.stderr)
	}
	reason := "UNKNOWN (not read: no time left of the 0.25 s removal budget)"
	f.final("memory.peak", reason)
	f.final("memory.events", reason)
	f.final("pg_stat_database", reason)
	if got := f.docker.called()[calls:]; !slices.Equal(got, []string{"daemon", "remove", "gone"}) {
		t.Errorf("asked Docker %v at the removal, want [daemon remove gone]", got)
	}
	if got := f.db.asked()[asked:]; len(got) != 0 {
		t.Errorf("asked Postgres %q with no time left", got)
	}
}

func TestALostPrivatePasswordReadsNothingAndStillRemoves(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(f *fixture)
	}{
		{"a missing password", func(f *fixture) { f.must(os.Remove(filepath.Join(f.private, "password"))) }},
		{"a password of four digits", func(f *fixture) { f.must(os.WriteFile(filepath.Join(f.private, "password"), []byte("0123\n"), 0o600)) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.mustStart()
			calls, asked := len(f.docker.called()), len(f.db.asked())
			c.setup(f)
			if code := f.remove(); code != 0 {
				t.Errorf("the removal exited %d, want 0:\n%s", code, f.stderr)
			}
			reason := "UNKNOWN (not read: no database password in the private copy of the env file)"
			f.final("memory.peak", reason)
			f.final("memory.events", reason)
			f.final("pg_stat_database", reason)
			if got := f.docker.called()[calls:]; !slices.Equal(got, []string{"daemon", "remove", "gone"}) {
				t.Errorf("asked Docker %v at the removal, want [daemon remove gone]", got)
			}
			if got := f.db.asked()[asked:]; len(got) != 0 {
				t.Errorf("asked Postgres %q without a password", got)
			}
			f.noneLeft()
		})
	}
}

func TestUnwritableFinalEvidenceStillRemovesTheContainer(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(f *fixture)
		said  []string
	}{
		{"both files are directories", func(f *fixture) {
			f.must(os.Mkdir(filepath.Join(f.evidence, "postgres-final.txt"), 0o700))
			f.must(os.Mkdir(filepath.Join(f.evidence, "pg-stat-final.tsv"), 0o700))
		}, []string{"could not write the evidence pg-stat-final.tsv: ", "could not write the evidence postgres-final.txt: "}},
		{"no evidence directory", func(f *fixture) { f.must(os.RemoveAll(f.evidence)) },
			[]string{"could not write the evidence pg-stat-final.tsv: ", "could not write the evidence postgres-final.txt: "}},
		{"a pipe that nobody reads", func(f *fixture) {
			fifo := filepath.Join(f.evidence, "postgres-final.txt")
			f.must(syscall.Mkfifo(fifo, 0o644))
			f.t.Cleanup(func() { _ = os.Remove(fifo) })
		}, []string{"could not write the evidence postgres-final.txt: "}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.mustStart()
			c.setup(f)
			begin := time.Now()
			code := f.remove()
			took := time.Since(begin)
			if code != 0 {
				t.Errorf("the removal exited %d, want 0:\n%s", code, f.stderr)
			}
			if took > 6*time.Second {
				t.Errorf("the removal took %s, want at most 6 s", took)
			}
			for _, text := range c.said {
				if !strings.Contains(f.stderr.String(), "skew-postgres: "+text) {
					t.Errorf("standard error does not say %q:\n%s", text, f.stderr)
				}
			}
			if got := f.removedNames(); !slices.Equal(got, []string{f.name}) {
				t.Errorf("removed %v, want %s", got, f.name)
			}
			f.noneLeft()
		})
	}
}

func TestTheRemovalOfAnUnverifiedContainerTakesNoFinalEvidence(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.mustStart()
	other := "skew-fixture-pass-ffffffff"
	f.change(func(d *fakeDocker) { d.existing[other] = true })
	if code := f.run("remove", "--name", other, "--evidence", f.evidence, "--private", f.private); code != 0 {
		t.Errorf("the removal exited %d, want 0:\n%s", code, f.stderr)
	}
	if f.exists(f.evidence, "postgres-final.txt") {
		t.Errorf("took final evidence of %s, which the start did not verify", other)
	}
	if got := f.removedNames(); !slices.Equal(got, []string{other}) {
		t.Errorf("removed %v, want %s", got, other)
	}
	f.said(other + " is gone")
}

func TestTheRemovalOfAMissingContainerExitsZero(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if code := f.remove(); code != 0 {
		t.Errorf("the removal exited %d, want 0:\n%s", code, f.stderr)
	}
	f.said("no container " + f.name + " to remove")
	if f.exists(f.evidence, "postgres-final.txt") {
		t.Errorf("took final evidence of a container that never started")
	}
}

func TestARemovalThatFailsExitsOne(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		setup func(f *fixture)
		said  string
	}{
		{"a removal that fails", func(f *fixture) {
			f.change(func(d *fakeDocker) {
				d.fail["remove"] = errors.New("Error response from daemon: removal of container is already in progress")
			})
		}, "could not remove " + fixtureName + ": Error response from daemon: removal of container is already in progress"},
		{"a removal that hangs", func(f *fixture) {
			f.limits.removal = 300 * time.Millisecond
			f.change(func(d *fakeDocker) { d.hang["remove"] = true })
		}, "could not remove " + fixtureName + ": timed out after 0.3 s"},
		{"a container still listed", func(f *fixture) {
			f.change(func(d *fakeDocker) { d.lists["gone"] = []string{fixtureName} })
		}, fixtureName + " is still there: docker ps -a lists " + fixtureName},
		{"a listing that fails", func(f *fixture) {
			f.change(func(d *fakeDocker) { d.fail["gone"] = errors.New("list refused") })
		}, "UNKNOWN whether " + fixtureName + " is gone: cannot list it: list refused"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.mustStart()
			c.setup(f)
			if code := f.remove(); code != 1 {
				t.Errorf("the removal exited %d, want 1:\n%s", code, f.stderr)
			}
			f.said(c.said)
			f.final("memory.peak", "107757568")
		})
	}
}

func TestTheStartAndTheRemovalRefuseADockerOtherThanTheOneDockerHostNames(t *testing.T) {
	t.Parallel()
	const other = "unix:///run/user/1000/docker.sock"
	for _, c := range []struct {
		name  string
		setup func(f *fixture)
		want  string
	}{
		{"an empty DOCKER_HOST", func(f *fixture) { f.env["DOCKER_HOST"] = "" },
			"DOCKER_HOST is empty: skew-postgres starts and removes its container only on the Docker that DOCKER_HOST names"},
		{"Testcontainers on another Docker", func(f *fixture) { f.change(func(d *fakeDocker) { d.daemonAt = other }) },
			"Testcontainers would use the Docker at " + other + ", not " + fixtureDocker + ", which DOCKER_HOST names: the tc.host of ~/.testcontainers.properties comes before DOCKER_HOST, and Testcontainers moves on to another Docker when one does not answer"},
		{"a Docker client that fails", func(f *fixture) {
			f.change(func(d *fakeDocker) { d.fail["daemon"] = errors.New("no Docker answered") })
		},
			"cannot tell which Docker Testcontainers would use: no Docker answered"},
		{"a Docker client that hangs", func(f *fixture) { f.change(func(d *fakeDocker) { d.hang["daemon"] = true }) },
			"cannot tell which Docker Testcontainers would use: timed out after 0.3 s"},
	} {
		for _, command := range []string{"start", "remove"} {
			t.Run(c.name+" refuses the "+command, func(t *testing.T) {
				t.Parallel()
				f := newFixture(t)
				f.quick()
				f.change(func(d *fakeDocker) { d.existing[f.name] = true })
				c.setup(f)
				run, left := f.start, []string{f.name}
				if command == "remove" {
					run = f.remove
				}
				if code := run(); code != 2 {
					t.Errorf("the %s exited %d, want 2:\n%s", command, code, f.stderr)
				}
				f.said(c.want)
				for _, call := range f.docker.called() {
					if call != "daemon" {
						t.Errorf("asked Docker %v, want nothing but which Docker it would use", f.docker.called())
						break
					}
				}
				if got := f.docker.left(); !slices.Equal(got, left) {
					t.Errorf("left the containers %v, want %v", got, left)
				}
				if f.stdout.String() != "" {
					t.Errorf("printed %q on standard output, want nothing", f.stdout)
				}
				if f.exists(f.evidence, "postgres-limits.txt") || f.exists(f.evidence, "postgres-final.txt") {
					t.Errorf("wrote evidence of a container on a Docker it refused")
				}
			})
		}
	}
}

const daemonProbe = "SKEW_POSTGRES_DAEMON_PROBE"

func TestTheDockerCheckSeesTheDockerThatTestcontainersPicks(t *testing.T) {
	if os.Getenv(daemonProbe) != "" {
		host, err := (&realDocker{}).daemon(context.Background())
		fmt.Printf("daemon=%s error=%v\n", host, err)
		return
	}
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "skew-docker-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	checked, other := dockerAPI(t, filepath.Join(dir, "checked.sock")), dockerAPI(t, filepath.Join(dir, "other.sock"))
	silent := "unix://" + filepath.Join(dir, "silent.sock")
	for _, c := range []struct {
		name, dockerHost, properties, want string
	}{
		{"DOCKER_HOST alone", checked, "", "daemon=" + checked + " error=<nil>"},
		{"tc.host before DOCKER_HOST", checked, "tc.host=" + other + "\n", "daemon=" + other + " error=<nil>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := probeDaemon(t, c.dockerHost, c.properties); got != c.want {
				t.Errorf("Testcontainers' client says %q, want %q", got, c.want)
			}
		})
	}
	t.Run("a DOCKER_HOST that does not answer", func(t *testing.T) {
		got := probeDaemon(t, silent, "docker.host="+other+"\n")
		if got == "daemon="+silent+" error=<nil>" || !strings.HasSuffix(got, " error=<nil>") {
			t.Errorf("Testcontainers' client says %q, want another Docker than %s", got, silent)
		}
	})
}

const createProbe = "SKEW_POSTGRES_CREATE_PROBE"

func TestTheStartPutsTheContainerOnTheDefaultBridgeAndCreatesNoNetwork(t *testing.T) {
	if os.Getenv(createProbe) != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, err := (&realDocker{}).start(ctx, request{image: "skew-probe:1", name: "skew-probe-0badc0de", host: func(*container.HostConfig) {}})
		fmt.Printf("start error=%v\n", err)
		return
	}
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "skew-create-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	api := &recordingDocker{}
	host := api.serve(t, filepath.Join(dir, "docker.sock"))
	home := t.TempDir()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTheStartPutsTheContainerOnTheDefaultBridgeAndCreatesNoNetwork$")
	dropped := regexp.MustCompile(`\A(DOCKER_[^=]*|TESTCONTAINERS_[^=]*|HOME|XML_OUTPUT_FILE|TEST_PREMATURE_EXIT_FILE|TESTBRIDGE_TEST_ONLY)=`)
	for _, variable := range os.Environ() {
		if !dropped.MatchString(variable) {
			cmd.Env = append(cmd.Env, variable)
		}
	}
	cmd.Env = append(cmd.Env, "HOME="+home, "DOCKER_HOST="+host, "TESTCONTAINERS_RYUK_DISABLED=true", createProbe+"=1")
	output, _ := cmd.CombinedOutput()
	if !strings.Contains(string(output), "start error=") || !strings.Contains(string(output), "the probe stops before the container exists") {
		t.Fatalf("the start did not reach the container create:\n%s", output)
	}
	calls, creates := api.recorded()
	if slices.Contains(calls, "POST /networks/create") {
		t.Errorf("the start created a network; Docker calls: %v", calls)
	}
	if len(creates) != 1 {
		t.Fatalf("the start sent %d container creates, want 1; Docker calls: %v", len(creates), calls)
	}
	var body struct {
		HostConfig       struct{ NetworkMode string }
		NetworkingConfig struct{ EndpointsConfig map[string]json.RawMessage }
	}
	if err := json.Unmarshal(creates[0], &body); err != nil {
		t.Fatalf("cannot read the container create: %v\n%s", err, creates[0])
	}
	for name := range body.NetworkingConfig.EndpointsConfig {
		if name != "bridge" {
			t.Errorf("the container joins the network %q, not the default bridge alone", name)
		}
	}
	if mode := body.HostConfig.NetworkMode; mode != "" && mode != "default" && mode != "bridge" {
		t.Errorf("the container's network mode is %q, not the default bridge", mode)
	}
}

type recordingDocker struct {
	mu      sync.Mutex
	calls   []string
	creates [][]byte
}

func (d *recordingDocker) recorded() ([]string, [][]byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls), slices.Clone(d.creates)
}

func (d *recordingDocker) serve(t *testing.T, path string) string {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	version := regexp.MustCompile(`\A/v[0-9.]+/`)
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := r.Method + " " + version.ReplaceAllString(r.URL.Path, "/")
		body, _ := io.ReadAll(r.Body)
		d.mu.Lock()
		d.calls = append(d.calls, call)
		if call == "POST /containers/create" {
			d.creates = append(d.creates, body)
		}
		d.mu.Unlock()
		w.Header().Set("Api-Version", "1.47")
		w.Header().Set("Content-Type", "application/json")
		switch call {
		case "GET /networks":
			_, _ = w.Write([]byte(`[{"Name":"bridge","Id":"bridge-id","Driver":"bridge"},{"Name":"host","Id":"host-id","Driver":"host"},{"Name":"none","Id":"none-id","Driver":"null"}]`))
		case "POST /networks/create":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"created-id"}`))
		case "GET /images/skew-probe:1/json":
			_, _ = w.Write([]byte(`{"Id":"sha256:0badc0de","Config":{}}`))
		case "POST /containers/create":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"the probe stops before the container exists"}`))
		default:
			_, _ = w.Write([]byte("{}"))
		}
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return "unix://" + path
}

func probeDaemon(t *testing.T, dockerHost, properties string) string {
	t.Helper()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".testcontainers.properties"), []byte(properties), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTheDockerCheckSeesTheDockerThatTestcontainersPicks$")
	dropped := regexp.MustCompile(`\A(DOCKER_[^=]*|TESTCONTAINERS_[^=]*|HOME|XML_OUTPUT_FILE|TEST_PREMATURE_EXIT_FILE|TESTBRIDGE_TEST_ONLY)=`)
	for _, variable := range os.Environ() {
		if !dropped.MatchString(variable) {
			cmd.Env = append(cmd.Env, variable)
		}
	}
	cmd.Env = append(cmd.Env, "HOME="+home, "DOCKER_HOST="+dockerHost, daemonProbe+"=1")
	output, err := cmd.CombinedOutput()
	for _, line := range strings.Split(string(output), "\n") {
		if strings.HasPrefix(line, "daemon=") {
			return line
		}
	}
	t.Fatalf("the probe printed no daemon= line (%v):\n%s", err, output)
	return ""
}

func dockerAPI(t *testing.T, path string) string {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Api-Version", "1.47")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return "unix://" + path
}
