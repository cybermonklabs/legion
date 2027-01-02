//go:build testhooks

package rest_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

var updateCodeRenderings = flag.Bool("update-code-renderings", false, "rewrite the files of internal/dispatch/api/testdata/code-renderings/")

func codeRenderingsFile(code apicode.Code) string {
	return strings.NewReplacer(", ", ".", " ", "-", "*", "call").Replace(code.String()) + ".txt"
}

func codeRenderingsBytes(rows map[string]string) []byte {
	var data strings.Builder
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		fmt.Fprintf(&data, "%s\t%s", name, rows[name])
	}
	return []byte(data.String())
}

func writeCodeRenderings(t *testing.T, dir string, rendered map[string]map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if _, kept := rendered[entry.Name()]; !kept {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	for file, rows := range rendered {
		if err := os.WriteFile(filepath.Join(dir, file), codeRenderingsBytes(rows), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func codeRenderingMismatches(t *testing.T, dir string, rendered map[string]map[string]string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var mismatches []string
	held := make(map[string]bool, len(entries))
	for _, entry := range entries {
		held[entry.Name()] = true
		if _, ok := rendered[entry.Name()]; !ok {
			mismatches = append(mismatches, fmt.Sprintf("extra code-renderings file %s, which no code renders", entry.Name()))
		}
	}
	for _, file := range slices.Sorted(maps.Keys(rendered)) {
		if !held[file] {
			mismatches = append(mismatches, fmt.Sprintf("missing code-renderings file %s: run this test with -update-code-renderings to write it", file))
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		if rows := codeRenderingsBytes(rendered[file]); !bytes.Equal(data, rows) {
			mismatches = append(mismatches, fmt.Sprintf("code-renderings file %s changed:\n got %q\nwant %q", file, rows, data))
		}
	}
	return mismatches
}

// TestEachCodeKeepsItsRenderedBytes holds each code to the bytes apirefusal writes it in, in each
// form its versions answer: /api/v1's, the plain /api/v2 form, the /api/v2 RFC 9457 problem and, for a
// code that has a partner, the problem that a route that follows the cases answers.
// The form is given to the writer, so no route's declaration decides which form a row holds.
func TestEachCodeKeepsItsRenderedBytes(t *testing.T) {
	t.Parallel()
	rendered := make(map[string]map[string]string)
	for _, code := range append(apicode.All(), apicode.HookCodes()...) {
		file := codeRenderingsFile(code)
		callStatus := 0
		if code.StatusFromCall() {
			callStatus = http.StatusOK
		}
		_, paired := code.Partner()
		for _, row := range []struct {
			name     string
			answered bool
			form     apirefusal.Form
		}{
			{fmt.Sprintf("v1 %s", code), code.InV1(), apirefusal.V1},
			{fmt.Sprintf("v2 %s", code), code.InV2(), apirefusal.V2},
			{fmt.Sprintf("v2 problem %s", code), code.InV2(), apirefusal.V2Problem},
			{fmt.Sprintf("v2 cases %s", code), paired, refusalform.V2Cases},
		} {
			if !row.answered {
				continue
			}
			if _, exists := rendered[file][row.name]; exists {
				t.Fatalf("duplicate code-rendering row %q", row.name)
			}
			response := httptest.NewRecorder()
			apirefusal.WriteAt(response, httptest.NewRequest(http.MethodGet, "/api/scratch", nil), row.form, code, callStatus, "m")
			headers := response.Result().Header.Clone()
			contentType := headers.Get("Content-Type")
			headers.Del("Content-Type")
			encodedHeaders, err := json.Marshal(headers)
			if err != nil {
				t.Fatal(err)
			}
			if rendered[file] == nil {
				rendered[file] = make(map[string]string)
			}
			rendered[file][row.name] = fmt.Sprintf("%d\t%s\t%s\t%s", response.Code, contentType, encodedHeaders, response.Body.String())
		}
	}

	const dir = "../../testdata/code-renderings"
	if *updateCodeRenderings {
		writeCodeRenderings(t, dir, rendered)
		return
	}
	for _, mismatch := range codeRenderingMismatches(t, dir, rendered) {
		t.Error(mismatch)
	}

	t.Run("a missing file, an extra file and a changed file fail it", func(t *testing.T) {
		scratch := t.TempDir()
		writeCodeRenderings(t, scratch, rendered)
		files := slices.Sorted(maps.Keys(rendered))
		missing, changed := files[0], files[1]
		if err := os.Remove(filepath.Join(scratch, missing)); err != nil {
			t.Fatal(err)
		}
		const extra = "v2-NOT_A_CODE-499.v1-none.txt"
		if err := os.WriteFile(filepath.Join(scratch, extra), []byte("v2 v2 NOT_A_CODE 499, v1 none\t499\tapplication/json\t{}\t{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scratch, changed), append([]byte("x"), codeRenderingsBytes(rendered[changed])...), 0o644); err != nil {
			t.Fatal(err)
		}
		mismatches := codeRenderingMismatches(t, scratch, rendered)
		for _, want := range []string{"extra code-renderings file " + extra, "missing code-renderings file " + missing, "code-renderings file " + changed + " changed"} {
			if !slices.ContainsFunc(mismatches, func(m string) bool { return strings.HasPrefix(m, want) }) {
				t.Errorf("mismatches %q name no %q", mismatches, want)
			}
		}
		if len(mismatches) != 3 {
			t.Errorf("mismatches %q, want the three", mismatches)
		}
	})
}
