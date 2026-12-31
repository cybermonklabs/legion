package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	naming "golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"
)

// sums says which of the go.mod files that a go.sum names are others in the module cache than it says. The go command reads them to choose
// the version of each module, and refuses to build anything where one of them is another. So an edit of one leaves no binary at all, and
// never makes another one. One that is not there counts for nothing: the go command fetches it.
//
// No build is looked at again for them once it has ended, as the go command has looked itself.
func sums(root, name, modules string) full {
	rests, answer := []question{{kind: "file", of: name}}, []string{}
	text, err := os.ReadFile(under(root, name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		answer = append(answer, "it can't be read")
	}
	for line := range strings.Lines(string(text)) {
		// Such as "example.com/other v1.0.0/go.mod h1:…=".
		words := strings.Fields(line)
		if len(words) != 3 {
			continue
		}
		version, isMod := strings.CutSuffix(words[1], "/go.mod")
		path, err := naming.EscapePath(words[0])
		escaped, versionErr := naming.EscapeVersion(version)
		if !isMod || errors.Join(err, versionErr) != nil {
			continue
		}
		file := filepath.Join(modules, "cache", "download", filepath.FromSlash(path), "@v", escaped+".mod")
		rests = append(rests, question{kind: "file", of: within(root, file)})
		sum, err := dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) { return os.Open(file) })
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			answer = append(answer, fmt.Sprintf("the go.mod of %s %s can't be read", words[0], version))
		case sum != words[2]:
			answer = append(answer, fmt.Sprintf("the go.mod of %s %s is %s", words[0], version, sum))
		}
	}
	return full{Answer: strings.Join(append([]string{"the module cache is as it says"}, answer...), ", but "), RestsOn: rests, Complete: true}
}
