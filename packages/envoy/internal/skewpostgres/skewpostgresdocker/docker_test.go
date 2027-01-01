package skewpostgresdocker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/skewpostgres"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testbridge"
)

var answer = regexp.MustCompile(`\Aid=[0-9a-f]{64}\naddress=(\S+)\n\z`)

var realQuery = regexp.MustCompile(`(?m)^real_query=select count\(\*\) from pg_database returned [1-9][0-9]*$`)

var finalPeak = regexp.MustCompile(`(?m)^memory\.peak=[1-9][0-9]*$`)

var finalSample = regexp.MustCompile(`(?m)^pg_stat_database=[1-9][0-9]* rows in pg-stat-final\.tsv$`)

func TestTheHarnessStartsPostgresWithEveryLimitAndAWrongLimitLeavesNoContainer(t *testing.T) {
	t.Parallel()
	testbridge.RequireReaperOff(t)
	image := required(t, "SKEW_POSTGRES_IMAGE")
	pin := required(t, "SKEW_POSTGRES_PIN")
	if os.Getenv("DOCKER_HOST") == "" {
		t.Fatal("DOCKER_HOST is empty: skew-postgres runs only on the Docker that DOCKER_HOST names; with-tools.sh sets it to CI's test Docker, and outside CI it names your Docker")
	}

	t.Run("a correct start passes every check and its removal leaves no container", func(t *testing.T) {
		a := newArm(t, image, pin)
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
		begin := time.Now()
		code := skewpostgres.Run(ctx, a.startArgs(), stdout, stderr)
		t.Logf("the start exited %d after %s", code, time.Since(begin).Round(time.Millisecond))
		if code != 0 {
			t.Fatalf("the start exited %d, want 0:\n%s", code, stderr)
		}
		match := answer.FindStringSubmatch(stdout.String())
		if match == nil || net.ParseIP(match[1]) == nil {
			t.Fatalf("standard output is %q, want id=<64 hexadecimal digits> and address=<IP address>", stdout)
		}
		for _, line := range []string{
			"container=" + a.name,
			"image_pin=" + a.pin,
			"NanoCpus=2000000000",
			"Memory=2147483648",
			"ShmSize=1073741824",
			"CgroupnsMode=private",
			`Mounts=[{"Type":"tmpfs","Target":"/var/lib/postgresql"}]`,
			"NetworkMode=bridge",
			"bridge_address=" + match[1],
			"cgroup_view=0::/",
			"memory.max=2147483648",
			"data_mount_resolution=ok",
			"shm_mount_resolution=ok",
			"max_connections=1039",
			"session_containers=" + a.name,
		} {
			a.has("postgres-limits.txt", line)
		}
		limits := a.evidenceFile("postgres-limits.txt")
		if !realQuery.MatchString(limits) || strings.Contains(limits, "verification failed") {
			t.Errorf("postgres-limits.txt records no count from pg_database, or a failure:\n%s", limits)
		}
		if got, want := a.evidenceFile("cleanup-control.txt"), "docker ps -a matches while Postgres is running: "+a.name+"\n"; got != want {
			t.Errorf("cleanup-control.txt is %q, want %q", got, want)
		}
		if got := a.containers(ctx); !slices.Equal(got, []string{a.name}) {
			t.Errorf("Docker lists %v under the name %s, want the started container", got, a.name)
		}

		begin = time.Now()
		code = skewpostgres.Run(ctx, a.removeArgs(), stdout, stderr)
		t.Logf("the removal exited %d after %s", code, time.Since(begin).Round(time.Millisecond))
		if code != 0 {
			t.Fatalf("the removal exited %d, want 0:\n%s", code, stderr)
		}
		final := a.evidenceFile("postgres-final.txt")
		if !finalPeak.MatchString(final) || !finalSample.MatchString(final) {
			t.Errorf("postgres-final.txt records no memory.peak or no pg_stat_database sample:\n%s", final)
		}
		tsv := strings.Split(a.evidenceFile("pg-stat-final.tsv"), "\n")
		if len(tsv) < 3 || tsv[1] != "datname\tnumbackends\txact_commit\ttup_inserted\ttup_returned" {
			t.Errorf("pg-stat-final.tsv is %q, want a sample_utc line, the header and the rows", tsv)
		}
		if got := a.containers(ctx); len(got) != 0 {
			t.Errorf("Docker still lists %v after the removal", got)
		}
		a.holdsNoPassword(stdout, stderr)
	})

	t.Run("a start with Memory 4 GiB fails with the Memory reason and leaves no container", func(t *testing.T) {
		a := newArm(t, image, pin)
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
		begin := time.Now()
		code := skewpostgres.Run(ctx, a.startArgs(), stdout, stderr, wrongMemory())
		t.Logf("the start exited %d after %s", code, time.Since(begin).Round(time.Millisecond))
		if code != 1 {
			t.Errorf("the start exited %d, want 1:\n%s", code, stderr)
		}
		reason := "Docker records Memory=4294967296, not 2147483648"
		if !strings.Contains(stderr.String(), "skew-postgres: "+reason+"\n") {
			t.Errorf("standard error does not name the reason %q:\n%s", reason, stderr)
		}
		a.has("postgres-limits.txt", "verification failed: "+reason)
		a.has("postgres-limits.txt", "Memory=4294967296")
		if limits := strings.Split(a.evidenceFile("postgres-limits.txt"), "\n"); !slices.Contains(limits, "PortBindings={}") && !slices.Contains(limits, "PortBindings=null") {
			t.Errorf("postgres-limits.txt records a port binding, so the wrapped host configuration lost testbridge.NoPublish:\n%s", strings.Join(limits, "\n"))
		}
		if stdout.String() != "" {
			t.Errorf("printed %q on standard output after a failed start", stdout)
		}
		if _, err := os.Lstat(filepath.Join(a.private, "container")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("recorded the container as verified after a failed start (%v)", err)
		}
		if !strings.Contains(stderr.String(), "skew-postgres: "+a.name+" is gone\n") {
			t.Errorf("standard error does not say that %s is gone:\n%s", a.name, stderr)
		}
		if got := a.containers(ctx); len(got) != 0 {
			t.Errorf("Docker still lists %v after the failed start", got)
		}
		a.holdsNoPassword(stdout, stderr)
	})
}

