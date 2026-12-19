package main

import (
	"bytes"
	"compress/gzip"
	"crypto"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/ulikunitz/xz"
)

// The world each case runs in: a workspace holding a MODULE.bazel with two marked snapshot
// sources, a relock entry, the pinned keys and a lock; a web of snapshot.debian.org, PGDG's main
// suite and its archive suite, which a case publishes to; and a stand-in for
// `bazel mod deps --lockfile_mode=update` that writes MODULE.bazel.lock as rules_distroless 0.9.4
// does from the indexes the web serves at the dates MODULE.bazel names.

const (
	committedDate = "20261201T000000Z"
	nextImport    = "20261214T212906Z"
	pgdgMain      = "https://apt.postgresql.org/pub/repos/apt"
	pgdgArchive   = "https://apt-archive.postgresql.org/pub/repos/apt"
)

var (
	keysOnce                        sync.Once
	debianSigner, pgdgSigner, rogue *openpgp.Entity
)

func signers(t *testing.T) {
	t.Helper()
	keysOnce.Do(func() {
		config := &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA}
		var err error
		for _, k := range []struct {
			into **openpgp.Entity
			name string
		}{{&debianSigner, "Debian fixture archive key"}, {&pgdgSigner, "PGDG fixture key"}, {&rogue, "Another key"}} {
			if *k.into, err = openpgp.NewEntity(k.name, "", "", config); err != nil {
				panic(err)
			}
		}
	})
}

type pkg struct {
	name, version, arch, filename, sha256 string
}

type world struct {
	t     *testing.T
	root  string
	web   map[string][]byte
	debs  map[string][]pkg
	plant func(lock map[string]any)
}

func newWorld(t *testing.T) *world {
	t.Helper()
	signers(t)
	w := &world{t: t, root: t.TempDir(), web: map[string][]byte{}, debs: map[string][]pkg{}}
	w.writeKey(debianKeys, debianSigner)
	w.writeKey(keysDir+"/pgdg", pgdgSigner)
	w.write("MODULE.bazel", fixtureModule(committedDate))
	w.write(entryDir+"/fixture.json", `{
  "lock_files": ["MODULE.bazel.lock"],
  "marker": "fixture",
  "rows": null,
  "refresh": null
}
`)
	libc := pkg{"libc6", "2.41-12", "amd64", "pool/main/g/glibc/libc6_2.41-12_amd64.deb", debSum("libc6 2.41-12")}
	ssl := pkg{"libssl3t64", "3.5.4-1~deb13u1", "amd64", "pool/updates/main/o/openssl/libssl3t64_3.5.4-1~deb13u1_amd64.deb", debSum("libssl 1")}
	sslFixed := pkg{"libssl3t64", "3.5.4-1~deb13u2", "amd64", "pool/updates/main/o/openssl/libssl3t64_3.5.4-1~deb13u2_amd64.deb", debSum("libssl 2")}
	for _, date := range []string{committedDate, nextImport} {
		w.publishDebian("debian", date, "trixie", "stable", debianSigner, libc)
	}
	w.publishDebian("debian-security", committedDate, "trixie-security", "stable-security", debianSigner, ssl)
	w.publishDebian("debian-security", nextImport, "trixie-security", "stable-security", debianSigner, sslFixed)
	w.imports("debian", committedDate, "20261205T091513Z", nextImport, "20261215T031200Z")
	w.imports("debian-security", committedDate, "20261210T025550Z", nextImport)
	if err := w.relock(w.root, io.Discard); err != nil {
		t.Fatal(err)
	}
	return w
}

func fixtureModule(date string) string {
	return `module(name = "fixture")

apt = use_extension("@rules_distroless//apt:extensions.bzl", "apt")
apt.sources_list(
    types = ["deb"],
    uris = ["https://snapshot.debian.org/archive/debian/` + date + `"],  # relock:fixture
    suites = ["trixie"],
    components = ["main"],
    architectures = ["amd64"],
)
apt.sources_list(
    types = ["deb"],
    uris = ["https://snapshot.debian.org/archive/debian-security/` + date + `"],  # relock:fixture
    suites = ["trixie-security"],
    components = ["main"],
    architectures = ["amd64"],
)
apt.install(
    dependency_set = "fixture_apt",
    suites = ["trixie", "trixie-security"],
    packages = ["libc6", "libssl3t64"],
)
use_repo(apt, "fixture_apt")
`
}

