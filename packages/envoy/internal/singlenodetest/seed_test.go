//go:build onemachine

package singlenodetest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/staticcensus"
	"github.com/sjawhar/envoy/topology"
)

var seedVolumeNames = []string{
	"hub-config", "hub-applied", "callout-keys", "provision-seed", "issuer-key",
	"superuser-database", "broker-database", "provision-database", "role-service-database",
	"postgres-data", "nats-data", "listener-token", "provision-token", "role-service-token",
}

type seedCapture struct {
	Created      time.Time `json:"created"`
	ConfigSHA256 string    `json:"config_sha256"`
}

type seedVolume struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
	UID    int    `json:"uid"`
	GID    int    `json:"gid"`
	Mode   string `json:"mode"`
}

type seedManifest struct {
	Version             int                    `json:"version"`
	Run                 string                 `json:"run"`
	Commit              string                 `json:"commit"`
	ImageID             string                 `json:"image_id"`
	UID                 int                    `json:"uid"`
	GID                 int                    `json:"gid"`
	ArchiveSHA256       string                 `json:"archive_sha256"`
	ArchiveBytes        int64                  `json:"archive_bytes"`
	Volumes             []seedVolume           `json:"volumes"`
	Captures            map[string]seedCapture `json:"captures"`
	FirstProvision      string                 `json:"first_provision"`
	FirstProvisionState json.RawMessage        `json:"first_provision_state"`
}

func seedHex(value string, size int) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == size && value == strings.ToLower(value)
}

func decodeSeedManifest(data []byte) (seedManifest, error) {
	var manifest seedManifest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return manifest, fmt.Errorf("decode seed manifest: %w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return manifest, errors.New("seed manifest has trailing data")
	}
	if manifest.Version != 1 {
		return manifest, errors.New("unsupported seed version")
	}
	run, attempt, found := strings.Cut(manifest.Run, "-")
	runID, runErr := strconv.ParseUint(run, 10, 64)
	attemptID, attemptErr := strconv.ParseUint(attempt, 10, 64)
	if !found || runErr != nil || attemptErr != nil || runID == 0 || attemptID == 0 {
		return manifest, errors.New("seed run must name a workflow run and attempt")
	}
	if !seedHex(manifest.Commit, 20) {
		return manifest, errors.New("seed commit is not a full SHA")
	}
	if !strings.HasPrefix(manifest.ImageID, "sha256:") || !seedHex(strings.TrimPrefix(manifest.ImageID, "sha256:"), 32) {
		return manifest, errors.New("seed image identity is not a sha256 image ID")
	}
	if manifest.UID <= 0 || manifest.GID <= 0 {
		return manifest, errors.New("seed uid and gid must be non-root")
	}
	if !seedHex(manifest.ArchiveSHA256, 32) || manifest.ArchiveBytes <= 0 {
		return manifest, errors.New("seed archive digest and bytes are required")
	}
	if len(manifest.Volumes) != len(seedVolumeNames) {
		return manifest, errors.New("seed volumes do not contain the complete core")
	}
	seen := map[string]bool{}
	for _, volume := range manifest.Volumes {
		if !slices.Contains(seedVolumeNames, volume.Name) || seen[volume.Name] {
			return manifest, fmt.Errorf("seed volume %q is unknown or duplicated", volume.Name)
		}
		seen[volume.Name] = true
		if !seedHex(volume.SHA256, 32) || volume.Bytes <= 0 {
			return manifest, fmt.Errorf("seed volume %s has no digest or bytes", volume.Name)
		}
		if volume.UID != manifest.UID || volume.GID != manifest.GID {
			return manifest, fmt.Errorf("seed volume %s has another uid or gid than the setup", volume.Name)
		}
		mode, err := strconv.ParseUint(volume.Mode, 8, 32)
		if err != nil || mode > 0o7777 || volume.UID < 0 || volume.GID < 0 {
			return manifest, fmt.Errorf("seed volume %s has invalid numeric ownership or mode", volume.Name)
		}
	}
	if len(manifest.Captures) == 0 {
		return manifest, errors.New("seed captures contain no protected family")
	}
	for name, capture := range manifest.Captures {
		if name == "" || capture.Created.IsZero() || !seedHex(capture.ConfigSHA256, 32) {
			return manifest, errors.New("seed captures require stream creation and config identities")
		}
	}
	var provision struct {
		ExitCode *int `json:"ExitCode"`
	}
	if manifest.FirstProvision == "" || len(manifest.FirstProvisionState) == 0 || json.Unmarshal(manifest.FirstProvisionState, &provision) != nil || provision.ExitCode == nil || *provision.ExitCode != 0 {
		return manifest, errors.New("seed first provision did not record successful completion")
	}
	return manifest, nil
}

