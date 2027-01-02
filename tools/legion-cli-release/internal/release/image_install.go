package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

func (a *application) imageInstallCommand() *cobra.Command {
	return a.command("image-install ASSETS OUT", "Install the platform package into the worker image", "legion-cli: ", 2, a.imageInstall)
}

func (a *application) imageInstall(ctx context.Context, args []string) error {
	assets, out := args[0], args[1]
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	list, err := a.loadList()
	if err != nil {
		return err
	}
	names := list.names()
	if len(names) == 0 {
		return nil
	}
	arch, err := requiredEnv("TARGETARCH")
	if err != nil {
		return err
	}
	platform, ok := parseTarget("linux/" + arch)
	if !ok {
		return usage("invalid TARGETARCH %q", arch)
	}
	version := os.Getenv("LEGION_CLI_VERSION")
	if version != "" {
		if err := checkPathElement("version", version); err != nil {
			return err
		}
	}
	work, err := os.MkdirTemp(out, ".legion-cli.")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	var source string
	sums := filepath.Join(assets, sha256sums)
	if _, err := os.Stat(sums); err == nil {
		if version == "" {
			return fmt.Errorf("%s holds released assets, so LEGION_CLI_VERSION must name their version", assets)
		}
		if err := unpackImagePackage(assets, work, platform, version); err != nil {
			return err
		}
		source = filepath.Join(work, "package")
	} else if errors.Is(err, os.ErrNotExist) {
		if version != "" {
			return fmt.Errorf("LEGION_CLI_VERSION is %s, so pass that release's assets as the build context legion-cli-assets: an image builds the Legion CLI from source only unstamped", version)
		}
		if err := a.build(ctx, list, buildOptions{out: work, targets: []string{platform.String()}, noNotices: true, noPack: true}); err != nil {
			return err
		}
		source = filepath.Join(work, "npm", platform.pkg())
	} else {
		return err
	}
	if err := list.refuseUnlisted(filepath.Join(source, "bin"), platform.pkg()); err != nil {
		return err
	}
	var onPath []string
	for _, name := range names {
		if !executable(filepath.Join(source, "bin", name)) {
			return fmt.Errorf("%s holds no executable bin/%s", platform.pkg(), name)
		}
		if *list.binaries[name].Image {
			onPath = append(onPath, name)
		}
	}
	stagingBin := filepath.Join(work, "path")
	if len(onPath) > 0 {
		if err := os.Mkdir(stagingBin, 0o755); err != nil {
			return err
		}
	}
	for _, name := range onPath {
		bin := filepath.Join(source, "bin", name)
		info, err := os.Stat(bin)
		if err != nil {
			return err
		}
		temp := filepath.Join(stagingBin, name)
		if err := copyFile(bin, temp, info.Mode().Perm()); err != nil {
			return err
		}
		if err := os.Chmod(temp, info.Mode().Perm()); err != nil {
			return err
		}
	}
	dest := filepath.Join(out, "node_modules", "@sjawhar", platform.pkg())
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := replaceOutputDir(source, dest); err != nil {
		return err
	}
	for _, name := range onPath {
		if err := os.MkdirAll(filepath.Join(out, "bin"), 0o755); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(stagingBin, name), filepath.Join(out, "bin", name)); err != nil {
			return err
		}
	}
	return nil
}

func unpackImagePackage(assets, work string, platform target, version string) error {
	name := platform.npmArchive(version)
	sumsFile := filepath.Join(assets, sha256sums)
	sums, err := readSums(sumsFile)
	if err != nil {
		return err
	}
	expected, ok := sums[name]
	if !ok {
		return fmt.Errorf("%s gives no single sha256 for %s", sumsFile, name)
	}
	packageFile := filepath.Join(assets, name)
	info, err := os.Lstat(packageFile)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("%s holds no %s", assets, name)
	}
	local := filepath.Join(work, name)
	if err := copyFile(packageFile, local, 0o644); err != nil {
		return err
	}
	actual, err := checksum(local)
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("%s has sha256 %s, and %s gives %s", name, actual, sumsFile, expected)
	}
	if err := extractArchive(local, work, "package"); err != nil {
		return err
	}
	meta, err := readJSON[struct {
		Name    any `json:"name"`
		Version any `json:"version"`
	}](filepath.Join(work, "package/package.json"))
	if err != nil {
		return err
	}
	want := "@sjawhar/" + platform.pkg()
	if meta.Name != want || meta.Version != version {
		identity, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		return fmt.Errorf("%s holds %s, not %s %s", name, identity, want, version)
	}
	return nil
}
