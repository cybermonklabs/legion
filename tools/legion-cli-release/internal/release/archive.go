package release

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const sha256sums = "SHA256SUMS"

var checksumRow = regexp.MustCompile(`^([a-f0-9]{64}) [ *](.+)$`)

func readSums(file string) (map[string]string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	sums := make(map[string]string)
	for i, row := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if len(data) == 0 {
			break
		}
		row = strings.TrimSuffix(row, "\r")
		match := checksumRow.FindStringSubmatch(row)
		if match == nil || checkPathElement("asset name", match[2]) != nil {
			return nil, fmt.Errorf("%s:%d has a malformed SHA-256 row: %q", file, i+1, row)
		}
		name := match[2]
		if _, exists := sums[name]; exists {
			return nil, fmt.Errorf("%s gives no single sha256 for %s", file, name)
		}
		sums[name] = match[1]
	}
	return sums, nil
}

func checksum(file string) (string, error) {
	input, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer input.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, input); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func visitArchive(file string, visit func(string, *tar.Header, io.Reader) error) error {
	input, err := os.Open(file)
	if err != nil {
		return err
	}
	defer input.Close()
	zip, err := gzip.NewReader(input)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	defer zip.Close()
	archive := tar.NewReader(zip)
	seen := make(map[string]bool)
	for {
		h, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		name := path.Clean(h.Name)
		if h.Typeflag == tar.TypeDir && name == "." {
			continue
		}
		if !filepath.IsLocal(name) || name == "." || strings.Contains(h.Name, "\\") || slices.Contains(strings.Split(h.Name, "/"), "..") {
			return fmt.Errorf("%s: invalid archive path %q", file, h.Name)
		}
		if seen[name] {
			return fmt.Errorf("%s: duplicate archive entry %s", file, name)
		}
		seen[name] = true
		if err := visit(name, h, archive); err != nil {
			return err
		}
	}
	if _, err := io.Copy(io.Discard, zip); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

func regularTarFile(h *tar.Header) bool {
	return h.Typeflag == tar.TypeReg || h.Typeflag == tar.TypeRegA
}

func extractArchive(file, dir, top string) error {
	return visitArchive(file, func(name string, h *tar.Header, contents io.Reader) error {
		if name != top && !strings.HasPrefix(name, top+"/") {
			return fmt.Errorf("%s: invalid archive path %q", file, h.Name)
		}
		dest := filepath.Join(dir, name)
		if h.Typeflag == tar.TypeDir {
			return os.MkdirAll(dest, 0o755)
		}
		if !regularTarFile(h) || name == top {
			return fmt.Errorf("%s: expected a regular archive member at %s", file, name)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if err := copyToFile(dest, contents, h.FileInfo().Mode().Perm()); err != nil {
			return err
		}
		return os.Chmod(dest, h.FileInfo().Mode().Perm())
	})
}

func copyToFile(file string, source io.Reader, mode fs.FileMode) error {
	output, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(output, source)
	return errors.Join(err, output.Close())
}

func copyFile(source, dest string, mode fs.FileMode) error {
	f, err := os.Open(source)
	if err != nil {
		return err
	}
	defer f.Close()
	return copyToFile(dest, f, mode)
}

func writeReleaseArchive(file, pkg string, names []string, notices bool) (err error) {
	out, err := os.Create(file)
	if err != nil {
		return err
	}
	zip := gzip.NewWriter(out)
	archive := tar.NewWriter(zip)
	defer func() { err = errors.Join(err, archive.Close(), zip.Close(), out.Close()) }()
	for _, dir := range []string{"legion-cli/", "legion-cli/bin/"} {
		if dir == "legion-cli/bin/" && notices {
			if err := writeReleaseMember(archive, pkg, "THIRD_PARTY_NOTICES", 0o644); err != nil {
				return err
			}
		}
		if err := archive.WriteHeader(&tar.Header{Name: dir, Mode: 0o755, Typeflag: tar.TypeDir, Format: tar.FormatUSTAR, ModTime: time.Unix(0, 0)}); err != nil {
			return err
		}
	}
	for _, name := range names {
		if err := writeReleaseMember(archive, pkg, "bin/"+name, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func writeReleaseMember(archive *tar.Writer, pkg, name string, mode int64) error {
	file, err := os.Open(filepath.Join(pkg, name))
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	h := &tar.Header{Name: "legion-cli/" + name, Mode: mode, Size: info.Size(), Format: tar.FormatUSTAR, ModTime: time.Unix(0, 0)}
	if err := archive.WriteHeader(h); err != nil {
		return err
	}
	_, err = io.Copy(archive, file)
	return err
}