func (manifest seedManifest) matches(run, commit, image string) error {
	for _, field := range []struct{ name, actual, wanted string }{
		{"run", manifest.Run, run}, {"commit", manifest.Commit, commit}, {"image", manifest.ImageID, image},
	} {
		if field.actual != field.wanted {
			return fmt.Errorf("seed %s does not match this consumer", field.name)
		}
	}
	return nil
}

func (manifest seedManifest) owner(uid, gid int) error {
	if manifest.UID != uid {
		return errors.New("seed uid does not match the installed setup")
	}
	if manifest.GID != gid {
		return errors.New("seed gid does not match the installed setup")
	}
	return nil
}

func (manifest seedManifest) archive(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	digest := sha256.New()
	size, err := io.Copy(digest, file)
	if err != nil {
		return err
	}
	if size != manifest.ArchiveBytes {
		return errors.New("seed archive bytes do not match its manifest")
	}
	if hex.EncodeToString(digest.Sum(nil)) != manifest.ArchiveSHA256 {
		return errors.New("seed archive digest does not match its manifest")
	}
	return nil
}

func seedDirectory(path, evidence string, empty bool) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("seed directory must be absolute")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	proof, err := filepath.EvalSymlinks(evidence)
	if err != nil {
		return "", err
	}
	for _, pair := range [][2]string{{resolved, proof}, {proof, resolved}} {
		relative, err := filepath.Rel(pair[0], pair[1])
		if err != nil {
			return "", err
		}
		if relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return "", errors.New("seed credentials must be outside and separate from the evidence directory")
		}
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		return "", err
	}
	if empty && len(entries) != 0 {
		return "", errors.New("seed output directory must be empty")
	}
	return resolved, nil
}

func (s *scenario) loadSeed(t *testing.T) {
	t.Helper()
	input := os.Getenv("ONEMACHINE_SEED_INPUT")
	if input == "" {
		return
	}
	require.Empty(t, os.Getenv("ONEMACHINE_SEED_OUTPUT"), "seed input and output are mutually exclusive")
	path, err := seedDirectory(input, os.Getenv("ONEMACHINE_EVIDENCE_DIR"), false)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(path, 0o700))
	require.NoError(t, os.Chmod(filepath.Join(path, "seed.tar"), 0o600))
	require.NoError(t, os.Chmod(filepath.Join(path, "manifest.json"), 0o600))
	data, err := os.ReadFile(filepath.Join(path, "manifest.json"))
	require.NoError(t, err)
	manifest, err := decodeSeedManifest(data)
	require.NoError(t, err)
	commit := strings.TrimSpace(must(t, "git", "-C", s.checkout, "rev-parse", "HEAD"))
	image := strings.TrimSpace(mustDocker(t, "image", "inspect", "-f", "{{.Id}}", s.envoyImage))
	require.NoError(t, manifest.matches(os.Getenv("ONEMACHINE_SEED_RUN"), commit, image))
	require.NoError(t, manifest.archive(filepath.Join(path, "seed.tar")))
	s.seed, s.seedInput = &manifest, path
	mustSudo(t, "groupadd", "--system", "--gid", strconv.Itoa(manifest.GID), setupUser)
	mustSudo(t, "useradd", "--system", "--uid", strconv.Itoa(manifest.UID), "--gid", setupUser, "--no-create-home", "--home-dir", "/nonexistent", "--shell", "/usr/sbin/nologin", setupUser)
}