func wrongMemory() testcontainers.CustomizeRequestOption {
	return func(req *testcontainers.GenericContainerRequest) error {
		modify := req.HostConfigModifier
		if modify == nil {
			return errors.New("the request holds no host configuration modifier to wrap")
		}
		req.HostConfigModifier = func(host *container.HostConfig) {
			modify(host)
			host.Memory = 4 << 30
		}
		return nil
	}
}

func required(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is empty: the Bazel target passes it", name)
	}
	return value
}

func randomHex(t *testing.T, size int) string {
	t.Helper()
	bytes := make([]byte, size)
	if _, err := rand.Read(bytes); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(bytes)
}

type lockedBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

type arm struct {
	t *testing.T

	image, pin, evidence, private, envFile, password, prefix, name string
}

func newArm(t *testing.T, image, pin string) *arm {
	t.Helper()
	dir := t.TempDir()
	a := &arm{
		t:        t,
		image:    image,
		pin:      pin,
		evidence: filepath.Join(dir, "evidence"),
		private:  filepath.Join(dir, "private"),
		envFile:  filepath.Join(dir, "env", "postgres.env"),
		password: randomHex(t, 16),
		prefix:   "skew-postgres-test-" + randomHex(t, 4),
	}
	a.name = a.prefix + "-" + randomHex(t, 4)
	if out := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); out != "" {
		a.evidence = filepath.Join(out, strings.ReplaceAll(t.Name(), "/", "."))
	}
	for _, directory := range []string{a.evidence, a.private, filepath.Dir(a.envFile)} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(a.envFile, []byte("POSTGRES_PASSWORD="+a.password+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(a.envFile, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.forceRemove)
	return a
}

func (a *arm) startArgs() []string {
	return []string{
		"start", "--image", a.image, "--pin", a.pin, "--name", a.name, "--prefix", a.prefix,
		"--env-file", a.envFile, "--evidence", a.evidence, "--private", a.private, "--",
		"postgres", "-c", "fsync=off", "-c", "full_page_writes=off", "-c", "synchronous_commit=off", "-c", "max_connections=1039",
		"-c", "max_prepared_transactions=10", "-c", "pg_textsearch.compress_segments=off",
	}
}

func (a *arm) removeArgs() []string {
	return []string{"remove", "--name", a.name, "--evidence", a.evidence, "--private", a.private}
}

func (a *arm) evidenceFile(name string) string {
	content, err := os.ReadFile(filepath.Join(a.evidence, name))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(content)
}

func (a *arm) has(name, line string) {
	a.t.Helper()
	if !slices.Contains(strings.Split(a.evidenceFile(name), "\n"), line) {
		a.t.Errorf("%s has no line %q:\n%s", name, line, a.evidenceFile(name))
	}
}

func (a *arm) containers(ctx context.Context) []string {
	a.t.Helper()
	cli, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		a.t.Fatalf("connect to Docker: %v", err)
	}
	defer func() { _ = cli.Close() }()
	filter := make(client.Filters).Add("name", "^/"+regexp.QuoteMeta(a.name)+"$")
	result, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: filter})
	if err != nil {
		a.t.Fatalf("list the containers named %s: %v", a.name, err)
	}
	var names []string
	for _, item := range result.Items {
		for _, name := range item.Names {
			names = append(names, strings.TrimPrefix(name, "/"))
		}
	}
	return names
}

func (a *arm) forceRemove() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cli, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		a.t.Errorf("connect to Docker to remove %s: %v", a.name, err)
		return
	}
	defer func() { _ = cli.Close() }()
	_, err = cli.ContainerRemove(ctx, a.name, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	if err != nil && !cerrdefs.IsNotFound(err) {
		a.t.Errorf("remove %s: %v", a.name, err)
	}
}

func (a *arm) holdsNoPassword(outputs ...*lockedBuffer) {
	a.t.Helper()
	for _, output := range outputs {
		if strings.Contains(output.String(), a.password) {
			a.t.Errorf("the program's output holds the database password")
		}
	}
	read := 0
	err := filepath.WalkDir(a.evidence, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		read++
		if strings.Contains(string(content), a.password) {
			a.t.Errorf("the evidence file %s holds the database password", path)
		}
		return nil
	})
	if err != nil {
		a.t.Errorf("read the evidence: %v", err)
	}
	if read == 0 {
		a.t.Errorf("found no evidence file in %s to check for the password", a.evidence)
	}
}
