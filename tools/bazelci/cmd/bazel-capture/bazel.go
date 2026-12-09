package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// The targets most shapes run: two tests of capture-ws that pass (one writes test.xml and an
// undeclared report), the test of the module capture-ext, and a genrule.
var passTargets = []string{"//:pass_test", "//:reports_test", "@ext//:ext_test", "//:gen"}

func newBazel(opts *options, _, stderr io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "bazel",
		Short: "Capture a build-event stream and a compact execution log for each shape, bazel-remote's bucket objects and a deps query",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.resolve(); err != nil {
				return err
			}
			return opts.captureBazel(cmd.Context(), stderr)
		},
	}
}

// bazelCommand is a bazel command in capture-ws (bazelCommandIn).
func (o *options) bazelCommand(args ...string) command {
	return o.bazelCommandIn(filepath.Join(o.testdata, "capture-ws"), args...)
}

// bazelCommandIn is a bazel command of --bazel-version in the workspace dir with the startup
// flags of the pod (tools/bazelci/testdata/README.md), in an environment of PATH, HOME, USER and
// TMPDIR alone (and Go's own variables for go run), so the build events' --client_env holds no
// other variable of the machine.
func (o *options) bazelCommandIn(dir string, args ...string) command {
	keep := []string{"PATH", "HOME", "USER", "TMPDIR"}
	argv := []string{o.bazel}
	if o.bazel == "" {
		argv = []string{"go", "run", "github.com/bazelbuild/bazelisk@" + bazeliskVersion}
		keep = append(keep, "GOPATH", "GOMODCACHE", "GOCACHE", "GOPROXY", "GOFLAGS", "GOTOOLCHAIN")
	}
	argv = append(argv, "--output_user_root="+o.outputUserRoot, "--host_jvm_args=-Xmx1536m")
	argv = append(argv, args...)
	return command{
		dir:  dir,
		keep: keep,
		env:  []string{"USE_BAZEL_VERSION=" + o.bazelVersion, "BAZELISK_HOME=" + o.bazeliskHome},
		args: argv,
	}
}

// otherVersionShapes are the shapes another Bazel version than the tree's (--bazel-version) runs.
var otherVersionShapes = map[string]bool{"cold": true, "disk-hit": true, "audit": true, "expanded": true}

// invocationFlags are the flags of every captured invocation: the pod's resources, the report
// carriage of today's CI (--nozip_undeclared_test_outputs), file:// references in the build
// events, and the two native files written into dir.
func invocationFlags(dir string) []string {
	return []string{
		"--lockfile_mode=off",
		"--symlink_prefix=/",
		"--jobs=1",
		"--local_test_jobs=1",
		"--local_resources=cpu=2",
		"--local_resources=memory=2048",
		"--nozip_undeclared_test_outputs",
		"--nobuild_event_json_file_path_conversion",
		"--build_event_json_file=" + filepath.Join(dir, "bep.json"),
		"--execution_log_compact_file=" + filepath.Join(dir, "execution-log.binpb.zst"),
	}
}

// cacheFlags are a CI job's cache settings: a job-local disk cache, the job's bazel-remote, no
// upload of local results, and only the test reports downloaded.
func cacheFlags(diskCache, remote string) []string {
	return []string{
		"--disk_cache=" + diskCache,
		"--remote_cache=" + remote,
		"--remote_upload_local_results=false",
		"--remote_download_minimal",
		"--remote_download_regex=.*testlogs/.*",
	}
}

func testCommand(o *options, dir string, flags []string, targets ...string) command {
	args := append([]string{"test"}, invocationFlags(dir)...)
	args = append(args, flags...)
	args = append(args, targets...)
	return o.bazelCommand(args...)
}

