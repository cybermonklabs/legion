package notes

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
)

type Kind int

const (
	KindOther Kind = iota
	KindFile
	KindSymlink
	KindDirectory
	KindSubmodule
)

func (k Kind) String() string {
	switch k {
	case KindFile:
		return "file"
	case KindSymlink:
		return "symbolic link"
	case KindDirectory:
		return "directory"
	case KindSubmodule:
		return "submodule"
	default:
		return "other entry"
	}
}

func GitKind(objectType, mode string) Kind {
	switch objectType {
	case "blob":
		switch mode {
		case "100644", "100755":
			return KindFile
		case "120000":
			return KindSymlink
		}
		return KindOther
	case "tree":
		return KindDirectory
	case "commit":
		return KindSubmodule
	}
	return KindOther
}

func FileKind(mode fs.FileMode) Kind {
	switch {
	case mode.IsRegular():
		return KindFile
	case mode&fs.ModeSymlink != 0:
		return KindSymlink
	case mode.IsDir():
		return KindDirectory
	}
	return KindOther
}

func IsNote(name string, kind Kind) bool {
	return kind == KindFile && !strings.Contains(name, "/") && strings.HasSuffix(name, ".md")
}

// BlobID is the id of the Git blob that holds content, in a repository of SHA-1 objects.
func BlobID(content string) string {
	object := sha1.New()
	_, _ = fmt.Fprintf(object, "blob %d\x00", len(content))
	_, _ = io.WriteString(object, content)
	return hex.EncodeToString(object.Sum(nil))
}

const MaxFileSize = 1 << 20

var ErrFileTooLarge = errors.New("file too large")

func CheckSize(path string, size int64) error {
	if size > MaxFileSize {
		return fmt.Errorf("%w: %s is %d bytes (limit %d)", ErrFileTooLarge, path, size, MaxFileSize)
	}
	return nil
}

const (
	MaxFiles   = 1000
	MaxSetSize = 16 << 20
)

var ErrSetTooLarge = errors.New("set too large")

func CheckSet(dir string, files int, size int64) error {
	if files > MaxFiles {
		return fmt.Errorf("%w: %s holds %d files (limit %d)", ErrSetTooLarge, dir, files, MaxFiles)
	}
	if size > MaxSetSize {
		return fmt.Errorf("%w: %s holds %d bytes in its files (limit %d)", ErrSetTooLarge, dir, size, MaxSetSize)
	}
	return nil
}
