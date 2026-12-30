package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// plantedLogin is a login that the tests give the copy, the mix and the servers' lines, and then look for.
const plantedLogin = "made.up.person@example.com"

func holdNoLogin(t *testing.T, dir string) {
	t.Helper()
	short, _, _ := strings.Cut(plantedLogin, "@")
	files := 0
	if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".gz") {
			packed, err := gzip.NewReader(bytes.NewReader(text))
			if err != nil {
				return err
			}
			if text, err = io.ReadAll(packed); err != nil {
				return err
			}
		}
		files++
		if at := bytes.Index(text, []byte(short)); at >= 0 {
			t.Errorf("%s holds a login: %.300q", path, text[max(0, at-150):min(len(text), at+150)])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Errorf("%s holds no file, so it shows nothing", dir)
	}
}
