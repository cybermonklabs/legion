package prepush

import (
	"context"
	"debug/elf"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/tools/quality/internal/fetch"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// imageResolver is an image's extracted filesystem and configuration, by digest reference.
type imageResolver func(ctx context.Context, ref, platform string) (string, fetch.ImageConfig, error)

// dockerPlan is one `docker run` of a pinned image as this command runs it with no Docker: the
// image's own program, from its extracted filesystem, with the container's environment and
// working directory mapped onto this machine's paths.
type dockerPlan struct {
	exe     string
	argv    []string
	env     []string
	dir     string
	ref     string
	ignored []string
}

// DockerMain is the `docker` a step of a prepush run finds first on its PATH. It runs `docker
// run` of an image a row of .github/ci-images.yaml pins by digest (GITHUB_WORKSPACE's copy of the
// file), with the flags CI's steps write: the image's entrypoint or --entrypoint, run from the
// image's filesystem as fetch extracts it, through the image's own loader when the program is
// dynamic, with the image's environment and -e, in the -w directory through the -v or --mount
// binds. It starts no container and needs no Docker client, daemon or socket. --cpus, --memory
// and --memory-swap bound a container's resources, which this command does not apply; it says so
// on standard error. Any other docker command, an image no row pins, or a flag it does not read
// is refused with exit 125, as Docker refuses a run it cannot make, and the refusal is written to
// the file QUALITY_PREPUSH_INCOMPLETE names, so the step is incomplete rather than failed; the
// image it ran is written to the file QUALITY_PREPUSH_TOOLS names. Images come from the tool
// cache QUALITY_PREPUSH_TOOL_CACHE names, else the user's.
func DockerMain(args []string, stdout, stderr io.Writer) int {
	ctx := context.Background()
	refuse := func(err error) int {
		fmt.Fprintln(stderr, "quality docker:", err)
		why := fmt.Sprintf("docker %s: %v", strings.Join(args, " "), err)
		appendLine(os.Getenv(run.IncompleteFile), why)
		appendLine(os.Getenv(run.RunIncompleteFile), os.Getenv("GITHUB_JOB")+"\t"+why)
		return 125
	}
	cache := fetch.Cache{Dir: os.Getenv("QUALITY_PREPUSH_TOOL_CACHE")}
	if cache.Dir == "" {
		var err error
		if cache, err = fetch.DefaultCache(); err != nil {
			return refuse(err)
		}
	}
	pinned, err := pinnedDigests(os.Getenv("GITHUB_WORKSPACE"))
	if err != nil {
		return refuse(err)
	}
	p, err := planDockerRun(ctx, args, cache.Image, pinned, os.Getenv)
	if err != nil {
		return refuse(err)
	}
	if len(p.ignored) > 0 {
		fmt.Fprintf(stderr, "quality docker: runs the image's program without a container, so %s bound nothing\n", strings.Join(p.ignored, ", "))
	}
	if path := os.Getenv(run.ToolsFile); path != "" {
		if f, ferr := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644); ferr == nil {
			fmt.Fprintf(f, "image %s=%s\n", filepath.Base(p.exe), p.ref)
			f.Close()
		}
	}
	if err := os.Chdir(p.dir); err != nil {
		return refuse(err)
	}
	err = syscall.Exec(p.exe, p.argv, p.env)
	return refuse(fmt.Errorf("cannot run %s from the image: %w", p.exe, err))
}

