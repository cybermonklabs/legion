package runner

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

const (
	tlaArchivesEnv   = "LEGION_TEST_MODEL_TLA"
	tlaOptionsMember = "options.txt"
)

type tlaPack struct {
	name    string
	options string
	files   map[string][]byte
	modules map[string][]byte
}

type tlaPacks struct {
	read  sync.Once
	packs []tlaPack
	err   error
}

var tlaPacksInit sync.Mutex

func (s *session) archived() bool { return len(strings.Fields(s.env[tlaArchivesEnv])) != 0 }

func (s *session) packs() ([]tlaPack, error) {
	tlaPacksInit.Lock()
	if s.tlaBuilt == nil {
		s.tlaBuilt = &tlaPacks{}
	}
	built := s.tlaBuilt
	tlaPacksInit.Unlock()
	built.read.Do(func() { built.packs, built.err = readTLAPacks(s.env) })
	return built.packs, built.err
}

func readTLAPacks(env map[string]string) ([]tlaPack, error) {
	srcdir := env["TEST_SRCDIR"]
	if !filepath.IsAbs(srcdir) {
		return nil, fmt.Errorf("%s names archives in the Bazel runfiles, and TEST_SRCDIR %q is no absolute path", tlaArchivesEnv, srcdir)
	}
	var packs []tlaPack
	for _, name := range strings.Fields(env[tlaArchivesEnv]) {
		if !filepath.IsLocal(name) {
			return nil, fmt.Errorf("%s names %s, which is no path under the runfiles", tlaArchivesEnv, name)
		}
		if !strings.HasSuffix(name, ".tar") {
			continue
		}
		pack, err := readTLAPack(filepath.Join(srcdir, name), name)
		if err != nil {
			return nil, err
		}
		packs = append(packs, pack)
	}
	if len(packs) == 0 {
		return nil, fmt.Errorf("%s names no .tar archive", tlaArchivesEnv)
	}
	return packs, nil
}

func readTLAPack(path, name string) (tlaPack, error) {
	pack := tlaPack{name: name, files: map[string][]byte{}, modules: map[string][]byte{}}
	file, err := os.Open(path)
	if err != nil {
		return tlaPack{}, err
	}
	defer file.Close()
	archive := tar.NewReader(file)
	members := 0
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return tlaPack{}, fmt.Errorf("%s: %w", name, err)
		}
		if header.Typeflag != tar.TypeReg {
			return tlaPack{}, fmt.Errorf("%s holds %s, which is no regular file", name, header.Name)
		}
		body, err := io.ReadAll(archive)
		if err != nil {
			return tlaPack{}, fmt.Errorf("%s: %w", name, err)
		}
		member := header.Name
		_, inFiles := pack.files[member]
		_, inModules := pack.modules[member]
		if inFiles || inModules || members != 0 && member == tlaOptionsMember {
			return tlaPack{}, fmt.Errorf("%s holds %s twice", name, member)
		}
		switch {
		case members == 0:
			if member != tlaOptionsMember {
				return tlaPack{}, fmt.Errorf("%s holds %s first, want %s", name, member, tlaOptionsMember)
			}
			pack.options = string(body)
		case strings.HasSuffix(member, ".tla"):
			pack.modules[member] = body
		case filepath.IsLocal(member):
			pack.files[member] = body
		default:
			return tlaPack{}, fmt.Errorf("%s holds %s, which is no path of this repository", name, member)
		}
		members++
	}
	if pack.options == "" {
		return tlaPack{}, fmt.Errorf("%s holds no %s", name, tlaOptionsMember)
	}
	return pack, nil
}

func javaVersion(home string) (string, error) {
	text, err := os.ReadFile(filepath.Join(home, "release"))
	if err != nil {
		return "", fmt.Errorf("read the release of the Java in %s: %w", home, err)
	}
	for line := range strings.SplitSeq(string(text), "\n") {
		if value, named := strings.CutPrefix(line, "JAVA_VERSION="); named {
			return strings.Trim(strings.TrimSpace(value), `"`), nil
		}
	}
	return "", fmt.Errorf("the release of the Java in %s names no JAVA_VERSION", home)
}

func tlaOptions(main, module, quint, apalache, java string) string {
	return fmt.Sprintf("compile --target=tlaplus --main=%s --invariant=true %s\nquint %s\napalache %s\njava %s\n",
		module, main, quint, apalache, java)
}

func (q *search) wantedOptions(main, module string) (string, error) {
	java, err := javaVersion(q.env["JAVA_HOME"])
	if err != nil {
		return "", err
	}
	if q.env["QUINT_VERSION"] == "" || q.apalache == "" {
		return "", errors.New("the Quint and Apalache versions of this run are unknown")
	}
	return tlaOptions(main, module, q.env["QUINT_VERSION"], q.apalache, java), nil
}

func (p tlaPack) sameModel(tree string, closure []string) error {
	for _, member := range slices.Sorted(maps.Keys(p.files)) {
		read, err := os.ReadFile(filepath.Join(tree, member))
		if err != nil {
			return fmt.Errorf("%s holds %s, which this run does not read: %w", p.name, member, err)
		}
		if !bytes.Equal(read, p.files[member]) {
			return fmt.Errorf("%s holds another %s than this run reads", p.name, member)
		}
	}
	for _, read := range closure {
		if _, held := p.files[read]; !held {
			return fmt.Errorf("%s holds no %s, which this run reads", p.name, read)
		}
	}
	return nil
}

func (q *search) archivedModule(tree, file, module string) ([]byte, error) {
	packs, err := q.session.packs()
	if err != nil {
		return nil, err
	}
	main, err := filepath.Rel(tree, file)
	if err != nil || !filepath.IsLocal(main) {
		return nil, fmt.Errorf("%s is no file of the copy in %s", file, tree)
	}
	want, err := q.wantedOptions(main, module)
	if err != nil {
		return nil, err
	}
	closure, err := manifest.QuintImportClosure(tree, main)
	if err != nil {
		return nil, err
	}
	var matched []string
	var misses []string
	var body []byte
	var modules int
	for _, pack := range packs {
		if pack.options != want {
			continue
		}
		if err := pack.sameModel(tree, closure); err != nil {
			misses = append(misses, err.Error())
			continue
		}
		matched = append(matched, pack.name)
		body, modules = pack.modules[module+".tla"], len(pack.modules)
	}
	switch {
	case len(matched) == 0:
		return nil, fmt.Errorf("no archive of %s holds the TLA+ of %s [%s]: %s", tlaArchivesEnv, module,
			manifest.OneLine(strings.TrimSuffix(want, "\n")), strings.Join(append(misses, fmt.Sprintf("%d archives read", len(packs))), "; "))
	case len(matched) > 1:
		return nil, fmt.Errorf("%d archives of %s hold the TLA+ of %s and this model: %s", len(matched), tlaArchivesEnv, module, strings.Join(matched, " "))
	case body == nil:
		return nil, fmt.Errorf("%s holds no %s.tla", matched[0], module)
	case modules != 1:
		return nil, fmt.Errorf("%s holds %d TLA+ modules, want %s.tla alone", matched[0], modules, module)
	}
	return body, nil
}

func (q *search) fromArchive(tree, file, module string) (string, error) {
	body, err := q.archivedModule(tree, file, module)
	if err != nil {
		return "", err
	}
	target, err := os.MkdirTemp(q.work, "tla-")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(target, module+".tla"), body, 0o644); err != nil {
		return "", err
	}
	return target, nil
}
