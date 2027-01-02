package release

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

func (a *application) notesCommand() *cobra.Command {
	return a.command("notes ASSETS", "List the programs shipped in the release archives", "legion-cli-release notes: ", 1, a.notes)
}

func (a *application) notes(_ context.Context, args []string) error {
	dir := args[0]
	list, err := a.loadList()
	if err != nil {
		return err
	}
	names := list.names()
	if len(names) == 0 {
		return usage("%s lists no binary", listFile)
	}
	if len(list.targets) == 0 {
		return usage("%s lists no targets", listFile)
	}
	var archives []string
	for _, name := range slices.Sorted(maps.Keys(list.targets)) {
		archive := filepath.Join(dir, list.targets[name].archive())
		info, err := os.Stat(archive)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			archives = append(archives, archive)
		}
	}
	if len(archives) != len(list.targets) {
		return fmt.Errorf("%s holds %d of the %d archives %s names", dir, len(archives), len(list.targets), listFile)
	}
	for _, archive := range archives {
		var shipped []string
		if err := visitArchive(archive, func(name string, h *tar.Header, _ io.Reader) error {
			if path.Dir(name) == "legion-cli/bin" {
				if !regularTarFile(h) {
					return fmt.Errorf("%s: expected a regular archive member at %s", archive, name)
				}
				shipped = append(shipped, path.Base(name))
			}
			return nil
		}); err != nil {
			return err
		}
		slices.Sort(shipped)
		if !slices.Equal(shipped, names) {
			return fmt.Errorf("%s ships %s, and %s lists %s", filepath.Base(archive), strings.Join(shipped, " "), listFile, strings.Join(names, " "))
		}
	}
	var body strings.Builder
	body.WriteString("### Binaries\n\nEach archive of this release holds these programs:\n\n")
	for _, name := range names {
		fmt.Fprintf(&body, "- `%s`\n", name)
	}
	_, err = io.WriteString(a.stdout, body.String())
	return err
}
