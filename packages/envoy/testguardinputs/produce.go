package testguardinputs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func Write(bundle, checkout string, input io.Reader) error {
	root, err := filepath.Abs(checkout)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(bundle, "exports"), 0o755); err != nil {
		return err
	}
	metadata := manifest{Version: 1, ModuleDir: ModuleDir, Patterns: Patterns()}
	decoder := json.NewDecoder(input)
	for {
		var pkg Package
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return fmt.Errorf("decode go list: %w", err)
		}
		if pkg.Module != nil && pkg.Module.Main {
			relative, err := filepath.Rel(root, pkg.Dir)
			if err != nil {
				return fmt.Errorf("source directory of %s: %w", pkg.ImportPath, err)
			}
			if _, err := confinedPath(root, relative); err != nil {
				return fmt.Errorf("source directory of %s: %w", pkg.ImportPath, err)
			}
			pkg.Dir = filepath.ToSlash(relative)
		} else {
			pkg.Dir = ""
		}
		if pkg.Export != "" {
			relative := fmt.Sprintf("exports/%06d.a", len(metadata.Packages))
			if err := copyExport(filepath.Join(bundle, filepath.FromSlash(relative)), pkg.Export); err != nil {
				return fmt.Errorf("copy export of %s: %w", pkg.ImportPath, err)
			}
			pkg.Export = relative
		}
		if !pkg.DepOnly {
			metadata.Selected = append(metadata.Selected, pkg.ImportPath)
		}
		metadata.Packages = append(metadata.Packages, pkg)
	}
	file, err := os.Create(filepath.Join(bundle, "packages.json"))
	if err != nil {
		return err
	}
	encodeErr := json.NewEncoder(file).Encode(metadata)
	closeErr := file.Close()
	if err := errors.Join(encodeErr, closeErr); err != nil {
		return err
	}
	if _, err := Read(root, bundle, Patterns()); err != nil {
		return fmt.Errorf("validate guard input bundle: %w", err)
	}
	return nil
}

func copyExport(destination, source string) error {
	if !filepath.IsAbs(source) || strings.Contains(source, "\n") {
		return fmt.Errorf("export path %q is not an absolute file path", source)
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.Create(destination)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	return errors.Join(copyErr, output.Close())
}
