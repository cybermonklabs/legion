//go:build smoke

package smoke

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testimage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	publicCAFile = "/etc/ssl/certs/ca-certificates.crt"
	publicCADir  = "/etc/ssl/certs"
)

func underBazel() bool { return os.Getenv("TEST_SRCDIR") != "" }

func openSmokeArchive(t *testing.T) *testimage.Image {
	t.Helper()
	image := testimage.Open(t, testimage.Runfile(t, "ENVOY_SMOKE_ARCHIVE"))
	if image.Config.Architecture != runtime.GOARCH {
		t.Fatalf("smoke image architecture is %q, want %s", image.Config.Architecture, runtime.GOARCH)
	}
	return image
}

func openArchiveRoot(t *testing.T, image *testimage.Image) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(image.Path(t, "/"))
	if err != nil {
		t.Fatalf("open the extracted image root: %v", err)
	}
	return root
}

func readArchiveFile(t *testing.T, image *testimage.Image, path string) []byte {
	t.Helper()
	root := openArchiveRoot(t, image)
	defer root.Close()
	data, err := root.ReadFile(strings.TrimPrefix(path, "/"))
	if err != nil {
		t.Fatalf("read %s from the image archive: %v", path, err)
	}
	return data
}

func declaredSmokeNATSURL(t *testing.T) string {
	t.Helper()
	value := os.Getenv("LEGION_TEST_NATS_URLS")
	addr, natsScheme := strings.CutPrefix(value, "nats://")
	endpoint, err := netip.ParseAddrPort(addr)
	if !natsScheme || err != nil || !endpoint.Addr().IsLoopback() || endpoint.Port() == 0 {
		t.Fatalf("expected one declared loopback JetStream endpoint, got %q", value)
	}
	return value
}

// archiveEnv maps the image's configuration to its extracted files. Go still loads
// the certificates itself, but these overrides replace its implicit Linux paths.
func archiveEnv(t *testing.T, image *testimage.Image, env []string) []string {
	t.Helper()
	var certFile, certDirs string
	for i, setting := range env {
		key, value, _ := strings.Cut(setting, "=")
		switch key {
		case "HOME", "DISPATCH_WEB_DIST":
			if strings.HasPrefix(value, "/") {
				env[i] = key + "=" + image.Path(t, value)
			}
		case "SSL_CERT_FILE":
			certFile = value
		case "SSL_CERT_DIR":
			certDirs = value
		}
	}
	if certFile == "" {
		certFile = publicCAFile
	}
	if certDirs == "" {
		certDirs = publicCADir + ":/etc/pki/tls/certs"
	}
	root := openArchiveRoot(t, image)
	defer root.Close()
	dirs := strings.Split(certDirs, ":")
	for i, dir := range dirs {
		if dir != "" {
			rebaseArchiveCertLinks(t, image, root, dir)
			dirs[i] = image.Path(t, dir)
		}
	}
	if _, err := root.Stat(strings.TrimPrefix(filepath.Clean(certFile), "/")); err != nil {
		t.Fatalf("find SSL_CERT_FILE %s within the extracted image: %v", certFile, err)
	}
	return append(env, "SSL_CERT_FILE="+image.Path(t, certFile), "SSL_CERT_DIR="+strings.Join(dirs, ":"))
}

// Rebase Debian's absolute certificate links before giving Go the extracted path.
// os.Root checks that no directory or certificate link can lead to the host's trust store.
func rebaseArchiveCertLinks(t *testing.T, image *testimage.Image, root *os.Root, dir string) {
	t.Helper()
	path := image.Path(t, dir)
	name := strings.TrimPrefix(filepath.Clean(dir), "/")
	entries, err := fs.ReadDir(root.FS(), name)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("read certificate directory %s within the extracted image: %v", dir, err)
	}
	physicalDir, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve certificate directory %s: %v", dir, err)
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		link := filepath.Join(name, entry.Name())
		target, err := root.Readlink(link)
		if err != nil {
			t.Fatalf("read certificate link %s: %v", link, err)
		}
		if !filepath.IsAbs(target) {
			continue
		}
		relative, err := filepath.Rel(physicalDir, image.Path(t, target))
		if err != nil {
			t.Fatalf("map certificate link %s to %s: %v", link, target, err)
		}
		if err := root.Remove(link); err != nil {
			t.Fatalf("remove absolute certificate link %s: %v", link, err)
		}
		if err := root.Symlink("./"+relative, link); err != nil {
			t.Fatalf("rebase certificate link %s: %v", link, err)
		}
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		link := filepath.Join(name, entry.Name())
		if _, err := root.Stat(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("resolve certificate link %s within the extracted image: %v", link, err)
		}
	}
}

func startArchiveListener(t *testing.T, image *testimage.Image) string {
	t.Helper()
	entrypoint := image.Config.Entrypoint
	if len(entrypoint) == 0 || entrypoint[0] != "/usr/local/bin/envoy-listener" {
		t.Fatalf("smoke image has unexpected listener entrypoint %q", entrypoint)
	}
	natsURL := declaredSmokeNATSURL(t)
	bustest.ProvisionURL(t, natsURL, 1)

	host := testport.LoopbackIP().String()
	cmd := image.Command(t, entrypoint[0], slices.Concat(entrypoint[1:], image.Config.Cmd)...)
	cmd.Env = append(archiveEnv(t, image, cmd.Env),
		"NATS_URLS="+natsURL,
		"ENVOY_LISTEN_HOST="+host,
		"ENVOY_MACHINE_ID=smoke-test",
		"PORT=0",
		"ENVOY_API_TOKEN="+smokeAPIToken,
	)
	process := cmdtest.Start(t, "the packaged listener", cmd)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("packaged listener output:\n%s", process.Output.String())
		}
	})
	addr := archiveListenerAddress(t, process)
	endpoint, err := netip.ParseAddrPort(addr)
	if err != nil || endpoint.Addr().String() != host || endpoint.Port() == 0 {
		t.Fatalf("listener reported %q, want %s and the port the kernel assigned", addr, host)
	}
	baseURL := "http://" + addr
	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	testwait.Until(t, "the packaged listener to report healthy at /healthz", func() (string, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("the packaged listener exited before it reported healthy: %s", process.Cmd.ProcessState)
		default:
		}
		resp, err := client.Get(baseURL + "/healthz")
		if err != nil {
			return err.Error(), false
		}
		defer resp.Body.Close()
		return resp.Status, resp.StatusCode == http.StatusOK && healthySmokeBody(resp.Body)
	})
	return baseURL
}

func archiveListenerAddress(t *testing.T, process *cmdtest.Process) string {
	t.Helper()
	const listening = "envoy-listener listening"
	process.WaitForOutput(t, `"msg":"`+listening+`"`)
	for line := range strings.Lines(process.Output.Lines(listening)) {
		var record struct {
			Msg  string `json:"msg"`
			Addr string `json:"addr"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Msg == listening && record.Addr != "" {
			return record.Addr
		}
	}
	t.Fatal("the packaged listener did not log its listening address")
	return ""
}
