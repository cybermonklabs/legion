package citoolsproof

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// PayloadRow is the source contract needed to stage and route one manifest row.
// Callers decode the real manifest with the standard YAML parser before supplying rows.
type PayloadRow struct {
	Name          string `json:"name"`
	Version       string `json:"version"`
	Digest        string `json:"digest"`
	PrimarySource string `json:"primary_source"`
	Primary       string `json:"primary"`
	PrimaryDigest string `json:"primary_digest"`
	PrimaryMember string `json:"primary_member"`
	SecondSource  string `json:"second_source"`
	SecondURL     string `json:"second_url"`
	SecondMember  string `json:"second_member"`
	MirrorFrom    string `json:"mirror_from"`
	NPMPackage    string `json:"npm_package"`
	NPMMember     string `json:"npm_member"`
}

// VerifiedPayloadProvider returns a regular file containing verified source bytes.
// For PrimaryMember rows it returns the primary archive, not a separately fetched
// member. For every other row it returns the bytes pinned by Digest. The provider
// retains ownership of its file and leaves it unchanged once staged: staging hard-links
// it where it can, so the staged file may share the fetched file's inode, copies it
// where it cannot, and rechecks the digest.
type VerifiedPayloadProvider func(context.Context, PayloadRow) (string, error)

// PayloadTree holds immutable payload files and their routing contracts. Build
// writes payload.json so a separate origin process needs no manifest parser.
type PayloadTree struct {
	Directory string
	Rows      []PayloadRow
}

// PayloadFile describes actual staged bytes, rather than their source declaration.
type PayloadFile struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

func payloadName(address string) string {
	if address == "" {
		return ""
	}
	return address[strings.LastIndexByte(address, '/')+1:]
}

// payloadNPMName is the tarball name an npm registry serves an npm row's version under.
func payloadNPMName(row PayloadRow) string {
	return path.Base(row.NPMPackage) + "-" + row.Version + ".tgz"
}

func payloadRoute(source string) (string, error) {
	switch source {
	case "github-release":
		return "/github/", nil
	case "ghcr-mirror":
		return "/ghcr/", nil
	case "npm":
		return "/npm/", nil
	case "pypi", "pulumi-releases", "helm-releases":
		return "/url/", nil
	default:
		return "", fmt.Errorf("no payload route for source %q", source)
	}
}

func payloadNames(row PayloadRow) ([]string, error) {
	if _, err := payloadRoute(row.SecondSource); err != nil {
		return nil, fmt.Errorf("%s: %w", row.Name, err)
	}
	names := []string{payloadName(row.Primary)}
	switch row.SecondSource {
	case "ghcr-mirror":
		names = append(names, payloadName(row.MirrorFrom), "sha256:"+row.Digest)
	case "npm":
		names = append(names, payloadNPMName(row))
	default:
		names = append(names, payloadName(row.SecondURL))
	}
	var unique []string
	for _, name := range names {
		if name == "" {
			continue
		}
		if name == "." || name == ".." || filepath.Base(name) != name {
			return nil, fmt.Errorf("%s: invalid payload name %q", row.Name, name)
		}
		if !slices.Contains(unique, name) {
			unique = append(unique, name)
		}
	}
	return unique, nil
}

// BuildPayloadTree stages all names served for rows, preserving raw archives and
// packing npm tarballs and wheels around pinned member bytes. dir must be empty.
// A failure leaves no payload.json, so OpenPayloadTree cannot accept a partial tree.
func BuildPayloadTree(ctx context.Context, dir string, rows []PayloadRow, provider VerifiedPayloadProvider) (*PayloadTree, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if len(entries) != 0 {
		return nil, fmt.Errorf("payload directory %s is not empty", dir)
	}
	tree := &PayloadTree{Directory: dir, Rows: append([]PayloadRow(nil), rows...)}
	seen := make(map[string]bool)
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if row.Name == "" || seen[row.Name] {
			return nil, fmt.Errorf("empty or repeated payload row %q", row.Name)
		}
		seen[row.Name] = true
		names, err := payloadNames(row)
		if err != nil {
			return nil, err
		}
		source, err := provider(ctx, row)
		if err != nil {
			return nil, fmt.Errorf("%s: source bytes: %w", row.Name, err)
		}
		staged, err := os.CreateTemp(dir, ".source-")
		if err != nil {
			return nil, err
		}
		stagedPath := staged.Name()
		err = payloadStageSource(source, staged)
		closeErr := staged.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", row.Name, err)
		}
		pinned := stagedPath
		if row.PrimaryMember != "" {
			if err := payloadVerify(stagedPath, row.PrimaryDigest); err != nil {
				return nil, fmt.Errorf("%s: primary archive: %w", row.Name, err)
			}
			primary := filepath.Join(dir, payloadName(row.Primary))
			if err := os.Link(stagedPath, primary); err != nil {
				return nil, err
			}
			taken, mode, err := payloadOpenMember(primary, row.PrimaryMember)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", row.Name, err)
			}
			member, err := os.CreateTemp(dir, ".member-")
			if err != nil {
				taken.Close()
				return nil, err
			}
			pinned = member.Name()
			_, err = io.Copy(member, taken)
			readClose := taken.Close()
			if err == nil {
				err = readClose
			}
			closeErr := member.Close()
			if err == nil {
				err = closeErr
			}
			if err != nil {
				return nil, err
			}
			if err := os.Chmod(pinned, mode.Perm()); err != nil {
				return nil, err
			}
		}
		if err := payloadVerify(pinned, row.Digest); err != nil {
			return nil, fmt.Errorf("%s: pinned bytes: %w", row.Name, err)
		}
		for _, name := range names {
			if row.PrimaryMember != "" && name == payloadName(row.Primary) {
				continue
			}
			dest := filepath.Join(dir, name)
			switch {
			case strings.HasSuffix(name, ".tgz") && row.SecondSource == "npm":
				err = payloadPack(pinned, dest, row.NPMMember, false)
				if err == nil {
					err = payloadPackedBack(dest, row.NPMMember, row.Digest)
				}
			case row.SecondMember != "" && (strings.HasSuffix(name, ".whl") || strings.HasSuffix(name, ".zip")):
				err = payloadPack(pinned, dest, row.SecondMember, true)
				if err == nil {
					err = payloadPackedBack(dest, row.SecondMember, row.Digest)
				}
			default:
				err = os.Link(pinned, dest)
			}
			if err != nil {
				return nil, fmt.Errorf("%s: stage %s: %w", row.Name, name, err)
			}
		}
		if pinned != stagedPath {
			if err := os.Remove(pinned); err != nil {
				return nil, err
			}
		}
		if err := os.Remove(stagedPath); err != nil {
			return nil, err
		}
	}
	data, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "payload.json"), append(data, '\n'), 0o600); err != nil {
		return nil, err
	}
	return tree, nil
}