func (s *scenario) installCore(t *testing.T) (string, string, error) {
	t.Helper()
	if s.seed != nil {
		require.NoError(t, s.seed.owner(integer(t, s.settings["ENVOY_UID"]), integer(t, s.settings["ENVOY_GID"])))
		barrier := s.stateDir + "/installation/base.start.json"
		mustSudo(t, "-u", dispatchUser, "--", "mkdir", "--", barrier)
		stdout, stderr, err := s.lifecycle(commandBound, "install", "--retained-generation", "0")
		require.Error(t, err, "seed boundary did not stop installation: %s%s", stdout, stderr)
		require.Contains(t, stdout+stderr, barrier, "installation failed before the seed boundary")
		journal := s.journal(t)
		require.Equal(t, "installing", journal["phase"])
		require.Equal(t, "install", journal["action"])
		identity := journal["setup"].(map[string]any)
		require.Equal(t, s.project, identity["project"])
		require.Equal(t, s.envFile, identity["env_file"])
		var volumes []string
		for _, volume := range s.config.Volumes {
			if !volume.External {
				volumes = append(volumes, volume.Name)
			}
		}
		require.ElementsMatch(t, volumes, identity["volumes"])
		topology := "integrated"
		if s.host || s.named {
			topology = "named-only"
		}
		require.Equal(t, topology, journal["topology"])
		require.Empty(t, strings.Fields(mustDocker(t, "ps", "-aq", "--filter", "label=com.docker.compose.project="+s.project)),
			"installation crossed the seed boundary and started a container")
		mustSudo(t, "test", "!", "-e", s.stateDir+"/installation/state.json")
		existing := strings.Fields(mustDocker(t, "volume", "ls", "-q"))
		for _, name := range seedVolumeNames {
			require.NotContains(t, existing, s.config.Volumes[name].Name, "installation created a core volume before hydration")
		}
		mustSudo(t, "-u", dispatchUser, "--", "rmdir", "--", barrier)
		s.evidence(t, "seed-install-boundary.json", map[string]any{"journal": journal, "refusal": stdout + stderr,
			"no_core_containers_or_volumes": true})
		s.hydrateSeed(t)
	}
	stdout, stderr, err := s.lifecycle(upBound, "install", "--retained-generation", "0")
	if err == nil && s.seed != nil {
		s.seedCaptures = s.seedCaptureState(t)
	}
	return stdout, stderr, err
}

func (s *scenario) seedCaptureState(t *testing.T) map[string]seedCapture {
	t.Helper()
	conn, js := s.topologyStorage(t)
	defer conn.Close()
	captures := map[string]seedCapture{}
	for _, row := range topology.Declared() {
		protected := false
		for _, subject := range row.CreateConfig().Subjects {
			for _, family := range staticcensus.ReleasedFamilies() {
				protected = protected || topology.SubjectsOverlap(subject, family.Capture)
			}
		}
		if !protected {
			continue
		}
		info, err := js.StreamInfo(row.Name())
		if errors.Is(err, nats.ErrStreamNotFound) {
			continue
		}
		require.NoError(t, err)
		data, err := json.Marshal(info.Config)
		require.NoError(t, err)
		digest := sha256.Sum256(data)
		captures[row.Name()] = seedCapture{Created: info.Created, ConfigSHA256: hex.EncodeToString(digest[:])}
	}
	return captures
}

