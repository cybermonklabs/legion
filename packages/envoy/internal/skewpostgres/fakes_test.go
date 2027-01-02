package skewpostgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
)

const (
	fixtureID      = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0"
	fixtureImageID = "sha256:1ac8204f475c5a2bbb22a0a96e7081bff3ddd0c850d94100cf2ec0d9229a71fb"
	fixturePin     = "ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442"
	fixtureImage   = "fixture/postgres:pinned"
	fixtureAddress = "192.0.2.7"
	fixtureSession = "fixture-session"
	fixtureDocker  = "unix:///fixture/docker.sock"
	fixturePrefix  = "skew-fixture-pass"
	fixtureName    = "skew-fixture-pass-0a1b2c3d"
	goodEvents     = "low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\noom_group_kill 0\n"
)

var statements = map[string]string{
	"ready":           "select 1",
	"cgroup":          kernelRead("/proc/self/cgroup"),
	"cpu.max":         kernelRead("/sys/fs/cgroup/cpu.max"),
	"memory.max":      kernelRead("/sys/fs/cgroup/memory.max"),
	"memory.peak":     kernelRead("/sys/fs/cgroup/memory.peak"),
	"memory.events":   kernelRead("/sys/fs/cgroup/memory.events"),
	"data_directory":  "show data_directory",
	"mountinfo":       kernelRead("/proc/self/mountinfo"),
	"max_connections": "show max_connections",
	"real":            realStatement,
	"sample":          sampleStatement,
}

var sampleRows = [][]string{
	{"postgres", "1", "23", "0", "2209"},
	{"template0", "0", "0", "0", "0"},
	{"template1", "0", "905", "17958", "73792"},
}

type fakeDocker struct {
	mu       sync.Mutex
	release  chan struct{}
	calls    []string
	requests []request
	existing map[string]bool
	removed  []string
	host     container.HostConfig
	daemonAt string
	id       string
	image    string
	localID  string
	address  string
	logText  string
	edit     func(*container.InspectResponse)
	fail     map[string]error
	hang     map[string]bool
	lists    map[string][]string
	leaves   bool
	onStart  func()
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{
		release:  make(chan struct{}),
		existing: map[string]bool{},
		id:       fixtureID,
		daemonAt: fixtureDocker,
		image:    fixtureImageID,
		localID:  fixtureImageID,
		address:  fixtureAddress,
		fail:     map[string]error{},
		hang:     map[string]bool{},
		lists:    map[string][]string{},
	}
}

func (d *fakeDocker) enter(operation string) error {
	d.mu.Lock()
	d.calls = append(d.calls, operation)
	err, hang := d.fail[operation], d.hang[operation]
	d.mu.Unlock()
	if hang {
		<-d.release
	}
	return err
}

func (d *fakeDocker) called() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