func (o *options) captureBazel(ctx context.Context, stderr io.Writer) (err error) {
	out := filepath.Join(o.testdata, "bazel")
	if o.bazelVersion != defaultBazelVersion {
		out = filepath.Join(o.testdata, "bazel-"+o.bazelVersion)
	}
	scratch := filepath.Join(o.scratch, "bazel-"+o.bazelVersion)
	if err := freshDir(out); err != nil {
		return err
	}
	if err := freshDir(scratch); err != nil {
		return err
	}
	session := &recorder{stderr: stderr}
	defer func() {
		if serr := session.expect(context.WithoutCancel(ctx), o.bazelCommand("shutdown"), 0); err == nil {
			err = serr
		}
		if werr := session.write(out, "Every command of `bazel-capture bazel`, in the order it ran them."); err == nil {
			err = werr
		}
	}()
	br, err := o.startBazelRemote(ctx, session, filepath.Join(scratch, "bazel-remote"), "--storage_mode=uncompressed")
	if err != nil {
		return err
	}
	defer br.stop()

	diskCold := filepath.Join(scratch, "disk-cache")
	markers := filepath.Join(scratch, "markers")
	// shape runs one captured shape: its setup, its bazel test and its checks, then writes its
	// command.txt; every command also goes in the session's record. Another Bazel version than
	// the tree's runs the shapes of otherVersionShapes alone.
	shape := func(name, header string, body func(r *recorder, dir string) error) error {
		if o.bazelVersion != defaultBazelVersion && !otherVersionShapes[name] {
			return nil
		}
		dir := filepath.Join(out, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		r := &recorder{stderr: stderr}
		r.note("shape %s with Bazel %s", name, o.bazelVersion)
		berr := body(r, dir)
		session.lines = append(session.lines, r.lines...)
		if berr != nil {
			return fmt.Errorf("shape %s: %w", name, berr)
		}
		return r.write(dir, header)
	}

	steps := []func() error{
		func() error {
			return shape("cold", "A cold run with a CI job's cache flags, the bazel-remote empty and the disk cache new; disk-cache/ is the disk cache it left.", func(r *recorder, dir string) error {
				if err := freshDir(diskCold); err != nil {
					return err
				}
				if err := r.expect(ctx, o.bazelCommand("clean"), 0); err != nil {
					return err
				}
				if err := r.expect(ctx, testCommand(o, dir, cacheFlags(diskCold, br.grpcURL), passTargets...), 0); err != nil {
					return err
				}
				if err := requireResults(dir, func(t bep.TestResult) error { return strategyIsNot(t, "cache hit") }); err != nil {
					return err
				}
				if err := copyTree(diskCold, filepath.Join(dir, "disk-cache")); err != nil {
					return err
				}
				r.note("copy %s to disk-cache/", diskCold)
				if err := listTree(filepath.Join(dir, "disk-cache"), filepath.Join(dir, "disk-cache.txt")); err != nil {
					return err
				}
				return keepTestlogs(r, dir)
			})
		},
		func() error {
			return shape("disk-hit", "The cold run's targets again after bazel clean, served by the cold run's disk cache.", func(r *recorder, dir string) error {
				if err := r.expect(ctx, o.bazelCommand("clean"), 0); err != nil {
					return err
				}
				if err := r.expect(ctx, testCommand(o, dir, cacheFlags(diskCold, br.grpcURL), passTargets...), 0); err != nil {
					return err
				}
				return requireResults(dir, func(t bep.TestResult) error { return strategyIs(t, "disk cache hit", true) })
			})
		},
		func() error {
			return shape("remote-hit", "The cold run's targets after bazel clean, with a new disk cache, served by bazel-remote, which holds the cold run's disk cache.", func(r *recorder, dir string) error {
				if err := br.seed(ctx, r, diskCold); err != nil {
					return err
				}
				diskRemote := filepath.Join(scratch, "disk-cache-remote-hit")
				if err := freshDir(diskRemote); err != nil {
					return err
				}
				if err := r.expect(ctx, o.bazelCommand("clean"), 0); err != nil {
					return err
				}
				if err := r.expect(ctx, testCommand(o, dir, cacheFlags(diskRemote, br.grpcURL), passTargets...), 0); err != nil {
					return err
				}
				return requireResults(dir, func(t bep.TestResult) error { return strategyIs(t, "remote cache hit", true) })
			})
		},
		func() error {
			return shape("failure", "A test that fails.", func(r *recorder, dir string) error {
				return r.expect(ctx, testCommand(o, dir, cacheFlags(diskCold, br.grpcURL), "//:fail_test"), 3)
			})
		},
		func() error {
			return shape("timeout", "A test that sleeps past --test_timeout=3.", func(r *recorder, dir string) error {
				return r.expect(ctx, testCommand(o, dir, append(cacheFlags(diskCold, br.grpcURL), "--test_timeout=3"), "//:timeout_test"), 3)
			})
		},
		func() error {
			return shape("sharded", "A test with shard_count = 2.", func(r *recorder, dir string) error {
				return r.expect(ctx, testCommand(o, dir, cacheFlags(diskCold, br.grpcURL), "//:sharded_test"), 0)
			})
		},
		func() error {
			return shape("flaky", "A test that fails on its first try and passes on its second under --flaky_test_attempts=2.", func(r *recorder, dir string) error {
				if err := freshDir(markers); err != nil {
					return err
				}
				r.note("empty %s", markers)
				flags := append(cacheFlags(diskCold, br.grpcURL), "--flaky_test_attempts=2", "--test_env=CAPTURE_MARKER_DIR="+markers, "--sandbox_writable_path="+markers)
				if err := r.expect(ctx, testCommand(o, dir, flags, "//:flaky_test"), 0); err != nil {
					return err
				}
				return keepTestlogs(r, dir)
			})
		},
		func() error {
			return shape("audit", "The daily audit mode on the cold run's targets after bazel clean: no cached test result and no remote cache read.", func(r *recorder, dir string) error {
				if err := r.expect(ctx, o.bazelCommand("clean"), 0); err != nil {
					return err
				}
				flags := append(cacheFlags(diskCold, br.grpcURL), "--nocache_test_results", "--noremote_accept_cached")
				if err := r.expect(ctx, testCommand(o, dir, flags, passTargets...), 0); err != nil {
					return err
				}
				return requireResults(dir, func(t bep.TestResult) error { return strategyIsNot(t, "cache hit") })
			})
		},
		func() error {
			return shape("action-cache-hit", "The cold run's targets after the audit run and bazel shutdown: Bazel's persistent action cache serves each test (cachedLocally).", func(r *recorder, dir string) error {
				if err := r.expect(ctx, o.bazelCommand("shutdown"), 0); err != nil {
					return err
				}
				if err := r.expect(ctx, testCommand(o, dir, cacheFlags(diskCold, br.grpcURL), passTargets...), 0); err != nil {
					return err
				}
				return requireResults(dir, func(t bep.TestResult) error {
					if !t.CachedLocally {
						return fmt.Errorf("%s: cachedLocally is false", t.ID.Label)
					}
					return nil
				})
			})
		},
		func() error {
			return shape("expanded", "Bazel's own expansion of the same spawns: after bazel clean and with no cache, one run writes the compact log, and a second run, after bazel clean again, writes Bazel's expanded JSON log (execution-log.json; Bazel takes one log format per invocation). The test spawns run the same inputs both times.", func(r *recorder, dir string) error {
				targets := []string{"//:pass_test", "//:reports_test", "@ext//:ext_test", "//:sharded_test", "//:gen"}
				if err := r.expect(ctx, o.bazelCommand("clean"), 0); err != nil {
					return err
				}
				if err := r.expect(ctx, testCommand(o, dir, nil, targets...), 0); err != nil {
					return err
				}
				if err := r.expect(ctx, o.bazelCommand("clean"), 0); err != nil {
					return err
				}
				flags := invocationFlags(dir)
				for i, f := range flags {
					switch {
					case strings.HasPrefix(f, "--build_event_json_file="):
						// The second run's build events are no fixture.
						flags[i] = "--build_event_json_file=" + filepath.Join(scratch, "expanded-json-run.bep.json")
					case strings.HasPrefix(f, "--execution_log_compact_file="):
						flags[i] = "--execution_log_json_file=" + filepath.Join(dir, "execution-log.json")
					}
				}
				args := append(append([]string{"test"}, flags...), targets...)
				return r.expect(ctx, o.bazelCommand(args...), 0)
			})
		},
		func() error {
			return shape("cut", "The cold run's compact execution log cut inside its last spawn entry: what a writer that stopped mid-entry leaves.", func(r *recorder, dir string) error {
				return cutLog(r, filepath.Join(out, "cold", "execution-log.binpb.zst"), filepath.Join(dir, "execution-log.binpb.zst"))
			})
		},
		func() error {
			if o.bazelVersion != defaultBazelVersion {
				return nil
			}
			return o.captureVariants(ctx, session, stderr, out, scratch)
		},
		func() error {
			if o.bazelVersion != defaultBazelVersion {
				return nil
			}
			dir := filepath.Join(out, "query")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			r := &recorder{stderr: stderr}
			c := o.bazelCommand("query", "--lockfile_mode=off", "deps(//...)", "--output=streamed_jsonproto")
			c.stdout = filepath.Join(dir, "deps.streamed_jsonproto")
			err := r.expect(ctx, c, 0)
			session.lines = append(session.lines, r.lines...)
			if err != nil {
				return err
			}
			return r.write(dir, "bazel query 'deps(//...)' --output=streamed_jsonproto over capture-ws.")
		},
		func() error {
			br.stop()
			if o.bazelVersion != defaultBazelVersion {
				return nil
			}
			return o.captureBucket(ctx, session, stderr, scratch)
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

// captureBucket runs a bazel-remote whose backend is the recording stand-in, uploads one build's
// results through it, and writes each object the stand-in received.
func (o *options) captureBucket(ctx context.Context, session *recorder, stderr io.Writer, scratch string) error {
	dir := filepath.Join(o.testdata, "bazel-remote-bucket")
	if err := freshDir(dir); err != nil {
		return err
	}
	r := &recorder{stderr: stderr}
	defer func() { session.lines = append(session.lines, r.lines...) }()
	backend, err := startRecordingBackend()
	if err != nil {
		return err
	}
	defer backend.stop()
	r.note("the recording stand-in of bazel-remote's HTTP proxy backend listens at %s (bazel-capture's own Go server)", backend.url())
	br, err := o.startBazelRemote(ctx, r, filepath.Join(scratch, "bazel-remote-proxy"), "--storage_mode=uncompressed", "--http_proxy.url="+backend.url())
	if err != nil {
		return err
	}
	defer br.stop()
	if err := r.expect(ctx, o.bazelCommand("clean"), 0); err != nil {
		return err
	}
	run := filepath.Join(scratch, "bucket-run")
	if err := freshDir(run); err != nil {
		return err
	}
	flags := []string{"--remote_cache=" + br.grpcURL, "--remote_upload_local_results=true"}
	if err := r.expect(ctx, testCommand(o, run, flags, "//:pass_test", "//:gen"), 0); err != nil {
		return err
	}
	if err := backend.quiet(ctx, 5*time.Second); err != nil {
		return err
	}
	r.note("wait until the stand-in has had no PUT for 5 s, then stop bazel-remote")
	br.stop()
	if err := backend.write(dir); err != nil {
		return err
	}
	return r.write(dir, "The objects bazel-remote --storage_mode=uncompressed PUT to its HTTP proxy backend for one build's results: objects/<name> holds each object's bytes, objects.json its name, length and SHA-256, requests.txt every request in order.")
}

func strategyIs(t bep.TestResult, strategy string, cachedRemotely bool) error {
	info := t.ExecutionInfo
	if info.Strategy != strategy || info.CachedRemotely != cachedRemotely {
		return fmt.Errorf("%s: strategy %q cachedRemotely %v, and the shape needs %q and %v", t.ID.Label, info.Strategy, info.CachedRemotely, strategy, cachedRemotely)
	}
	return nil
}

func strategyIsNot(t bep.TestResult, part string) error {
	if strings.Contains(t.ExecutionInfo.Strategy, part) || t.CachedLocally {
		return fmt.Errorf("%s: strategy %q cachedLocally %v, and the shape needs an executed test", t.ID.Label, t.ExecutionInfo.Strategy, t.CachedLocally)
	}
	return nil
}

// checkResults fails unless results holds a TestResult and each passes check.
func checkResults(results []bep.TestResult, check func(bep.TestResult) error) error {
	if len(results) == 0 {
		return errors.New("bep.json has no TestResult")
	}
	for _, t := range results {
		if err := check(t); err != nil {
			return err
		}
	}
	return nil
}

// requireResults fails unless dir/bep.json has a TestResult and each passes check.
func requireResults(dir string, check func(bep.TestResult) error) error {
	s, err := bep.ReadFile(filepath.Join(dir, "bep.json"))
	if err != nil {
		return err
	}
	return checkResults(s.TestResults, check)
}

// shardOrRun is a testlogs subdirectory of one shard or one run of a test.
var shardOrRun = regexp.MustCompile(`^(shard|run)_[0-9]+_of_[0-9]+$`)

// keepTestlogs copies the testlogs directory of each test that dir/bep.json reports into
// dir/testlogs/, at its path under Bazel's testlogs directory, symlinks kept as symlinks: the
// directory of each file:// test.log, less a test_attempts, shard or run directory.
func keepTestlogs(r *recorder, dir string) error {
	s, err := bep.ReadFile(filepath.Join(dir, "bep.json"))
	if err != nil {
		return err
	}
	kept := map[string]bool{}
	for _, t := range s.TestResults {
		found := false
		for _, o := range t.Outputs {
			path, ok := strings.CutPrefix(o.URI, "file://")
			if !ok || o.Name != "test.log" {
				continue
			}
			root, rel, ok := strings.Cut(path, "/testlogs/")
			if !ok {
				continue
			}
			found = true
			test := filepath.Dir(rel)
			for filepath.Base(test) == "test_attempts" || shardOrRun.MatchString(filepath.Base(test)) {
				test = filepath.Dir(test)
			}
			if kept[test] {
				break
			}
			src := filepath.Join(root+"/testlogs", test)
			if err := copyTree(src, filepath.Join(dir, "testlogs", test)); err != nil {
				return err
			}
			r.note("copy %s to testlogs/%s (symlinks kept)", src, test)
			kept[test] = true
			break
		}
		if !found {
			return fmt.Errorf("bep.json names no file:// test.log under a testlogs directory for %s", t.ID.Label)
		}
	}
	return nil
}

// listTree writes one line per file of root: its path, its length and its SHA-256.
func listTree(root, list string) error {
	var b strings.Builder
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		sum, n, err := bep.FileDigest(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		fmt.Fprintf(&b, "%s %d %s\n", filepath.ToSlash(rel), n, sum)
		return nil
	})
	if err != nil {
		return err
	}
	return os.WriteFile(list, []byte(b.String()), 0o644)
}

// cutLog writes the log at src cut inside its last spawn entry (ExecLogEntry field 7, Bazel
// 8.9.0's spawn.proto): every whole entry before that one, then the first half of its bytes,
// compressed again as one zstd stream.
func cutLog(r *recorder, src, dst string) error {
	compressed, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		return err
	}
	defer dec.Close()
	data, err := dec.DecodeAll(compressed, nil)
	if err != nil {
		return err
	}
	lastStart, lastEnd := -1, -1
	for off := 0; off < len(data); {
		size, n := protowire.ConsumeVarint(data[off:])
		if n < 0 || off+n+int(size) > len(data) {
			return fmt.Errorf("%s: entry at %d is not whole", src, off)
		}
		entry := data[off+n : off+n+int(size)]
		for len(entry) > 0 {
			num, typ, tn := protowire.ConsumeTag(entry)
			if tn < 0 {
				return fmt.Errorf("%s: entry at %d: %v", src, off, protowire.ParseError(tn))
			}
			vn := protowire.ConsumeFieldValue(num, typ, entry[tn:])
			if vn < 0 {
				return fmt.Errorf("%s: entry at %d: %v", src, off, protowire.ParseError(vn))
			}
			if num == 7 {
				lastStart, lastEnd = off, off+n+int(size)
			}
			entry = entry[tn+vn:]
		}
		off += n + int(size)
	}
	if lastStart < 0 {
		return fmt.Errorf("%s has no spawn entry", src)
	}
	cut := lastStart + (lastEnd-lastStart)/2
	var buf bytes.Buffer
	enc, err := zstd.NewWriter(&buf)
	if err != nil {
		return err
	}
	if _, err := enc.Write(data[:cut]); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	r.note("decompress %s (%d bytes), keep its first %d bytes: every entry before the last spawn entry (bytes %d to %d) and the first half of that entry; compress them again with github.com/klauspost/compress/zstd's default writer into execution-log.binpb.zst", src, len(data), cut, lastStart, lastEnd)
	return os.WriteFile(dst, buf.Bytes(), 0o644)
}

// newRepairOne adds only the bounded identity/audit controls; it does not regenerate older
// captures or start a remote service. The repaired driver is a real executable outside outputs.
// The raw capture stays under <scratch>/repair-one/raw; testdata takes its public derivation
// (derive.go).
func newRepairOne(o *options, stderr io.Writer) *cobra.Command {
	var driver string
	cmd := &cobra.Command{
		Use:   "repair-one",
		Short: "Capture two configured sharded tests and warm local/disk audit controls",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if driver == "" || o.bazel == "" {
				return usageError{errors.New("--shards-driver and --bazel are required")}
			}
			if err := o.resolve(); err != nil {
				return err
			}
			return o.captureRepairOne(cmd.Context(), stderr, driver)
		},
	}
	cmd.Flags().StringVar(&driver, "shards-driver", "", "the repaired bazel-shards executable, staged outside Bazel outputs")
	return cmd
}

func (o *options) captureRepairOne(ctx context.Context, stderr io.Writer, driver string) error {
	public := filepath.Join(o.testdata, "bazel", "repair-one")
	if _, err := os.Stat(public); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s must not exist: captures never replace earlier evidence", public)
	}
	work := filepath.Join(o.scratch, "repair-one")
	if err := os.Mkdir(work, 0o755); err != nil {
		return err
	}
	out := filepath.Join(work, "raw")
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	ws := filepath.Join(work, "capture-ws")
	for _, name := range []string{"capture-ws", "capture-ext"} {
		if err := copyTree(filepath.Join(o.testdata, name), filepath.Join(work, name)); err != nil {
			return err
		}
	}
	r := &recorder{stderr: stderr}
	r.note("copy capture-ws and capture-ext to %s; all following events and logs are real Bazel output", work)
	bazel := func(args ...string) command {
		c := o.bazelCommandIn(ws, args...)
		for i, arg := range c.args {
			if arg == "--host_jvm_args=-Xmx1536m" {
				c.args[i] = "--host_jvm_args=-Xmx768m"
			}
		}
		c.args = append(c.args[:1], append([]string{"--batch"}, c.args[1:]...)...)
		return c
	}
	// Read the production audit options, without importing the repository's run_under target.
	rc, err := os.ReadFile(filepath.Join(o.testdata, "..", "..", "..", ".bazelrc"))
	if err != nil {
		return err
	}
	var auditRC strings.Builder
	auditRC.WriteString("build:ci --verbose_failures\n")
	for _, line := range strings.Split(string(rc), "\n") {
		if strings.HasPrefix(line, "build:audit ") || strings.HasPrefix(line, "test:audit ") {
			auditRC.WriteString(line + "\n")
		}
	}
	if err := os.WriteFile(filepath.Join(ws, ".bazelrc"), []byte(auditRC.String()), 0o644); err != nil {
		return err
	}
	switchPath := filepath.Join(work, "undeclared-switch")
	build, err := os.ReadFile(filepath.Join(ws, "BUILD.bazel"))
	if err != nil {
		return err
	}
	build = append(build, []byte(fmt.Sprintf(`
genrule(
    name = "switch_gen",
    outs = ["switch.txt"],
    cmd = "cat %s > $@",
    tags = ["no-sandbox"],
)
sh_test(
    name = "switch_test",
    srcs = ["switch_test.sh"],
    data = [":switch_gen"],
)
`, switchPath))...)
	if err := os.WriteFile(filepath.Join(ws, "BUILD.bazel"), build, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(ws, "switch_test.sh"), []byte("#!/usr/bin/env bash\nset -eu\ncat \"$TEST_SRCDIR/_main/switch.txt\"\ntest \"$(cat \"$TEST_SRCDIR/_main/switch.txt\")\" = a\n"), 0o755); err != nil {
		return err
	}
	sharded := filepath.Join(ws, "sharded_test.sh")
	data, err := os.ReadFile(sharded)
	if err != nil {
		return err
	}
	data = append(data, []byte("\nif [ \"${CAPTURE_CONFIG:-}\" = opt ]; then exit 1; fi\n")...)
	if err := os.WriteFile(sharded, data, 0o755); err != nil {
		return err
	}
	r.note("append switch_gen (cat %s > switch.txt), switch_test (requires a), and sharded_test's CAPTURE_CONFIG=opt failure control", switchPath)
	flagsFor := func(dir string) []string {
		return append(invocationFlags(dir), "--local_resources=cpu=1", "--local_resources=memory=1536", "--spawn_strategy=local")
	}
	capture := func(name string, flags []string, targets []string, expected int) error {
		dir := filepath.Join(out, name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			return err
		}
		args := append([]string{"test"}, flagsFor(dir)...)
		args = append(args, flags...)
		args = append(args, targets...)
		if err := r.expect(ctx, bazel(args...), expected); err != nil {
			return err
		}
		_, err := bep.Bundle(bep.BundleInput{
			BEP: filepath.Join(dir, "bep.json"), ExecLog: filepath.Join(dir, "execution-log.binpb.zst"),
			Results: filepath.Join(dir, "results"), Cache: filepath.Join(dir, "cache"),
			Origin: bep.Origin{Repository: "example/legion", HeadSHA: strings.Repeat("a", 40), Event: "workflow_dispatch",
				RunID: 1, Attempt: 1, Job: "capture-repair-one", Invocation: name, Architecture: "x64", Command: "test"},
		})
		if err != nil {
			return err
		}
		return r.write(dir, "Real bounded Bazel capture; setup and commands are recorded in order.")
	}
	for _, mode := range []string{"fastbuild", "opt"} {
		if err := r.expect(ctx, bazel("clean"), 0); err != nil {
			return err
		}
		expected := 0
		if mode == "opt" {
			expected = 3
		}
		if err := capture("configuration-"+mode, []string{"-c", mode, "--runs_per_test=2", "--nocache_test_results", "--test_env=CAPTURE_CONFIG=" + mode}, []string{"//:sharded_test"}, expected); err != nil {
			return err
		}
	}
	disk := filepath.Join(work, "warm-disk")
	if err := os.WriteFile(switchPath, []byte("a\n"), 0o644); err != nil {
		return err
	}
	r.note("write a to the undeclared switch %s", switchPath)
	if err := r.expect(ctx, bazel("clean"), 0); err != nil {
		return err
	}
	if err := capture("audit-warm", []string{"--disk_cache=" + disk}, []string{"//:switch_gen", "//:switch_test"}, 0); err != nil {
		return err
	}
	if err := os.WriteFile(switchPath, []byte("b\n"), 0o644); err != nil {
		return err
	}
	r.note("change only the undeclared switch to b; a pass below is a false cached build")
	oldFlags := []string{"--config=audit", "--disk_cache=" + disk, "--noremote_accept_cached", "--nocache_test_results"}
	if err := capture("audit-old-local", oldFlags, []string{"//:switch_gen", "//:switch_test"}, 0); err != nil {
		return err
	}
	if err := r.expect(ctx, bazel("clean"), 0); err != nil {
		return err
	}
	if err := capture("audit-old-disk", oldFlags, []string{"//:switch_gen", "//:switch_test"}, 0); err != nil {
		return err
	}
	// Run the production driver for two required populations: a build-only invocation and its
	// consuming test invocation. Each must clean and bypass the explicitly configured warm disk.
	fixed := filepath.Join(out, "audit-fixed")
	if err := os.Mkdir(fixed, 0o755); err != nil {
		return err
	}
	groups := make([]map[string]any, 0, 2)
	for _, kind := range []string{"build", "test"} {
		label := "//:switch_gen\n"
		if kind == "test" {
			label = "//:switch_test\n"
		}
		labels := kind + ".txt"
		if err := os.WriteFile(filepath.Join(fixed, labels), []byte(label), 0o644); err != nil {
			return err
		}
		startup := bazel().args[1:]
		flags := append(flagsFor(fixed), "--disk_cache="+disk)
		groups = append(groups, map[string]any{"configuration": kind, "command": kind, "startup_flags": startup, "flags": flags, "labels_file": labels, "count": 1})
	}
	plan := map[string]any{"head": strings.Repeat("a", 40), "ci_base_sha": strings.Repeat("b", 40), "registry_mode": "head",
		"shard": []any{map[string]any{"entry": "x86-64-1", "architecture": "x86-64", "runs_on": "ubuntu-24.04", "groups": groups}}}
	planBytes, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	planPath := filepath.Join(fixed, "plan.json")
	if err := os.WriteFile(planPath, planBytes, 0o644); err != nil {
		return err
	}
	c := command{dir: ws, keep: []string{"PATH", "HOME", "USER", "TMPDIR"},
		env: []string{"USE_BAZEL_VERSION=" + o.bazelVersion, "BAZELISK_HOME=" + o.bazeliskHome, "GITHUB_REPOSITORY=example/legion", "GITHUB_EVENT_NAME=workflow_dispatch", "GITHUB_REF=refs/heads/scratch/audit", "GITHUB_RUN_ID=1", "GITHUB_RUN_ATTEMPT=1"},
		args: []string{driver, "run", "--audit", "--bazel", o.bazel, "--root", ws, "--plan", planPath, "--job", "shard", "--entry", "x86-64-1",
			"--keep", filepath.Join(fixed, "kept"), "--results", filepath.Join(fixed, "results"), "--cache", filepath.Join(fixed, "cache"), "--disk-cache", disk}}
	if err := r.expect(ctx, c, 1); err != nil {
		return err
	}
	for _, kind := range []string{"build", "test"} {
		a, err := bep.ReadArtifact(filepath.Join(fixed, "results", kind+"-0000"))
		if err != nil {
			return err
		}
		found := false
		for _, s := range a.Log.Spawns {
			if s.TargetLabel == "//:switch_gen" && s.Mnemonic == "Genrule" {
				found = true
				if s.CacheHit || s.ExitCode != 0 {
					return fmt.Errorf("fixed %s did not execute switch_gen successfully", kind)
				}
			}
		}
		if !found {
			return fmt.Errorf("fixed %s has no switch_gen spawn", kind)
		}
		if kind == "test" && (len(a.Stream.TestResults) != 1 || a.Stream.TestResults[0].Status != "FAILED") {
			return errors.New("fixed test did not detect the changed undeclared build input")
		}
	}
	if err := r.write(fixed, "The real repaired driver executes build-only and consuming-test populations despite warm local and disk state."); err != nil {
		return err
	}
	if err := r.write(out, "Real two-configuration/two-shard/two-run captures and old/fixed audit controls."); err != nil {
		return err
	}
	reps, err := o.captureReplacements(driver)
	if err != nil {
		return err
	}
	return derivePublic(out, public, reps, "", stderr)
}
