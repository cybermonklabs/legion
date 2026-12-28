package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCopyMetaRefusesAFileThatIsNotAJSONObject(t *testing.T) {
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("fixture-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, contents string }{
		{"array", `[{"namespace":"example"}]`},
		{"null", `null`},
		{"string", `"example"`},
		{"truncated", `{"namespace":`},
		{"empty", ``},
		{"two objects", `{"a":1} {"b":2}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "copy.json")
			out := filepath.Join(dir, "step")
			if err := os.WriteFile(path, []byte(tc.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := readCopyMeta(path); err == nil || !strings.Contains(err.Error(), path) {
				t.Errorf("copy metadata containing %q: error %v, want a refusal naming %s", tc.contents, err, path)
			}
			err := runLoad([]string{"-allow-foreign", "-url", "http://127.0.0.1:1", "-listener", "http://127.0.0.1:1", "-nats", "nats://127.0.0.1:1",
				"-nats-mon", "http://127.0.0.1:1", "-pprof", "http://127.0.0.1:1", "-pg", "postgres://postgres@127.0.0.1:1/dispatch",
				"-token-file", tokenFile, "-listener-token-file", tokenFile, "-events", "0", "-sessions", "1", "-requests", "0", "-out", out, "-copy-meta", path})
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Errorf("loadgen run with %q: error %v, want a refusal naming %s", tc.contents, err, path)
			}
			if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("step directory after metadata refusal: %v, want no directory", err)
			}
		})
	}
	path := filepath.Join(t.TempDir(), "absent.json")
	if _, err := readCopyMeta(path); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), path) {
		t.Errorf("missing copy metadata: error %v, want file not found naming %s", err, path)
	}
}

func TestCopyMetaIsRecordedUnderCopy(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOADTEST_ROOT", dir)
	path := filepath.Join(dir, "copy.json")
	if err := os.WriteFile(path, []byte(`{"namespace":"example","images":{"dispatch":"fixture"},"nodes":[1,2]}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	copyMeta, err := readCopyMeta(path)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"namespace": "example", "images": map[string]any{"dispatch": "fixture"}, "nodes": []any{float64(1), float64(2)}}
	params := url.Values{"host": {t.TempDir()}, "sslmode": {"disable"}}
	for _, in := range []json.RawMessage{copyMeta, nil} {
		meta := collectMeta(t.Context(), runConfig{boxBusyBefore: 0, copyMeta: in,
			ep: endpoints{pg: "postgres:///dispatch?" + params.Encode()}}, log.New(io.Discard, "", 0))
		b, err := json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(b, &fields); err != nil {
			t.Fatal(err)
		}
		got, present := fields["copy"]
		if in == nil {
			if present {
				t.Errorf("copy without -copy-meta = %+v, want no field", got)
			}
		} else if !present || !reflect.DeepEqual(got, want) {
			t.Errorf("copy = %+v, want %+v", got, want)
		}
	}
}
