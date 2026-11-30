package fetch

//ci:reads packages/daemon/docker/worker.Dockerfile TestPinnedNodeAndActionIntegrity reads the Node pin under ../../../..

import (
	"archive/tar"
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/ulikunitz/xz"
)

// nodeArchive is a node-v<version>-linux-<arch>.tar.xz holding bin/node with nodeBin, an npm
// script and the bin/npm link to it, as Node's own archives hold them.
func nodeArchive(t *testing.T, version, arch string, nodeBin []byte) []byte {
	t.Helper()
	top := "node-v" + version + "-linux-" + arch + "/"
	var buf bytes.Buffer
	xw, err := xz.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	w := tar.NewWriter(xw)
	headers := []struct {
		h    tar.Header
		body []byte
	}{
		{tar.Header{Name: top, Typeflag: tar.TypeDir, Mode: 0o755}, nil},
		{tar.Header{Name: top + "bin/", Typeflag: tar.TypeDir, Mode: 0o755}, nil},
		{tar.Header{Name: top + "bin/node", Typeflag: tar.TypeReg, Mode: 0o755}, nodeBin},
		{tar.Header{Name: top + "lib/node_modules/npm/bin/npm-cli.js", Typeflag: tar.TypeReg, Mode: 0o755}, []byte("#!/usr/bin/env node\n")},
		{tar.Header{Name: top + "bin/npm", Typeflag: tar.TypeSymlink, Linkname: "../lib/node_modules/npm/bin/npm-cli.js", Mode: 0o777}, nil},
	}
	for _, e := range headers {
		h := e.h
		h.Size = int64(len(e.body))
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := xw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// releaser is a new Ed25519 signing key, as Node's releasers use.
func releaser(t *testing.T) *openpgp.Entity {
	t.Helper()
	e, err := openpgp.NewEntity("Test Releaser", "", "releaser@example.invalid", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// armoredPublic is e's public key, ASCII-armored as the release-keys repository holds one.
func armoredPublic(t *testing.T, e *openpgp.Entity) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Serialize(w); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// keysOf is a release-keys loader that returns the public keys of signers.
func keysOf(t *testing.T, signers ...*openpgp.Entity) func(context.Context) (openpgp.EntityList, error) {
	t.Helper()
	var ring openpgp.EntityList
	for _, e := range signers {
		keys, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armoredPublic(t, e)))
		if err != nil {
			t.Fatal(err)
		}
		ring = append(ring, keys...)
	}
	return func(context.Context) (openpgp.EntityList, error) { return ring, nil }
}

// clearsigned is text clearsigned by e, as SHASUMS256.txt.asc is.
func clearsigned(t *testing.T, e *openpgp.Entity, text string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := clearsign.Encode(&buf, e.PrivateKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// serveNode serves files, URL paths under the dist base to their bytes, and points the dist base
// at the server.
func serveNode(t *testing.T, files map[string][]byte) {
	t.Helper()
	srv := serveTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[strings.TrimPrefix(r.URL.Path, "/dist/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	setVar(t, &nodeDistBase, srv.URL+"/dist/")
}

func TestPinnedNodeAndActionIntegrity(t *testing.T) {
	t.Run("NodePin reads the worker image's pin", func(t *testing.T) {
		version, sum, err := NodePin(readRepo(t, "packages/daemon/docker/worker.Dockerfile"))
		if err != nil || version != "24.22.1" || sum != "6c172a9ab6718f7b801fb5a7bd486af2ee5e32758086a04b84fcce2aa77095e6" {
			t.Fatalf("NodePin = %q, %q, %v; want 24.22.1 and 6c172a9a...95e6", version, sum, err)
		}
	})

	t.Run("NodePin refuses a Dockerfile without one exact pin", func(t *testing.T) {
		sum := strings.Repeat("a", 64)
		for name, file := range map[string]string{
			"no version":       "ARG NODE_SHA256=" + sum + "\n",
			"no digest":        "ARG NODE_VERSION=24.22.1\n",
			"a short digest":   "ARG NODE_VERSION=24.22.1\nARG NODE_SHA256=abc\n",
			"a range":          "ARG NODE_VERSION=24\nARG NODE_SHA256=" + sum + "\n",
			"two versions":     "ARG NODE_VERSION=24.22.1\nARG NODE_VERSION=24.22.0\nARG NODE_SHA256=" + sum + "\n",
			"an unset default": "ARG NODE_VERSION\nARG NODE_SHA256\n",
		} {
			if v, s, err := NodePin([]byte(file)); err == nil {
				t.Errorf("%s: NodePin = %q, %q; want a refusal", name, v, s)
			}
		}
	})

	stub := buildStub(t, t.TempDir(), "node", replyStub, map[string]string{"reply": "v24.22.1"})
	nodeBin, err := os.ReadFile(stub)
	if err != nil {
		t.Fatal(err)
	}
	x64 := nodeArchive(t, "24.22.1", "x64", nodeBin)
	arm64 := nodeArchive(t, "24.22.1", "arm64", nodeBin)
	pin := sha256Hex(x64)

	t.Run("an archive whose digest is not the pin is refused and removed", func(t *testing.T) {
		served := append([]byte("tampered"), x64...)
		serveNode(t, map[string][]byte{"v24.22.1/node-v24.22.1-linux-x64.tar.xz": served})
		cache := Cache{Dir: t.TempDir()}
		_, err := cache.nodeFor(context.Background(), "24.22.1", pin, "x64", nil)
		if err == nil || !strings.Contains(err.Error(), pin) || !strings.Contains(err.Error(), sha256Hex(served)) {
			t.Fatalf("nodeFor = %v, want a refusal naming the pin %s and the served %s", err, pin, sha256Hex(served))
		}
		if files := regularFiles(t, cache.Dir); len(files) != 0 {
			t.Fatalf("the refused bytes are still in the cache: %q", files)
		}
	})

	t.Run("the pinned archive installs node", func(t *testing.T) {
		serveNode(t, map[string][]byte{"v24.22.1/node-v24.22.1-linux-x64.tar.xz": x64})
		cache := Cache{Dir: t.TempDir()}
		tool, err := cache.nodeFor(context.Background(), "24.22.1", pin, "x64", nil)
		if err != nil {
			t.Fatalf("nodeFor: %v", err)
		}
		if tool.Name != "node" || tool.Version != "24.22.1" {
			t.Fatalf("nodeFor = %+v, want node 24.22.1", tool)
		}
		if got, err := os.Readlink(filepath.Join(tool.Bin, "npm")); err != nil || got != "../lib/node_modules/npm/bin/npm-cli.js" {
			t.Fatalf("bin/npm links to %q (%v)", got, err)
		}
		useTransport(t, noNetwork{t})
		if again, err := cache.nodeFor(context.Background(), "24.22.1", pin, "x64", nil); err != nil || again.Bin != tool.Bin {
			t.Fatalf("the cached Node = %+v, %v; want %+v", again, err, tool)
		}
	})

	t.Run("an arm64 digest is read from the signed manifest", func(t *testing.T) {
		signer := releaser(t)
		armSum := sha256Hex(arm64)
		manifest := armSum + "  node-v24.22.1-linux-arm64.tar.xz\n" + pin + "  node-v24.22.1-linux-x64.tar.xz\n"
		good := clearsigned(t, signer, manifest)

		serveNode(t, map[string][]byte{"v24.22.1/SHASUMS256.txt.asc": good, "v24.22.1/node-v24.22.1-linux-arm64.tar.xz": arm64})
		cache := Cache{Dir: t.TempDir()}
		tool, err := cache.nodeFor(context.Background(), "24.22.1", pin, "arm64", keysOf(t, signer))
		if err != nil {
			t.Fatalf("nodeFor arm64: %v", err)
		}
		if !strings.HasPrefix(tool.Bin, cache.Dir) {
			t.Fatalf("nodeFor arm64 = %+v, want it under %s", tool, cache.Dir)
		}

		outside := []byte(strings.Repeat("e", 64) + "  node-v24.22.1-linux-arm64.tar.xz\n")
		tampered := bytes.Replace(good, []byte(armSum), []byte(strings.Repeat("f", 64)), 1)
		wrongX64 := clearsigned(t, signer, armSum+"  node-v24.22.1-linux-arm64.tar.xz\n"+strings.Repeat("b", 64)+"  node-v24.22.1-linux-x64.tar.xz\n")
		cases := []struct {
			name, refusal string
			manifest      []byte
			keys          func(context.Context) (openpgp.EntityList, error)
			want          string
		}{
			{"unsigned lines beside the signed text are not read", "", append(append([]byte{}, outside...), good...), keysOf(t, signer), armSum},
			{"a signature by a key the release keys do not hold", "signature", good, keysOf(t, releaser(t)), ""},
			{"a manifest changed after it was signed", "signature", tampered, keysOf(t, signer), ""},
			{"a manifest whose x64 line is not the pin", pin, wrongX64, keysOf(t, signer), ""},
			{"no manifest at all", "SHASUMS256.txt.asc", []byte("not signed"), keysOf(t, signer), ""},
		}
		for _, tc := range cases {
			serveNode(t, map[string][]byte{"v24.22.1/SHASUMS256.txt.asc": tc.manifest})
			got, err := nodeArchiveDigest(context.Background(), "24.22.1", pin, "arm64", tc.keys)
			if tc.want != "" {
				if err != nil || got != tc.want {
					t.Errorf("%s: nodeArchiveDigest = %q, %v; want %s", tc.name, got, err, tc.want)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), tc.refusal) {
				t.Errorf("%s: nodeArchiveDigest = %q, %v; want a refusal naming %q", tc.name, got, err, tc.refusal)
			}
		}
	})

	t.Run("release keys are every armored key of keys/", func(t *testing.T) {
		dir := t.TempDir()
		keys := filepath.Join(dir, "keys")
		if err := os.Mkdir(keys, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := readReleaseKeys(dir); err == nil {
			t.Fatal("readReleaseKeys accepted a keys/ directory with no key")
		}
		for i, e := range []*openpgp.Entity{releaser(t), releaser(t)} {
			if err := os.WriteFile(filepath.Join(keys, string(rune('A'+i))+".asc"), armoredPublic(t, e), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		ring, err := readReleaseKeys(dir)
		if err != nil || len(ring) != 2 {
			t.Fatalf("readReleaseKeys = %d keys, %v; want 2", len(ring), err)
		}
		if err := os.WriteFile(filepath.Join(keys, "broken.asc"), []byte("not a key"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readReleaseKeys(dir); err == nil || !strings.Contains(err.Error(), "broken.asc") {
			t.Fatalf("readReleaseKeys = %v, want a refusal naming broken.asc", err)
		}
	})

	t.Run("action", actionIntegrity)
}