func debSum(what string) string { return sha256Hex([]byte(what)) }

func (w *world) write(rel, text string) {
	w.t.Helper()
	p := filepath.Join(w.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) read(rel string) string {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.root, rel))
	if err != nil {
		w.t.Fatal(err)
	}
	return string(data)
}

func (w *world) writeKey(dir string, e *openpgp.Entity) {
	w.t.Helper()
	w.write(fmt.Sprintf("%s/%X.asc", dir, e.PrimaryKey.Fingerprint), armoredKey(w.t, e))
}

func armoredKey(t *testing.T, e *openpgp.Entity) string {
	t.Helper()
	var buf bytes.Buffer
	aw, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Serialize(aw); err != nil {
		t.Fatal(err)
	}
	aw.Close()
	return buf.String()
}

func packagesText(pkgs ...pkg) string {
	var b strings.Builder
	for i, p := range pkgs {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "Package: %s\nVersion: %s\nArchitecture: %s\nMaintainer: fixture\nFilename: %s\nSize: 1\nSHA256: %s\nDescription: fixture\n continued\n", p.name, p.version, p.arch, p.filename, p.sha256)
	}
	return b.String()
}

func compress(t *testing.T, plain []byte, ext string) []byte {
	t.Helper()
	var buf bytes.Buffer
	switch ext {
	case "":
		return plain
	case ".xz":
		zw, err := xz.NewWriter(&buf)
		if err != nil {
			t.Fatal(err)
		}
		zw.Write(plain)
		zw.Close()
	case ".gz":
		zw := gzip.NewWriter(&buf)
		zw.Write(plain)
		zw.Close()
	default:
		t.Fatalf("no writer for %q", ext)
	}
	return buf.Bytes()
}

// signRelease is an InRelease for codename, signed by signer, listing each file's SHA256.
func signRelease(t *testing.T, signer *openpgp.Entity, codename, suite string, files map[string][]byte) []byte {
	t.Helper()
	var text strings.Builder
	fmt.Fprintf(&text, "Origin: fixture\nSuite: %s\nCodename: %s\nSHA256:\n", suite, codename)
	for _, name := range sortedKeys(files) {
		fmt.Fprintf(&text, " %s %d %s\n", sha256Hex(files[name]), len(files[name]), name)
	}
	var out bytes.Buffer
	pw, err := clearsign.Encode(&out, signer.PrivateKey, &packet.Config{DefaultHash: crypto.SHA256})
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(pw, text.String())
	pw.Close()
	return out.Bytes()
}

// publishDebian serves one dated snapshot suite: its InRelease and its Packages.xz.
func (w *world) publishDebian(archive, date, dist, suite string, signer *openpgp.Entity, pkgs ...pkg) {
	w.t.Helper()
	base := "https://snapshot.debian.org/archive/" + archive + "/" + date + "/dists/" + dist + "/"
	plain := []byte(packagesText(pkgs...))
	packed := compress(w.t, plain, ".xz")
	w.web[base+"main/binary-amd64/Packages.xz"] = packed
	w.web[base+"InRelease"] = signRelease(w.t, signer, dist, suite, map[string][]byte{
		"main/binary-amd64/Packages":    plain,
		"main/binary-amd64/Packages.xz": packed,
	})
	w.debs[archive+"/"+date] = pkgs
}

// publishPGDG serves one PGDG suite with its index under ext.
func (w *world) publishPGDG(uri, dist string, signer *openpgp.Entity, ext string, pkgs ...pkg) {
	w.t.Helper()
	base := uri + "/dists/" + dist + "/"
	plain := []byte(packagesText(pkgs...))
	packed := compress(w.t, plain, ext)
	w.web[base+"main/binary-amd64/Packages"+ext] = packed
	w.web[base+"InRelease"] = signRelease(w.t, signer, dist, dist, map[string][]byte{
		"main/binary-amd64/Packages":       plain,
		"main/binary-amd64/Packages" + ext: packed,
	})
}

func (w *world) imports(archive, after string, stamps ...string) {
	data, _ := json.Marshal(map[string]any{"_comment": "foo", "result": map[string][]string{archive: stamps}})
	w.web["https://snapshot.debian.org/mr/timestamp/?after="+after+"&archive="+archive] = data
}

