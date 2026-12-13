// Package testimage gives a test the image of an OCI archive that a Bazel target built: it loads
// the archive into the Docker daemon with the loader //tools/oci/cmd/load-oci-archive, under a tag
// named by the archive's config digest, so the test runs the very image its target's data holds
// and never an image an earlier build left under a tag.
package testimage

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// LoaderEnv names the loader, //tools/oci/cmd/load-oci-archive, which a test target's env sets to
// its path from the workspace root, with no workspace prefix, or a run outside Bazel to its
// absolute path.
const LoaderEnv = "LEGION_OCI_LOADER"

// load is one load of an archive under a repository: the reference, or why it failed.
type load struct {
	reference string
	err       error
}

type loadKey struct{ archive, repository string }

// loads is each load this test binary made. A failed load stays failed, so each test that needs
// the image fails with the first failure rather than running the loader again.
var (
	loadsMu sync.Mutex
	loads   = map[loadKey]load{}
)

// Load returns <repository>:<the first 12 hex of the config digest> of the archive the environment
// variable archiveEnv names, once the loader LoaderEnv names has loaded the archive into the Docker
// daemon under that reference. Each variable holds a path from the workspace root with no
// workspace prefix, or an absolute path, which testcheckout.Runfile resolves. Load fails the
// test, naming the variable, when either is unset or names no file, and fails it when the load
// fails. The loader runs once in a test binary for an archive and a repository: a later call
// returns the first call's reference, or fails with its failure. Load never takes an image already
// under a tag, and reads no other variable.
func Load(t testing.TB, archiveEnv, repository string) string {
	t.Helper()
	archive, err := runfile(archiveEnv)
	if err != nil {
		t.Fatalf("testimage: %v", err)
	}
	loader, err := runfile(LoaderEnv)
	if err != nil {
		t.Fatalf("testimage: %v", err)
	}
	got := loadOnce(loader, archive, repository)
	if got.err != nil {
		t.Fatalf("testimage: %v", got.err)
	}
	return got.reference
}

// runfile is the file the variable name holds the runfiles path of.
func runfile(name string) (string, error) {
	value := os.Getenv(name)
	if value == "" {
		return "", fmt.Errorf("%s is unset: the test target's env sets it to a path from the workspace root", name)
	}
	path := testcheckout.Runfile(value)
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s names %s, which is no file: %w", name, path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s names %s, which is no file", name, path)
	}
	return path, nil
}

func loadOnce(loader, archive, repository string) load {
	loadsMu.Lock()
	defer loadsMu.Unlock()
	key := loadKey{archive, repository}
	if done, ok := loads[key]; ok {
		return done
	}
	done := load{}
	digest, err := configDigest(archive)
	if err == nil {
		done.reference = repository + ":" + strings.TrimPrefix(digest, "sha256:")[:12]
		err = runLoader(loader, archive, done.reference)
	}
	if err != nil {
		done = load{err: fmt.Errorf("load %s as %s: %w", archive, repository, err)}
	}
	loads[key] = done
	return done
}

// runLoader runs the loader, which must print the reference and nothing else.
func runLoader(loader, archive, reference string) error {
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(loader, archive, reference)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed: %w\n%s", loader, err, stderr.Bytes())
	}
	if stdout.String() != reference+"\n" {
		return fmt.Errorf("%s printed %q, not the reference %s", loader, stdout.String(), reference)
	}
	return nil
}

// maxDocument bounds the bytes of index.json and of each blob read as a manifest.
const maxDocument = 1 << 20

var sha256Digest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// configDigest is the config digest of the one image of the OCI image layout tar at path: of the
// manifest index.json names, a blob whose bytes match its digest. The loader verifies the rest.
func configDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	reader := tar.NewReader(file)
	documents := map[string][]byte{}
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("read %s: %w", path, err)
		}
		if header.Typeflag != tar.TypeReg || header.Size > maxDocument {
			continue
		}
		if header.Name != "index.json" && !strings.HasPrefix(header.Name, "blobs/sha256/") {
			continue
		}
		body, err := io.ReadAll(reader)
		if err != nil {
			return "", fmt.Errorf("read %s of %s: %w", header.Name, path, err)
		}
		documents[header.Name] = body
	}
	var index struct {
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(documents["index.json"], &index); err != nil || len(index.Manifests) != 1 {
		return "", fmt.Errorf("%s holds no index.json that names one manifest", path)
	}
	digest := index.Manifests[0].Digest
	manifest, ok := documents["blobs/sha256/"+strings.TrimPrefix(digest, "sha256:")]
	if sum := sha256.Sum256(manifest); !ok || !sha256Digest.MatchString(digest) || "sha256:"+hex.EncodeToString(sum[:]) != digest {
		return "", fmt.Errorf("%s holds no manifest %s", path, digest)
	}
	var config struct {
		Config struct {
			Digest string `json:"digest"`
		} `json:"config"`
	}
	if err := json.Unmarshal(manifest, &config); err != nil || !sha256Digest.MatchString(config.Config.Digest) {
		return "", fmt.Errorf("the manifest %s of %s names no sha256 config", digest, path)
	}
	return config.Config.Digest, nil
}
