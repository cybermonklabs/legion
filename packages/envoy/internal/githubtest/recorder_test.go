package githubtest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestServeDumpsEveryAnsweredRequest(t *testing.T) {
	// Not parallel: the dump directory is process-wide.
	dir := t.TempDir()
	t.Setenv("IDENTIFIER_TREE_DUMP_DIR", dir)
	name := t.Name() + "/wire"
	t.Run("wire", func(t *testing.T) {
		server := Serve(t, Spec{Token: "fixture", Handle: func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != "given\rbytes" {
				t.Errorf("handler body = %q, error = %v", body, err)
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, "answer\rbytes")
		}})
		for _, token := range []string{"fixture", "wrong"} {
			req, err := http.NewRequest(http.MethodPost, server.URL+"/a%2Fb?q=one%20two", strings.NewReader("given\rbytes"))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
			response, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
	})
	raw, err := os.ReadFile(filepath.Join(dir, name+".requests.json"))
	if err != nil {
		t.Fatalf("answered requests were not dumped: %v", err)
	}
	var records []struct {
		Method       string      `json:"method"`
		EscapedPath  string      `json:"escaped_path"`
		RawQuery     string      `json:"raw_query"`
		Headers      http.Header `json:"headers"`
		Body         []byte      `json:"body"`
		Status       int         `json:"status"`
		ResponseBody []byte      `json:"response_body"`
	}
	if err := json.Unmarshal(raw, &records); err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("recorded %d requests, want 2", len(records))
	}
	for _, record := range records {
		if record.Method != "POST" || record.EscapedPath != "/a%2Fb" || record.RawQuery != "q=one%20two" || string(record.Body) != "given\rbytes" {
			t.Errorf("request was changed: %+v", record)
		}
	}
	if records[0].Status != 202 || string(records[0].ResponseBody) != "answer\rbytes" || records[1].Status != 401 || !strings.Contains(string(records[1].ResponseBody), "Bad credentials") {
		t.Fatalf("answers were not preserved: %+v", records)
	}
}

// OwnPaths names the own path of each fake the process has served, the one serving and the one
// that has ended alike, and no path no fake drew.
func TestOwnPathsNamesEveryFakeServed(t *testing.T) {
	own := func(base string) string {
		parsed, err := url.Parse(base)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimPrefix(parsed.Path, "/")
	}
	serving := own(Server(t, Spec{Handle: func(http.ResponseWriter, *http.Request) {}}))
	var ended string
	t.Run("a fake that ends", func(t *testing.T) {
		ended = own(Server(t, Spec{Handle: func(http.ResponseWriter, *http.Request) {}}))
	})
	paths := OwnPaths()
	for _, want := range []string{serving, ended} {
		if !slices.Contains(paths, want) {
			t.Errorf("OwnPaths() = %q lacks the own path %q", paths, want)
		}
	}
	if slices.Contains(paths, "graphql") || !slices.IsSorted(paths) {
		t.Errorf("OwnPaths() = %q must hold own paths alone, in order", paths)
	}
}