func (s *scenario) hydrateSeed(t *testing.T) {
	t.Helper()
	require.Empty(t, strings.Fields(mustDocker(t, "ps", "-aq", "--filter", "label=com.docker.compose.project="+s.project)),
		"seed hydration requires a stopped consumer with no core containers")
	stage := strings.TrimSpace(mustSudo(t, "mktemp", "-d", s.root+"/seed-import.XXXXXXXX"))
	t.Cleanup(func() { _, _, _ = command(nil, commandBound, "sudo", "-n", "rm", "-rf", "--", stage) })
	args := []string{"tar", "--extract", "--file", filepath.Join(s.seedInput, "seed.tar"), "--directory", stage, "--no-same-owner", "--"}
	for _, volume := range s.seed.Volumes {
		args = append(args, volume.Name+".tar")
	}
	mustSudo(t, args...)
	composeVersion := strings.TrimSpace(mustDocker(t, "compose", "version", "--short"))
	for _, volume := range s.seed.Volumes {
		name := s.config.Volumes[volume.Name].Name
		require.NotEmpty(t, name)
		require.False(t, s.config.Volumes[volume.Name].External)
		mustDocker(t, "volume", "create", "--label", "com.docker.compose.project="+s.project,
			"--label", "com.docker.compose.volume="+volume.Name, "--label", "com.docker.compose.version="+composeVersion, name)
		archive := filepath.Join(stage, volume.Name+".tar")
		require.Equal(t, volume.SHA256, strings.Fields(mustSudo(t, "sha256sum", archive))[0], "seed volume archive digest")
		require.Equal(t, strconv.FormatInt(volume.Bytes, 10), strings.TrimSpace(mustSudo(t, "stat", "-c", "%s", archive)))
		mount := s.volumePath(t, volume.Name)
		mustSudo(t, "tar", "--extract", "--file", archive, "--directory", mount, "--numeric-owner", "--same-owner", "--same-permissions")
		metadata := strings.TrimSpace(mustSudo(t, "stat", "-c", "%u:%g:%a", mount))
		require.Equal(t, fmt.Sprintf("%d:%d:%s", volume.UID, volume.GID, volume.Mode), metadata, "seed volume ownership")
	}
	mustSudo(t, "rm", "-rf", "--", stage)
	s.evidence(t, "seed-hydration.json", map[string]any{"seed_run": s.seed.Run, "seed_commit": s.seed.Commit, "seed_image_id": s.seed.ImageID,
		"archive_sha256": s.seed.ArchiveSHA256, "volumes": s.seed.Volumes, "journal_phase": "installing", "project": s.project})
}

func (s *scenario) firstInstallPayment() map[string]any {
	if s.seed != nil {
		return map[string]any{"paid_by": "TestOneMachineComposeSeed/seed-first-install", "seed_run": s.seed.Run,
			"commit": s.seed.Commit, "image_id": s.seed.ImageID, "archive_sha256": s.seed.ArchiveSHA256,
			"logs": s.seed.FirstProvision, "state": s.seed.FirstProvisionState, "consumer_initial_provision_logs": s.firstProvision}
	}
	return map[string]any{"paid_by": "TestOneMachineComposeRoleSend/bring-up", "logs": s.firstProvision, "state": s.firstProvisionState}
}

func (s *scenario) seededInstall(t *testing.T) {
	require.NotNil(t, s.seed)
	require.NotEmpty(t, s.seedCaptures)
	require.Equal(t, s.seed.Captures, s.seedCaptures, "consumer initial provisioning recreated or changed a protected capture")
	s.evidence(t, "seeded-install.json", map[string]any{"first_install": s.firstInstallPayment(), "captures": s.seedCaptures, "isolated_project": s.project})
}

// TestOneMachineComposeSeed exports one stopped installation before session traffic.
func TestOneMachineComposeSeed(t *testing.T) {
	output := os.Getenv("ONEMACHINE_SEED_OUTPUT")
	if output == "" {
		t.Skip("ONEMACHINE_SEED_OUTPUT is not set")
	}
	require.Empty(t, os.Getenv("ONEMACHINE_SEED_INPUT"), "seed input and output are mutually exclusive")
	require.Equal(t, "integrated", os.Getenv("ONEMACHINE_AUTHORITY_PATH"))
	output, err := seedDirectory(output, os.Getenv("ONEMACHINE_EVIDENCE_DIR"), true)
	require.NoError(t, err)
	require.NoError(t, os.Chmod(output, 0o700))
	s := prepareScenario(t)
	t.Run("seed-first-install", func(t *testing.T) {
		stdout, stderr, err := s.lifecycle(upBound, "install", "--retained-generation", "0")
		require.NoError(t, err, "fresh seed install: %s%s", stdout, stderr)
		s.recordFirstProvision(t)
		s.useInstalledBase(t)
		s.ids = map[string]string{}
		for service, container := range s.containers(t) {
			s.ids[service] = container.ID
		}
		s.waitReady(t, readyBound, "fresh seed before snapshot")
		captures := s.seedCaptureState(t)
		require.NotEmpty(t, captures, "fresh seed captured no protected family; no retirement wait can be claimed")
		stdout, stderr, err = s.lifecycle(upBound, "stop")
		require.NoError(t, err, "stop seed consistently: %s%s", stdout, stderr)
		for service, container := range s.containers(t) {
			require.False(t, container.State.Running, "seed service %s still writes its volumes", service)
		}
		manifest := s.exportSeed(t, output, captures)
		s.evidence(t, "seed-first-install.json", map[string]any{"paid_by": "TestOneMachineComposeSeed/seed-first-install", "run": manifest.Run,
			"commit": manifest.Commit, "image_id": manifest.ImageID, "archive_sha256": manifest.ArchiveSHA256,
			"volumes": manifest.Volumes, "captures": manifest.Captures, "first_provision_logs": manifest.FirstProvision,
			"first_provision_state": manifest.FirstProvisionState, "stopped_before_snapshot": true})
	})
}