func (w *world) fetch(url string) ([]byte, error) {
	data, ok := w.web[url]
	if !ok {
		return nil, errors.New("404 Not Found")
	}
	return data, nil
}

var sourceInModule = regexp.MustCompile(`https://snapshot\.debian\.org/archive/([a-z-]+)/([0-9]{8}T[0-9]{6}Z)`)

// relock stands in for `bazel mod deps --lockfile_mode=update`: the lock rules_distroless writes,
// with each index's integrity the digest of the file the web serves and a deb_import for each
// package of each index.
func (w *world) relock(root string, _ io.Writer) error {
	module, err := os.ReadFile(filepath.Join(root, "MODULE.bazel"))
	if err != nil {
		return err
	}
	indices, formats, repos := map[string]string{}, map[string]string{}, map[string]any{}
	for _, m := range sourceInModule.FindAllStringSubmatch(string(module), -1) {
		uri := m[0]
		dist := map[string]string{"debian": "trixie", "debian-security": "trixie-security"}[m[1]]
		data, ok := w.web[uri+"/dists/"+dist+"/main/binary-amd64/Packages.xz"]
		if !ok {
			return fmt.Errorf("the stand-in Bazel found no index at %s", uri)
		}
		sum, _ := hexToSRI(sha256Hex(data))
		key := dist + "/main/amd64/Packages/" + uri
		indices[key] = sum
		formats[key] = ".xz"
		formats[dist+"/main/amd64/Contents/"+uri] = "unavailable"
		for _, p := range w.debs[m[1]+"/"+m[2]] {
			repos[strings.NewReplacer("/", "_", ":", "-", "=", "_", "+", "-", "~", "_").Replace(dist+"/"+p.name+":amd64="+p.version)] = map[string]any{
				"repoRuleId": debImportRule,
				"attributes": map[string]any{"urls": []string{uri + "/" + p.filename}, "sha256": p.sha256, "package_name": p.name},
			}
		}
	}
	lock := map[string]any{
		"lockFileVersion":  28,
		"moduleExtensions": map[string]any{aptExtension: map[string]any{"general": map[string]any{"generatedRepoSpecs": repos}}},
		"facts":            map[string]any{aptExtension: map[string]any{"indices": indices, "formats": formats}},
	}
	if w.plant != nil {
		w.plant(lock)
	}
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, mainLock), append(data, '\n'), 0o644)
}

func hexToSRI(h string) (string, error) {
	sum, err := hex.DecodeString(h)
	if err != nil {
		return "", err
	}
	return "sha256-" + base64.StdEncoding.EncodeToString(sum), nil
}

// run runs the command in the world, giving its status, stdout and stderr.
func (w *world) run(args ...string) (int, string, string) {
	w.t.Helper()
	var stdout, stderr bytes.Buffer
	status := run(args, &stdout, &stderr, deps{root: w.root, fetch: w.fetch, relock: w.relock})
	return status, stdout.String(), stderr.String()
}

// snapshotFiles is the bytes of each file a refused run must leave as it was.
func (w *world) snapshotFiles(rels ...string) map[string]string {
	files := map[string]string{}
	for _, rel := range append([]string{"MODULE.bazel", mainLock}, rels...) {
		files[rel] = w.read(rel)
	}
	return files
}

func (w *world) unchanged(before map[string]string) {
	w.t.Helper()
	var moved []string
	for rel, text := range before {
		if w.read(rel) != text {
			moved = append(moved, rel)
		}
	}
	sort.Strings(moved)
	if len(moved) > 0 {
		w.t.Fatalf("a refused run left %v changed", moved)
	}
}

// refused runs the command and requires a refusal naming want, with every file as it was.
func (w *world) refused(want string, args ...string) {
	w.t.Helper()
	before := w.snapshotFiles(w.rowsFiles()...)
	status, stdout, stderr := w.run(args...)
	if status != 1 || stdout != "" {
		w.t.Fatalf("status %d, stdout %q, stderr %q; want 1, nothing on stdout and a refusal naming %q", status, stdout, stderr, want)
	}
	if !strings.Contains(stderr, want) {
		w.t.Fatalf("stderr %q does not name %q", stderr, want)
	}
	w.unchanged(before)
}

func (w *world) rowsFiles() []string {
	if _, err := os.Stat(filepath.Join(w.root, "image/rows.MODULE.bazel")); err == nil {
		return []string{"image/rows.MODULE.bazel"}
	}
	return nil
}