// pinnedDigests is every image reference .github/ci-images.yaml under workspace pins: its
// registry at each row's digest.
func pinnedDigests(workspace string) (map[string]bool, error) {
	if workspace == "" {
		return nil, fmt.Errorf("GITHUB_WORKSPACE is unset, so the pinned images cannot be read")
	}
	raw, err := os.ReadFile(filepath.Join(workspace, ".github", "ci-images.yaml"))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Registry string `yaml:"registry"`
		Images   []struct {
			Digest string `yaml:"digest"`
		} `yaml:"images"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf(".github/ci-images.yaml: %w", err)
	}
	pinned := map[string]bool{}
	for _, img := range doc.Images {
		if img.Digest != "" && doc.Registry != "" {
			pinned[doc.Registry+"@"+img.Digest] = true
		}
	}
	if len(pinned) == 0 {
		return nil, fmt.Errorf("UNKNOWN: .github/ci-images.yaml pins no image")
	}
	return pinned, nil
}

type mount struct{ src, dst string }

// planDockerRun reads a `docker run` command line.
func planDockerRun(ctx context.Context, args []string, resolve imageResolver, pinned map[string]bool, getenv func(string) string) (dockerPlan, error) {
	if len(args) == 0 || args[0] != "run" {
		return dockerPlan{}, fmt.Errorf("only `docker run` of a pinned image runs here, not `docker %s`", strings.Join(args, " "))
	}
	var (
		p          dockerPlan
		env        []string
		mounts     []mount
		workdir    string
		entrypoint *string
	)
	value := func(i *int, flag string) (string, error) {
		if name, v, ok := strings.Cut(args[*i], "="); ok && strings.HasPrefix(name, "--") {
			return v, nil
		}
		*i++
		if *i >= len(args) {
			return "", fmt.Errorf("docker run %s takes a value", flag)
		}
		return args[*i], nil
	}
	i := 1
	for ; i < len(args) && strings.HasPrefix(args[i], "-"); i++ {
		flag, _, _ := strings.Cut(args[i], "=")
		switch flag {
		case "--rm", "-i", "--interactive", "--init":
		case "-e", "--env":
			v, err := value(&i, flag)
			if err != nil {
				return p, err
			}
			if !strings.Contains(v, "=") {
				v += "=" + getenv(v)
			}
			env = append(env, v)
		case "-v", "--volume":
			v, err := value(&i, flag)
			if err != nil {
				return p, err
			}
			parts := strings.Split(v, ":")
			if len(parts) == 3 {
				// ro, or another option: a bind this command cannot make as Docker does.
				return p, fmt.Errorf("docker run -v %s holds the option %s, which this command does not apply", v, parts[2])
			}
			if len(parts) != 2 || !filepath.IsAbs(parts[0]) || !filepath.IsAbs(parts[1]) {
				return p, fmt.Errorf("docker run -v %s binds no absolute host path to an absolute container path", v)
			}
			mounts = append(mounts, mount{src: filepath.Clean(parts[0]), dst: filepath.Clean(parts[1])})
		case "--mount":
			v, err := value(&i, flag)
			if err != nil {
				return p, err
			}
			m := mount{}
			for _, field := range strings.Split(v, ",") {
				k, val, _ := strings.Cut(field, "=")
				switch k {
				case "type":
					if val != "bind" {
						return p, fmt.Errorf("docker run --mount %s is no bind", v)
					}
				case "src", "source":
					m.src = val
				case "dst", "destination", "target":
					m.dst = val
				default:
					return p, fmt.Errorf("docker run --mount %s holds %s, which this command does not read", v, k)
				}
			}
			if !filepath.IsAbs(m.src) || !filepath.IsAbs(m.dst) {
				return p, fmt.Errorf("docker run --mount %s binds no absolute host path to an absolute container path", v)
			}
			mounts = append(mounts, mount{src: filepath.Clean(m.src), dst: filepath.Clean(m.dst)})
		case "-w", "--workdir":
			v, err := value(&i, flag)
			if err != nil {
				return p, err
			}
			workdir = v
		case "--entrypoint":
			v, err := value(&i, flag)
			if err != nil {
				return p, err
			}
			entrypoint = &v
		case "--cpus", "-m", "--memory", "--memory-swap":
			if _, err := value(&i, flag); err != nil {
				return p, err
			}
			p.ignored = append(p.ignored, flag)
		default:
			return p, fmt.Errorf("docker run %s is a flag this command does not read", flag)
		}
	}
	if i >= len(args) {
		return p, fmt.Errorf("docker run names no image")
	}
	ref, rest := args[i], args[i+1:]
	if !pinned[ref] {
		return p, fmt.Errorf("the image %s is not one .github/ci-images.yaml pins: its registry at a row's digest", ref)
	}
	p.ref = ref
	rootfs, cfg, err := resolve(ctx, ref, "linux/"+runtime.GOARCH)
	if err != nil {
		return p, err
	}
	host := func(c string) string {
		c = filepath.Clean("/" + c)
		for _, m := range mounts {
			if c == m.dst {
				return m.src
			}
			if rel, ok := strings.CutPrefix(c, m.dst+"/"); ok {
				return filepath.Join(m.src, rel)
			}
		}
		return filepath.Join(rootfs, c)
	}
	if workdir == "" {
		workdir = cfg.WorkingDir
	}
	if workdir == "" {
		workdir = "/"
	}
	p.dir = host(workdir)
	command := append([]string{}, cfg.Entrypoint...)
	if entrypoint != nil {
		command = []string{*entrypoint}
		if len(rest) == 0 {
			rest = nil
		}
	} else if len(rest) == 0 {
		rest = cfg.Cmd
	}
	command = append(command, rest...)
	if len(command) == 0 {
		return p, fmt.Errorf("the image %s has no entrypoint and the run names no command", ref)
	}
	containerEnv := map[string]string{}
	var order []string
	for _, kv := range append(append([]string{}, cfg.Env...), env...) {
		k, v, _ := strings.Cut(kv, "=")
		if _, seen := containerEnv[k]; !seen {
			order = append(order, k)
		}
		containerEnv[k] = v
	}
	var path []string
	for _, dir := range filepath.SplitList(containerEnv["PATH"]) {
		if dir != "" {
			path = append(path, host(dir))
		}
	}
	containerEnv["PATH"] = strings.Join(path, string(os.PathListSeparator))
	if _, ok := containerEnv["HOME"]; !ok {
		containerEnv["HOME"] = getenv("HOME")
		order = append(order, "HOME")
	}
	for _, k := range order {
		p.env = append(p.env, k+"="+containerEnv[k])
	}
	name := command[0]
	if strings.Contains(name, "/") {
		p.exe = host(name)
	} else {
		for _, dir := range path {
			if info, err := os.Stat(filepath.Join(dir, name)); err == nil && !info.IsDir() {
				p.exe = filepath.Join(dir, name)
				break
			}
		}
		if p.exe == "" {
			return p, fmt.Errorf("the image %s holds no %s on its PATH", ref, name)
		}
	}
	argv := []string{p.exe}
	for _, a := range command[1:] {
		for _, m := range mounts {
			if a == m.dst || strings.HasPrefix(a, m.dst+"/") {
				a = host(a)
				break
			}
		}
		argv = append(argv, a)
	}
	interp, err := interpreter(p.exe)
	if err != nil {
		return p, err
	}
	if interp != "" {
		loader := host(interp)
		if _, err := os.Stat(loader); err != nil {
			return p, fmt.Errorf("the image's %s needs its loader %s, which the image does not hold: %w", name, interp, err)
		}
		dirs := []string{"/lib", "/usr/lib", "/usr/local/lib"}
		flags := []string{}
		if strings.Contains(filepath.Base(interp), "ld-linux") {
			// glibc: the image's multiarch directories, and never the host's ld.so.cache, which
			// names the host's libraries.
			triplet := map[string]string{"amd64": "x86_64-linux-gnu", "arm64": "aarch64-linux-gnu"}[runtime.GOARCH]
			dirs = append([]string{"/lib/" + triplet, "/usr/lib/" + triplet, "/lib64"}, dirs...)
			flags = append(flags, "--inhibit-cache")
		}
		var libs []string
		for _, d := range dirs {
			libs = append(libs, host(d))
		}
		argv = append(append(append([]string{loader}, flags...), "--library-path", strings.Join(libs, ":"), "--argv0", filepath.Base(name)), argv...)
		p.exe = loader
	}
	p.argv = argv
	return p, nil
}

// interpreter is the loader a dynamic ELF program names, or "" for a static program or a
// script.
func interpreter(path string) (string, error) {
	f, err := elf.Open(path)
	if err != nil {
		return "", nil
	}
	defer f.Close()
	for _, prog := range f.Progs {
		if prog.Type != elf.PT_INTERP {
			continue
		}
		raw, err := io.ReadAll(prog.Open())
		if err != nil {
			return "", fmt.Errorf("%s: its loader cannot be read: %w", path, err)
		}
		return strings.TrimRight(string(raw), "\x00"), nil
	}
	return "", nil
}
