package release

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

const cliPinPrefix = "@sjawhar/legion-cli-"

type packedMember struct {
	data    []byte
	mode    int64
	regular bool
}

func (a *application) checkPackedCommand() *cobra.Command {
	return a.command("check-packed PLUGIN TARBALL", "Verify a packed plugin against the carry step", "::error::", 2, a.checkPacked)
}

func (a *application) checkPacked(_ context.Context, args []string) (err error) {
	plugin, archive := args[0], args[1]
	defer func() {
		if err != nil {
			err = commandError{plugin + ": ", err}
		}
	}()
	expect, err := expectationPath(plugin)
	if err != nil {
		return err
	}
	list, err := a.loadList()
	if err != nil {
		return err
	}
	names, held := list.pluginBinaries(plugin)
	launcher, err := os.ReadFile(filepath.Join(a.repo, launcherFile))
	if err != nil {
		return err
	}
	wanted := map[string]bool{"package/package.json": true, "package/" + stampFile: true}
	for _, name := range names {
		wanted["package/bin/"+name] = true
	}
	members := make(map[string]packedMember, len(wanted))
	if err := visitArchive(archive, func(name string, h *tar.Header, content io.Reader) error {
		regular := regularTarFile(h)
		if !wanted[name] && (!regular || h.Size != int64(len(launcher))) {
			return nil
		}
		var body []byte
		if regular {
			var err error
			body, err = io.ReadAll(content)
			if err != nil {
				return err
			}
			bin, hasPrefix := strings.CutPrefix(name, "package/bin/")
			if bytes.Equal(body, launcher) && (!hasPrefix || !slices.Contains(names, bin)) {
				return fmt.Errorf("the packed tarball holds %s at %s, which %s does not name for it", launcherFile, name, listFile)
			}
		}
		if wanted[name] {
			members[name] = packedMember{body, h.Mode, regular}
		}
		return nil
	}); err != nil {
		return err
	}
	manifest, err := loadManifest(members["package/package.json"].data)
	if err != nil {
		return fmt.Errorf("package/package.json: %w", err)
	}
	pins := object(manifest["optionalDependencies"])
	packedStamp, hasStamp := members["package/"+stampFile]
	if len(names) == 0 {
		if hasStamp || slices.ContainsFunc(slices.Collect(maps.Keys(pins)), func(name string) bool { return strings.HasPrefix(name, cliPinPrefix) }) {
			return fmt.Errorf("the packed tarball carries the Legion CLI, which %s does not name for it", listFile)
		}
		return nil
	}
	versionFile, err := os.ReadFile(filepath.Join(expect, "version"))
	if err != nil {
		return fmt.Errorf("the release list names it, but the carry step did not run: %w", err)
	}
	version := strings.TrimRight(string(versionFile), "\n")
	if version == "" {
		return fmt.Errorf("the release list names it, but the plan resolves no Legion CLI version")
	}
	binType, err := os.ReadFile(filepath.Join(expect, "bin-type"))
	if err != nil {
		return fmt.Errorf("the carry step did not record the package's bin: %w", err)
	}
	if !packedStamp.regular {
		return fmt.Errorf("the packed tarball holds no %s", stampFile)
	}
	stamp, err := loadManifest(packedStamp.data)
	if err != nil {
		return fmt.Errorf("%s: %w", stampFile, err)
	}
	if err := checkPackedAssets(list, expect, version, stamp); err != nil {
		return err
	}
	packages, err := a.npmPackages()
	if err != nil {
		return err
	}
	if err := checkPackedPins(packages, version, pins); err != nil {
		return err
	}
	tag := object(manifest["publishConfig"])["tag"]
	if tag == nil {
		tag = "latest"
	}
	expectedTag := "latest"
	if held {
		expectedTag = "held"
	}
	if tag != expectedTag {
		return fmt.Errorf("package.json asks for the wrong npm dist-tag (held is %t)", held)
	}
	for _, name := range names {
		bin := "bin/" + name
		file, ok := members["package/"+bin]
		if !ok {
			return fmt.Errorf("the packed tarball holds no %s", bin)
		}
		if !file.regular || file.mode != 0o755 {
			return fmt.Errorf("%s is not a regular file with mode 0755", bin)
		}
		if !bytes.Equal(file.data, launcher) {
			return fmt.Errorf("%s is not %s", bin, launcherFile)
		}
		if strings.TrimRight(string(binType), "\n") == "object" && object(manifest["bin"])[name] != bin {
			return fmt.Errorf("package.json does not name %s as its %s bin", bin, name)
		}
	}
	_, err = fmt.Fprintf(a.stdout, "%s carries the Legion CLI %s: %s\n", plugin, version, strings.Join(names, " "))
	return err
}

func checkPackedAssets(list releaseList, expect, version string, stamp manifest) error {
	sums, err := readSums(filepath.Join(expect, sha256sums))
	if err != nil {
		return err
	}
	assets := object(stamp["assets"])
	if stamp["version"] != version || assets == nil {
		return fmt.Errorf("%s does not name the Legion CLI %s and its assets", stampFile, version)
	}
	expected := make(map[string]bool, len(list.targets))
	for _, target := range list.targetOrder {
		platform := target.platform()
		expected[platform] = true
		name := target.archive()
		sum, ok := sums[name]
		if !ok {
			return fmt.Errorf("SHA256SUMS of the Legion CLI %s has no checksum for %s", version, name)
		}
		want := releaseAsset(version, repository(), target, sum)
		entry := object(assets[platform])
		if len(entry) != 2 || entry["url"] != want.URL || entry["sha256"] != want.SHA256 {
			return fmt.Errorf("%s does not name %s of the Legion CLI %s with its checksum", stampFile, name, version)
		}
	}
	for _, platform := range slices.Sorted(maps.Keys(assets)) {
		if !expected[platform] {
			return fmt.Errorf("%s holds an unexpected asset for %s", stampFile, platform)
		}
	}
	return nil
}

func checkPackedPins(packages []string, version string, pins map[string]any) error {
	for _, pin := range packages {
		if pins[pin] != version {
			return fmt.Errorf("package.json does not pin %s at %s", pin, version)
		}
	}
	for _, pin := range slices.Sorted(maps.Keys(pins)) {
		if strings.HasPrefix(pin, cliPinPrefix) && !slices.Contains(packages, pin) {
			return fmt.Errorf("package.json pins unexpected platform package %s", pin)
		}
	}
	return nil
}