func (d *fakeDocker) daemon(context.Context) (string, error) {
	if err := d.enter("daemon"); err != nil {
		return "", err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.daemonAt, nil
}

func (d *fakeDocker) start(_ context.Context, r request) (started, error) {
	if d.onStart != nil {
		d.onStart()
	}
	err := d.enter("start")
	d.mu.Lock()
	defer d.mu.Unlock()
	d.requests = append(d.requests, r)
	if err != nil && !d.leaves {
		return nil, err
	}
	d.host = container.HostConfig{}
	r.host(&d.host)
	d.existing[r.name] = true
	if err != nil {
		return nil, err
	}
	return fakeStarted{d}, nil
}

func (d *fakeDocker) inspect(_ context.Context, id string) (container.InspectResponse, error) {
	if err := d.enter("inspect"); err != nil {
		return container.InspectResponse{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if id != d.id {
		return container.InspectResponse{}, fmt.Errorf("no container %s", id)
	}
	host := d.host
	host.MemorySwap = 2 * host.Memory
	host.PortBindings = network.PortMap{}
	info := container.InspectResponse{
		ID:         d.id,
		Image:      d.image,
		HostConfig: &host,
		NetworkSettings: &container.NetworkSettings{
			Ports: network.PortMap{network.MustParsePort("5432/tcp"): nil},
		},
	}
	if d.edit != nil {
		d.edit(&info)
	}
	return info, nil
}

func (d *fakeDocker) imageID(_ context.Context, image string) (string, error) {
	if err := d.enter("image"); err != nil {
		return "", err
	}
	if image != fixtureImage {
		return "", fmt.Errorf("no image %s", image)
	}
	return d.localID, nil
}

func (d *fakeDocker) bridgeAddress(_ context.Context, name string) (string, error) {
	if err := d.enter("bridge"); err != nil {
		return "", err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.existing[name] {
		return "", fmt.Errorf("no container %s", name)
	}
	return d.address, nil
}

func (d *fakeDocker) list(_ context.Context, term, value string) ([]string, error) {
	key := "session"
	switch {
	case term == "name" && strings.HasSuffix(value, "$"):
		key = "gone"
	case term == "name":
		key = "prefix"
	case value != sessionLabel+"="+fixtureSession:
		return nil, fmt.Errorf("unexpected filter %s=%s", term, value)
	}
	if err := d.enter(key); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if names, ok := d.lists[key]; ok {
		return names, nil
	}
	var names []string
	for name := range d.existing {
		if key == "session" || regexp.MustCompile(value).MatchString("/"+name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

func (d *fakeDocker) remove(_ context.Context, name string) error {
	if err := d.enter("remove"); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.existing[name] {
		return errNoContainer
	}
	delete(d.existing, name)
	d.removed = append(d.removed, name)
	return nil
}

func (d *fakeDocker) session() string {
	return fixtureSession
}

func (d *fakeDocker) left() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Sorted(maps.Keys(d.existing))
}

type fakeStarted struct {
	d *fakeDocker
}

func (s fakeStarted) id() string {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	return s.d.id
}

func (s fakeStarted) address(context.Context) (string, error) {
	if err := s.d.enter("address"); err != nil {
		return "", err
	}
	return s.d.address, nil
}

func (s fakeStarted) logs(context.Context) ([]byte, error) {
	if err := s.d.enter("logs"); err != nil {
		return nil, err
	}
	return []byte(s.d.logText), nil
}

type answer struct {
	rows      [][]string
	err       error
	failFirst int
}

type fakeDatabase struct {
	mu         sync.Mutex
	release    chan struct{}
	answers    map[string]*answer
	hang       map[string]bool
	hangAll    bool
	statements []string
	passwords  []string
}

func newFakeDatabase() *fakeDatabase {
	db := &fakeDatabase{release: make(chan struct{}), answers: map[string]*answer{}, hang: map[string]bool{}}
	for key, value := range map[string]string{
		"ready": "1", "cgroup": "0::/\n", "cpu.max": "200000 100000\n", "memory.max": "2147483648\n",
		"memory.peak": "107757568\n", "memory.events": goodEvents, "data_directory": "/var/lib/postgresql/18/docker",
		"mountinfo": mountinfoText("good") + "\n", "max_connections": "1039", "real": "3",
	} {
		db.value(key, value)
	}
	db.answers[statements["sample"]] = &answer{rows: sampleRows}
	return db
}

func (db *fakeDatabase) value(key, value string) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.answers[statements[key]] = &answer{rows: [][]string{{value}}}
}

func (db *fakeDatabase) fail(key string, err error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.answers[statements[key]] = &answer{err: err}
}

func (db *fakeDatabase) hangOn(key string) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.hang[statements[key]] = true
}

func (db *fakeDatabase) hangEverything() {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.hangAll = true
}

func (db *fakeDatabase) asked() []string {
	db.mu.Lock()
	defer db.mu.Unlock()
	return slices.Clone(db.statements)
}

func (db *fakeDatabase) query(_ context.Context, address, password, statement string) ([][]string, error) {
	db.mu.Lock()
	db.statements = append(db.statements, statement)
	db.passwords = append(db.passwords, password)
	a := db.answers[statement]
	hang := db.hangAll || db.hang[statement]
	if a != nil && a.failFirst > 0 {
		a.failFirst--
		db.mu.Unlock()
		return nil, errors.New("connection refused")
	}
	db.mu.Unlock()
	if hang {
		<-db.release
		return nil, errors.New("released after the test")
	}
	if address != fixtureAddress {
		return nil, fmt.Errorf("no server at %s", address)
	}
	if a == nil {
		return nil, fmt.Errorf("unexpected query %s", statement)
	}
	return a.rows, a.err
}

type syncBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

type fixture struct {
	t                          *testing.T
	evidence, private, envFile string
	password, name, prefix     string
	server                     []string
	env                        map[string]string
	docker                     *fakeDocker
	db                         *fakeDatabase
	limits                     limits
	stdout, stderr             *syncBuffer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	f := &fixture{
		t:        t,
		evidence: filepath.Join(dir, "evidence"),
		private:  filepath.Join(dir, "private"),
		envFile:  filepath.Join(dir, "daemon-dispatch-skew.Ab12Cd34", "postgres.env"),
		password: hex.EncodeToString(secret),
		name:     fixtureName,
		prefix:   fixturePrefix,
		server:   []string{"postgres", "-c", "fsync=off", "-c", "max_connections=1039"},
		env:      map[string]string{reaperOff: "true", "DOCKER_HOST": fixtureDocker},
		docker:   newFakeDocker(),
		db:       newFakeDatabase(),
		limits:   defaultLimits,
		stdout:   &syncBuffer{},
		stderr:   &syncBuffer{},
	}
	for _, directory := range []string{f.evidence, f.private, filepath.Dir(f.envFile)} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.writeEnv("POSTGRES_PASSWORD=" + f.password + "\n")
	t.Cleanup(func() {
		close(f.docker.release)
		close(f.db.release)
	})
	t.Cleanup(f.holdsNoPassword)
	return f
}

func (f *fixture) writeEnv(content string) {
	f.t.Helper()
	if err := os.WriteFile(f.envFile, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chmod(f.envFile, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) run(args ...string) int {
	f.stdout.mu.Lock()
	f.stdout.text.Reset()
	f.stdout.mu.Unlock()
	w := world{getenv: func(key string) string { return f.env[key] }, docker: f.docker, database: f.db, limits: f.limits}
	return run(context.Background(), args, f.stdout, &messages{to: f.stderr}, w)
}

func (f *fixture) startArgs() []string {
	return append([]string{
		"start", "--image", fixtureImage, "--pin", fixturePin, "--name", f.name, "--prefix", f.prefix,
		"--env-file", f.envFile, "--evidence", f.evidence, "--private", f.private, "--",
	}, f.server...)
}

func (f *fixture) start() int {
	return f.run(f.startArgs()...)
}

func (f *fixture) remove() int {
	return f.run("remove", "--name", f.name, "--evidence", f.evidence, "--private", f.private)
}

func (f *fixture) mustStart() {
	f.t.Helper()
	if code := f.start(); code != 0 {
		f.t.Fatalf("the start exited %d, want 0:\n%s", code, f.stderr)
	}
}

func (f *fixture) read(dir, name string) string {
	content, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(content)
}

func (f *fixture) exists(dir, name string) bool {
	_, err := os.Lstat(filepath.Join(dir, name))
	return err == nil
}

func (f *fixture) lines(name, key string) []string {
	var found []string
	for _, line := range strings.Split(f.read(f.evidence, name), "\n") {
		if strings.HasPrefix(line, key+"=") {
			found = append(found, strings.TrimPrefix(line, key+"="))
		}
	}
	return found
}

func (f *fixture) refused(code int, reason string) {
	f.t.Helper()
	if code != 2 {
		f.t.Errorf("exited %d, want 2:\n%s", code, f.stderr)
	}
	if !strings.Contains(f.stderr.String(), reason) {
		f.t.Errorf("standard error does not name the refusal %q:\n%s", reason, f.stderr)
	}
	if calls := f.docker.called(); len(calls) != 0 {
		f.t.Errorf("asked Docker %v before the refusal, want nothing", calls)
	}
	if f.stdout.String() != "" {
		f.t.Errorf("printed %q on standard output, want nothing", f.stdout)
	}
}

func (f *fixture) failedStart(code int, reason string) {
	f.t.Helper()
	if code != 1 {
		f.t.Errorf("the start exited %d, want 1:\n%s", code, f.stderr)
	}
	if !slices.Contains(strings.Split(f.read(f.evidence, "postgres-limits.txt"), "\n"), "verification failed: "+reason) {
		f.t.Errorf("postgres-limits.txt does not record the failure %q:\n%s", reason, f.read(f.evidence, "postgres-limits.txt"))
	}
	if !strings.Contains(f.stderr.String(), "skew-postgres: "+reason+"\n") {
		f.t.Errorf("standard error does not name the failure %q:\n%s", reason, f.stderr)
	}
	if f.exists(f.private, "container") {
		f.t.Errorf("recorded the container as verified after a failed start")
	}
	if f.stdout.String() != "" {
		f.t.Errorf("printed %q on standard output after a failed start", f.stdout)
	}
	if left := f.docker.left(); len(left) != 0 {
		f.t.Errorf("left the containers %v after a failed start", left)
	}
}

func (f *fixture) holdsNoPassword() {
	f.t.Helper()
	for what, text := range map[string]string{"standard output": f.stdout.String(), "standard error": f.stderr.String()} {
		if strings.Contains(text, f.password) {
			f.t.Errorf("%s holds the database password:\n%s", what, text)
		}
	}
	err := filepath.WalkDir(f.evidence, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if content, err := os.ReadFile(path); err == nil && strings.Contains(string(content), f.password) {
			f.t.Errorf("the evidence file %s holds the database password", path)
		}
		return nil
	})
	if err != nil {
		f.t.Errorf("walk the evidence: %v", err)
	}
	for _, statement := range f.db.asked() {
		if strings.Contains(statement, f.password) {
			f.t.Errorf("the query %q holds the database password", statement)
		}
	}
	f.docker.mu.Lock()
	defer f.docker.mu.Unlock()
	for _, r := range f.docker.requests {
		if strings.Contains(strings.Join(append([]string{r.image, r.name}, r.cmd...), " "), f.password) {
			f.t.Errorf("the request %+v holds the database password outside its environment", r)
		}
	}
}

func mountinfoText(layout string) string {
	root := "492 400 0:50 / / rw,relatime - overlay overlay rw,lowerdir=x"
	dev := "495 492 0:51 / /dev rw,nosuid - tmpfs tmpfs rw,size=65536k"
	shm := "500 495 0:112 / /dev/shm rw,nosuid,nodev,noexec,relatime - tmpfs shm rw,size=1048576k"
	data := "504 492 0:113 / /var/lib/postgresql rw,nosuid,nodev,noexec,relatime - tmpfs tmpfs rw"
	selfRoot := "492 492 0:50 / / rw,relatime - overlay overlay rw,lowerdir=x"
	secondRoot := "493 493 0:52 / / rw - overlay overlay rw"
	varLib := "506 492 8:1 / /var/lib rw,relatime - ext4 /dev/vda1 rw"
	shm512 := "509 500 0:114 / /dev/shm rw - tmpfs shm rw,size=524288k"
	lines := map[string][]string{
		"good":                           {root, dev, shm, data},
		"root-self-parent":               {selfRoot, dev, shm, data},
		"dash-source":                    {root, dev, "500 495 0:112 / /dev/shm rw - tmpfs - rw,size=1048576k", data},
		"stacked-tmpfs-over-ext4-ok":     {root, dev, shm, "504 492 8:1 / /var/lib/postgresql rw - ext4 /dev/vda1 rw", "505 504 0:113 / /var/lib/postgresql rw - tmpfs tmpfs rw"},
		"tmpfs-on-the-ancestor-mount-ok": {root, dev, shm, "506 492 8:1 / /var/lib rw - ext4 /dev/vda1 rw", "508 506 0:113 / /var/lib/postgresql rw - tmpfs tmpfs rw"},
		"ancestor-ext4-over-var-lib":     {root, dev, shm, data, varLib},
		"root-self-parent-ancestor-ext4": {selfRoot, dev, shm, data, varLib},
		"data-not-tmpfs":                 {root, dev, shm, "504 492 8:1 / /var/lib/postgresql rw - ext4 /dev/vda1 rw"},
		"deeper-volume":                  {root, dev, shm, data, "510 504 8:1 /v /var/lib/postgresql/18 rw - ext4 /dev/vda1 rw"},
		"deeper-tmpfs":                   {root, dev, shm, data, "510 504 0:120 / /var/lib/postgresql/18 rw - tmpfs tmpfs rw"},
		"no-root":                        {dev, shm, data},
		"two-roots":                      {root, secondRoot, dev, shm, data},
		"two-roots-second-complete": {root, secondRoot, "495 493 0:51 / /dev rw,nosuid - tmpfs tmpfs rw,size=65536k",
			"500 495 0:112 / /dev/shm rw - tmpfs shm rw,size=1048576k", "504 493 0:113 / /var/lib/postgresql rw - tmpfs tmpfs rw"},
		"orphan-data-parent":          {root, dev, shm, "504 777 0:113 / /var/lib/postgresql rw - tmpfs tmpfs rw"},
		"sibling-mounts-ambiguous":    {root, dev, shm, data, "511 492 0:115 / /var/lib/postgresql rw - tmpfs tmpfs rw"},
		"similar-prefix":              {root, dev, shm, "508 492 0:115 / /var/lib/postgres rw - tmpfs tmpfs rw"},
		"stacked-ext4-over-data":      {root, dev, shm, data, "505 504 8:1 / /var/lib/postgresql rw - ext4 /dev/vda1 rw"},
		"ancestor-over-dev-hides-shm": {root, dev, shm, data, "507 492 0:60 / /dev rw - tmpfs tmpfs rw"},
		"stacked-shm-512m":            {root, dev, shm, data, shm512},
		"root-self-parent-shm-512m":   {selfRoot, dev, shm, data, shm512},
		"shm-512m":                    {root, dev, "500 495 0:112 / /dev/shm rw - tmpfs shm rw,size=524288k", data},
		"grade-pod":                   gradePod,
	}[layout]
	if lines == nil {
		panic("no mountinfo layout " + layout)
	}
	return strings.Join(lines, "\n")
}

var gradePod = []string{
	"3931 3405 0:441 / / rw,relatime - overlay overlay rw,lowerdir=/l/1:/l/2,upperdir=/u,workdir=/w",
	"3934 3931 0:503 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw",
	"3940 3931 0:504 / /dev rw,nosuid - tmpfs tmpfs rw,size=65536k,mode=755,uid=2067333120,gid=2067333120,inode64",
	"3941 3940 0:505 / /dev/pts rw,nosuid,noexec,relatime - devpts devpts rw,gid=2067333125,mode=620,ptmxmode=666",
	"3942 3931 0:507 / /sys ro,nosuid,nodev,noexec,relatime - sysfs sysfs ro",
	"3943 3942 0:28 / /sys/fs/cgroup ro,nosuid,nodev,noexec,relatime - cgroup2 cgroup rw",
	"3958 3940 0:501 / /dev/mqueue rw,nosuid,nodev,noexec,relatime - mqueue mqueue rw",
	"3959 3940 0:509 / /dev/shm rw,nosuid,nodev,noexec,relatime - tmpfs shm rw,size=1048576k,uid=2067333120,gid=2067333120,inode64",
	"3960 3931 9:0 /containers/ID/resolv.conf /etc/resolv.conf rw,relatime,idmapped - ext4 /dev/md0 rw,discard,stripe=1024",
	"3961 3931 9:0 /containers/ID/hostname /etc/hostname rw,relatime,idmapped - ext4 /dev/md0 rw,discard,stripe=1024",
	"3962 3931 9:0 /containers/ID/hosts /etc/hosts rw,relatime,idmapped - ext4 /dev/md0 rw,discard,stripe=1024",
	"3963 3931 0:510 / /var/lib/postgresql rw,nosuid,nodev,noexec,relatime - tmpfs tmpfs rw,uid=2067333120,gid=2067333120,inode64",
	"3964 3940 0:5 /null /dev/null rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64",
	"3965 3940 0:5 /random /dev/random rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64",
	"3966 3940 0:5 /full /dev/full rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64",
	"3967 3940 0:5 /tty /dev/tty rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64",
	"3968 3940 0:5 /zero /dev/zero rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64",
	"3969 3940 0:5 /urandom /dev/urandom rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64",
	"3406 3934 0:503 /bus /proc/bus ro,nosuid,nodev,noexec,relatime - proc proc rw",
	"3407 3934 0:503 /fs /proc/fs ro,nosuid,nodev,noexec,relatime - proc proc rw",
	"3408 3934 0:503 /irq /proc/irq ro,nosuid,nodev,noexec,relatime - proc proc rw",
	"3410 3934 0:503 /sys /proc/sys ro,nosuid,nodev,noexec,relatime - proc proc rw",
	"3411 3934 0:503 /sysrq-trigger /proc/sysrq-trigger ro,nosuid,nodev,noexec,relatime - proc proc rw",
	"3418 3934 0:511 / /proc/acpi ro,relatime - tmpfs tmpfs ro,uid=2067333120,gid=2067333120,inode64",
	"3913 3934 0:5 /null /proc/interrupts rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64",
	"3914 3934 0:5 /null /proc/kcore rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64",
	"3915 3934 0:5 /null /proc/keys rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64",
	"3916 3934 0:5 /null /proc/latency_stats rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64",
	"3917 3934 0:5 /null /proc/timer_list rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64",
	"3918 3934 0:512 / /proc/scsi ro,relatime - tmpfs tmpfs ro,uid=2067333120,gid=2067333120,inode64",
	"3919 3942 0:513 / /sys/firmware ro,relatime - tmpfs tmpfs ro,uid=2067333120,gid=2067333120,inode64",
}