// payloadStageSource puts the bytes of the regular file at source in dest, with source's
// permission bits. Where it can, it replaces dest's name with a hard link to source, so
// staging writes no byte a second time; elsewhere it copies the bytes into dest.
func payloadStageSource(source string, dest *os.File) error {
	file, err := os.Open(source)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("source %s is not a regular file", source)
	}
	if linked, err := payloadLinkSource(source, info, dest.Name()); linked || err != nil {
		return err
	}
	if _, err := io.Copy(dest, file); err != nil {
		return err
	}
	return dest.Chmod(info.Mode().Perm())
}

// payloadLinkSource replaces staged with a hard link to source and reports whether it did.
// It links only the regular file info describes, never a symlink to it, and never a file
// with a setuid, setgid or sticky bit: a copy drops those bits, and clearing them on the
// shared inode would change the provider's file. Its error is a link it made and could not
// remove.
func payloadLinkSource(source string, info os.FileInfo, staged string) (bool, error) {
	if info.Mode() != info.Mode().Perm() {
		return false, nil
	}
	link := staged + ".link"
	if err := os.Link(source, link); err != nil {
		return false, nil
	}
	if linked, err := os.Lstat(link); err == nil && os.SameFile(info, linked) && os.Rename(link, staged) == nil {
		return true, nil
	}
	return false, os.Remove(link)
}

func payloadVerify(file, digest string) error {
	if !obsDigest.MatchString(digest) {
		return fmt.Errorf("invalid sha256 %q", digest)
	}
	held, err := os.Open(file)
	if err != nil {
		return err
	}
	defer held.Close()
	got, _, err := regSHAReader(held)
	if err != nil {
		return err
	}
	if got != digest {
		return fmt.Errorf("%s sha256 %s is not pinned %s", file, got, digest)
	}
	return nil
}

// OpenPayloadTree reads the routing metadata BuildPayloadTree wrote.
func OpenPayloadTree(dir string) (*PayloadTree, error) {
	data, err := os.ReadFile(filepath.Join(dir, "payload.json"))
	if err != nil {
		return nil, err
	}
	var rows []PayloadRow
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, err
	}
	for _, row := range rows {
		if _, err := payloadNames(row); err != nil {
			return nil, err
		}
	}
	return &PayloadTree{Directory: dir, Rows: rows}, nil
}

// Names lists staged payload names, sizes and sha256s in lexical name order.
func (tree *PayloadTree) Names() ([]PayloadFile, error) {
	names := make(map[string]bool)
	for _, row := range tree.Rows {
		held, err := payloadNames(row)
		if err != nil {
			return nil, err
		}
		for _, name := range held {
			names[name] = true
		}
	}
	var result []PayloadFile
	for name := range names {
		file, err := os.Open(filepath.Join(tree.Directory, name))
		if err != nil {
			return nil, err
		}
		digest, size, err := regSHAReader(file)
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			return nil, err
		}
		result = append(result, PayloadFile{Name: name, Bytes: size, SHA256: digest})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

// PayloadPath returns the standalone pinned bytes of a ghcr-mirror row. Other
// second sources serve wrappers, not standalone pinned files, and are refused.
func (tree *PayloadTree) PayloadPath(row string) (string, error) {
	for _, held := range tree.Rows {
		if held.Name == row {
			if held.SecondSource != "ghcr-mirror" {
				return "", fmt.Errorf("%s has no standalone pinned payload: second source is %s", row, held.SecondSource)
			}
			return filepath.Join(tree.Directory, "sha256:"+held.Digest), nil
		}
	}
	return "", fmt.Errorf("unknown payload row %q", row)
}

// FlipLastByte changes exactly the final byte of a nonempty regular file and
// returns its new sha256. It is intended for a caller-owned copy of a cached object.
func FlipLastByte(file string) (string, error) {
	held, err := os.OpenFile(file, os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	defer held.Close()
	info, err := held.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", fmt.Errorf("%s has no final regular-file byte", file)
	}
	var last [1]byte
	if _, err := held.ReadAt(last[:], info.Size()-1); err != nil {
		return "", err
	}
	last[0] ^= 1
	if _, err := held.WriteAt(last[:], info.Size()-1); err != nil {
		return "", err
	}
	if _, err := held.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	digest, _, err := regSHAReader(held)
	return digest, err
}
