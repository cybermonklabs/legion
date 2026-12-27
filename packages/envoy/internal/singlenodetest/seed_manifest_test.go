//go:build onemachine

package singlenodetest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSeedManifestRejectsWrongRunBuildAndOwner(t *testing.T) {
	manifest := validSeedManifest()
	require.NoError(t, manifest.matches("12345-2", strings.Repeat("a", 40), "sha256:"+strings.Repeat("b", 64)))
	for _, row := range []struct {
		name, run, commit, image string
	}{
		{"run", "12345-1", strings.Repeat("a", 40), "sha256:" + strings.Repeat("b", 64)},
		{"commit", "12345-2", strings.Repeat("c", 40), "sha256:" + strings.Repeat("b", 64)},
		{"image", "12345-2", strings.Repeat("a", 40), "sha256:" + strings.Repeat("c", 64)},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.ErrorContains(t, manifest.matches(row.run, row.commit, row.image), row.name)
		})
	}
	require.NoError(t, manifest.owner(999, 999))
	require.ErrorContains(t, manifest.owner(998, 999), "uid")
	require.ErrorContains(t, manifest.owner(999, 998), "gid")
}

func TestSeedManifestRejectsIncompleteAndUnsafeArchives(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*seedManifest)
	}{
		{"version", func(m *seedManifest) { m.Version++ }},
		{"run", func(m *seedManifest) { m.Run = "" }},
		{"commit", func(m *seedManifest) { m.Commit = "short" }},
		{"image", func(m *seedManifest) { m.ImageID = "tag:mutable" }},
		{"archive", func(m *seedManifest) { m.ArchiveSHA256 = "" }},
		{"bytes", func(m *seedManifest) { m.ArchiveBytes = 0 }},
		{"uid", func(m *seedManifest) { m.UID = 0 }},
		{"gid", func(m *seedManifest) { m.GID = 0 }},
		{"volumes", func(m *seedManifest) { m.Volumes = m.Volumes[1:] }},
		{"volume", func(m *seedManifest) { m.Volumes[0].Name = "../outside" }},
		{"duplicate", func(m *seedManifest) { m.Volumes[1] = m.Volumes[0] }},
		{"digest", func(m *seedManifest) { m.Volumes[0].SHA256 = "" }},
		{"mode", func(m *seedManifest) { m.Volumes[0].Mode = "invalid" }},
		{"captures", func(m *seedManifest) { m.Captures = nil }},
		{"created", func(m *seedManifest) {
			m.Captures["ENVOY_CONTROL"] = seedCapture{ConfigSHA256: strings.Repeat("e", 64)}
		}},
		{"config", func(m *seedManifest) { m.Captures["ENVOY_CONTROL"] = seedCapture{Created: time.Unix(1, 0).UTC()} }},
		{"provision", func(m *seedManifest) { m.FirstProvision = "" }},
		{"volume-group", func(m *seedManifest) { m.Volumes[0].GID = 998 }},
		{"provision-state", func(m *seedManifest) { m.FirstProvisionState = json.RawMessage(`{}`) }},
		{"provision-null", func(m *seedManifest) { m.FirstProvisionState = json.RawMessage(`null`) }},
		{"provision-failed", func(m *seedManifest) { m.FirstProvisionState = json.RawMessage(`{"ExitCode":1}`) }},
		{"volume-owner", func(m *seedManifest) { m.Volumes[0].UID = 998 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			manifest := validSeedManifest()
			row.change(&manifest)
			data, err := json.Marshal(manifest)
			require.NoError(t, err)
			_, err = decodeSeedManifest(data)
			require.Error(t, err)
		})
	}
	data, err := json.Marshal(validSeedManifest())
	require.NoError(t, err)
	decoded, err := decodeSeedManifest(data)
	require.NoError(t, err)
	require.Equal(t, validSeedManifest(), decoded)
	_, err = decodeSeedManifest(append(data[:len(data)-1], []byte(",\"unexpected\":true}")...))
	require.Error(t, err)
	_, err = decodeSeedManifest(append(data, []byte(" {}")...))
	require.Error(t, err)
}

func TestSeedArchiveRejectsChangedContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seed.tar")
	require.NoError(t, os.WriteFile(path, []byte("abc"), 0o600))
	manifest := validSeedManifest()
	manifest.ArchiveSHA256 = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	manifest.ArchiveBytes = 3
	require.NoError(t, manifest.archive(path))
	require.NoError(t, os.WriteFile(path, []byte("abd"), 0o600))
	require.ErrorContains(t, manifest.archive(path), "digest")
	require.NoError(t, os.WriteFile(path, []byte("abcd"), 0o600))
	require.ErrorContains(t, manifest.archive(path), "bytes")
}

func TestSeedDirectoryKeepsCredentialsOutsideEvidence(t *testing.T) {
	root := t.TempDir()
	evidence, output := filepath.Join(root, "evidence"), filepath.Join(root, "seed")
	require.NoError(t, os.Mkdir(evidence, 0o700))
	require.NoError(t, os.Mkdir(output, 0o700))
	resolved, err := seedDirectory(output, evidence, true)
	require.NoError(t, err)
	require.Equal(t, output, resolved)
	_, err = seedDirectory("relative", evidence, true)
	require.Error(t, err)
	_, err = seedDirectory(evidence, evidence, true)
	require.Error(t, err)
	_, err = seedDirectory(root, evidence, false)
	require.Error(t, err)
	inside := filepath.Join(evidence, "seed")
	require.NoError(t, os.Mkdir(inside, 0o700))
	_, err = seedDirectory(inside, evidence, false)
	require.Error(t, err)
	link := filepath.Join(root, "linked-seed")
	require.NoError(t, os.Symlink(inside, link))
	_, err = seedDirectory(link, evidence, false)
	require.Error(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(output, "secret"), []byte("disposable"), 0o600))
	_, err = seedDirectory(output, evidence, true)
	require.Error(t, err)
	_, err = seedDirectory(filepath.Join(output, "secret"), evidence, false)
	require.Error(t, err)
}

func validSeedManifest() seedManifest {
	manifest := seedManifest{
		Version: 1, Run: "12345-2", Commit: strings.Repeat("a", 40), ImageID: "sha256:" + strings.Repeat("b", 64),
		UID: 999, GID: 999, ArchiveSHA256: strings.Repeat("c", 64), ArchiveBytes: 1,
		FirstProvision: "canonical provisioning output", FirstProvisionState: json.RawMessage(`{"ExitCode":0}`),
		Captures: map[string]seedCapture{"ENVOY_CONTROL": {Created: time.Unix(1, 0).UTC(), ConfigSHA256: strings.Repeat("e", 64)}},
	}
	for _, name := range []string{"hub-config", "hub-applied", "callout-keys", "provision-seed", "issuer-key", "superuser-database", "broker-database", "provision-database", "role-service-database", "postgres-data", "nats-data", "listener-token", "provision-token", "role-service-token"} {
		manifest.Volumes = append(manifest.Volumes, seedVolume{Name: name, SHA256: strings.Repeat("d", 64), Bytes: 1, UID: 999, GID: 999, Mode: "700"})
	}
	return manifest
}
