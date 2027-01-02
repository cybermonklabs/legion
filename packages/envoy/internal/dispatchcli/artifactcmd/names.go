package artifactcmd

import (
	"regexp"
	"strings"
)

var extensionPattern = regexp.MustCompile(`^[\p{L}\p{M}\p{N}_+-]{1,32}$`)

func uploadStoredName(name string) string { return strings.TrimSpace(name) }

func uploadExtensionOf(name string) (string, bool) {
	trimmed := uploadStoredName(name)
	end := len(trimmed)
	for end > 0 {
		dot := strings.LastIndexByte(trimmed[:end], '.')
		if dot < 0 || dot+1 == end {
			return "", false
		}
		at := dot + 1
		for at < end && trimmed[at] >= '0' && trimmed[at] <= '9' {
			at++
		}
		if at < end {
			part := trimmed[dot+1 : end]
			if extensionPattern.MatchString(part) {
				return part, true
			}
			return "", false
		}
		end = dot
	}
	return "", false
}

const (
	typeMarkdown = "markdown"
	typeName     = "name"
	typePath     = "path"
)

func uploadTypeFrom(name string) string {
	extension, ok := uploadExtensionOf(name)
	switch {
	case !ok:
		return typePath
	case markdownExtension(extension):
		return typeMarkdown
	}
	return typeName
}

func pathKeepsBytesOf(name string) bool { return uploadTypeFrom(name) != typeMarkdown }

func markdownExtension(extension string) bool {
	lower := []byte(extension)
	for i, c := range lower {
		if c >= 'A' && c <= 'Z' {
			lower[i] = c + 'a' - 'A'
		}
	}
	return string(lower) == "md" || string(lower) == "markdown"
}
