package textreaders

import (
	"errors"
	"fmt"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// moduleRoot is the module's directory, as the files of the pass of the census's own package
// place it.
func moduleRoot(pass *analysis.Pass) (string, error) {
	for _, file := range pass.Files {
		directory := filepath.ToSlash(filepath.Dir(pass.Fset.PositionFor(file.Package, false).Filename))
		if base, ok := strings.CutSuffix(directory, "/"+censusPackage); ok {
			return filepath.FromSlash(base), nil
		}
	}
	return "", fmt.Errorf("textreaders: no file of %s is in a directory %s of the module, so the module's directory is unknown", pass.Pkg.Path(), censusPackage)
}

// reportGone reports, in the pass of the census's own package, each entry of readers whose file is
// not under root, the module's directory: no pass reads a file that is gone, nor a directory that
// is.
func reportGone(pass *analysis.Pass, root string, readers map[string]map[string]Entry) error {
	for _, file := range slices.Sorted(maps.Keys(readers)) {
		gone, err := goneFrom(root, file)
		if err != nil {
			return fmt.Errorf("textreaders: %s, an entry of textreaders.TextReaders: %w", file, err)
		}
		if gone {
			report.Absence(pass, token.NoPos, "%s is an entry of textreaders.TextReaders, and the module holds no such file, so it admits nothing: "+
				"delete it, or name the file that holds the read now", file)
		}
	}
	return nil
}

// reportGoneWriters reports, in the pass of the census's own package, each writer of messages that
// is no file or directory under root, the module's directory, which no pass reads.
func reportGoneWriters(pass *analysis.Pass, root string, messages []Message) error {
	for _, message := range messages {
		for _, writer := range message.Writers {
			gone, err := goneFrom(root, writer)
			if err != nil {
				return fmt.Errorf("textreaders: %s, a writer messages.txt names: %w", writer, err)
			}
			if gone {
				report.Absence(pass, token.NoPos, "messages.txt names %s as a writer of %q, and the module holds no such file or directory: "+
					"name the files that write the message now, or delete its line", writer, message.Text)
			}
		}
	}
	return nil
}

// goneFrom reports whether within, a path within the module whose directory is root, is gone.
func goneFrom(root, within string) (bool, error) {
	_, err := os.Stat(filepath.Join(root, filepath.FromSlash(within)))
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	return false, err
}

// reportStale reports each of entries, file's census, that admits fewer raw reads of file than its
// count, or none: counts are the places of each text over a raw read's key in file.
func reportStale(reportf reporter, file heldFile, entries map[string]Entry, counts map[string]int) {
	for _, text := range slices.Sorted(maps.Keys(entries)) {
		switch count, entry := counts[text], entries[text]; {
		case count == 0:
			reportf(file.syntax.Package, "%s's entry %q of textreaders.TextReaders admits no raw read of the server's text form, so it says nothing: "+
				"delete it, or name the text the read holds now", file.path, text)
		case count < entry.Reads:
			reportf(file.syntax.Package, "%s's entry %q of textreaders.TextReaders counts %d raw reads of the server's text form, and the file holds %d: "+
				"make its count %d", file.path, text, entry.Reads, count, count)
		}
	}
}

// reportSilentWriters reports each writer of one of messages that the pass of the package at
// within reads, a non-test file of it or its directory, whose string values hold no text of the
// message. values are the string values of each file held, by path.
func reportSilentWriters(pass *analysis.Pass, messages []Message, within string, held []heldFile, values map[string][]string) {
	external := strings.HasSuffix(pass.Pkg.Path(), "_test")
	for _, message := range messages {
		for _, writer := range message.Writers {
			var files []heldFile
			for _, file := range held {
				if file.path == writer || writer == within && !external && path.Dir(file.path) == within && !strings.HasSuffix(file.path, "_test.go") {
					files = append(files, file)
				}
			}
			if len(files) == 0 {
				continue
			}
			writes := slices.ContainsFunc(files, func(file heldFile) bool {
				return slices.ContainsFunc(values[file.path], func(value string) bool { return strings.Contains(value, message.Text) })
			})
			if !writes {
				report.Absence(pass, files[0].syntax.Package, "messages.txt names %s as a writer of %q, and it holds no string with that text: "+
					"name the files that write the message now, or delete its line", writer, message.Text)
			}
		}
	}
}