func (s *scenario) exportSeed(t *testing.T, output string, captures map[string]seedCapture) seedManifest {
	t.Helper()
	manifest := seedManifest{Version: 1, Run: os.Getenv("ONEMACHINE_SEED_RUN"),
		Commit:  strings.TrimSpace(must(t, "git", "-C", s.checkout, "rev-parse", "HEAD")),
		ImageID: strings.TrimSpace(mustDocker(t, "image", "inspect", "-f", "{{.Id}}", s.envoyImage)),
		UID:     integer(t, s.settings["ENVOY_UID"]), GID: integer(t, s.settings["ENVOY_GID"]),
		Captures: captures, FirstProvision: s.firstProvision, FirstProvisionState: s.firstProvisionState}
	stage := strings.TrimSpace(mustSudo(t, "mktemp", "-d", s.root+"/seed-export.XXXXXXXX"))
	t.Cleanup(func() { _, _, _ = command(nil, commandBound, "sudo", "-n", "rm", "-rf", "--", stage) })
	outerArgs := []string{"tar", "--create", "--file", filepath.Join(stage, "seed.tar"), "--directory", stage, "--"}
	for _, name := range seedVolumeNames {
		require.False(t, s.config.Volumes[name].External)
		mount := s.volumePath(t, name)
		metadata := strings.Fields(mustSudo(t, "stat", "-c", "%u %g %a", mount))
		require.Len(t, metadata, 3)
		archive := filepath.Join(stage, name+".tar")
		mustSudo(t, "tar", "--create", "--file", archive, "--directory", mount, "--numeric-owner", ".")
		volume := seedVolume{Name: name, SHA256: strings.Fields(mustSudo(t, "sha256sum", archive))[0],
			UID: integer(t, metadata[0]), GID: integer(t, metadata[1]), Mode: metadata[2]}
		size, err := strconv.ParseInt(strings.TrimSpace(mustSudo(t, "stat", "-c", "%s", archive)), 10, 64)
		require.NoError(t, err)
		volume.Bytes = size
		manifest.Volumes = append(manifest.Volumes, volume)
		outerArgs = append(outerArgs, name+".tar")
	}
	mustSudo(t, outerArgs...)
	archive := filepath.Join(output, "seed.tar")
	mustSudo(t, "install", "-o", strconv.Itoa(os.Getuid()), "-g", strconv.Itoa(os.Getgid()), "-m", "0600", filepath.Join(stage, "seed.tar"), archive)
	file, err := os.Open(archive)
	require.NoError(t, err)
	digest := sha256.New()
	manifest.ArchiveBytes, err = io.Copy(digest, file)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	manifest.ArchiveSHA256 = hex.EncodeToString(digest.Sum(nil))
	data, err := json.MarshalIndent(manifest, "", "  ")
	require.NoError(t, err)
	_, err = decodeSeedManifest(data)
	require.NoError(t, err)
	staged := filepath.Join(output, ".manifest.json")
	require.NoError(t, os.WriteFile(staged, append(data, '\n'), 0o600))
	require.NoError(t, os.Rename(staged, filepath.Join(output, "manifest.json")))
	mustSudo(t, "rm", "-rf", "--", stage)
	return manifest
}
