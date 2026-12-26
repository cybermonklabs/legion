package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

const coverageJSON = `{"identity":"azure:stub.invalid/embed-v-4-0","place":"azure","model":"embed-v-4-0",
 "total":{"items":10,"current":7,"lacking":3,"failed":0,"oldest_lacking_seconds":42},
 "kinds":{"issue":{"items":4,"current":4,"lacking":0,"failed":0,"oldest_lacking_seconds":null},
  "document_block":{"items":2,"current":1,"lacking":1,"failed":0,"oldest_lacking_seconds":42},
  "comment_block":{"items":2,"current":1,"lacking":1,"failed":0,"oldest_lacking_seconds":12},
  "ask_part":{"items":1,"current":0,"lacking":1,"failed":0,"oldest_lacking_seconds":5},
  "message_block":{"items":1,"current":1,"lacking":0,"failed":0,"oldest_lacking_seconds":null}}}`

func TestDispatchCoverageReadsTheReportAndReportsWhatItCannotRead(t *testing.T) {
	t.Parallel()

	status, body := http.StatusOK, coverageJSON
	var path, authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, authorization = r.URL.Path, r.Header.Get("Authorization")
		w.WriteHeader(status)
		if _, err := fmt.Fprint(w, body); err != nil {
			t.Errorf("write coverage response: %v", err)
		}
	}))
	defer server.Close()
	reader := dispatchCoverage{a: newAPI(server.URL, "agent-token", 2)}

	coverage, err := reader.readCoverage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if path != "/api/v1/search/coverage" || authorization != "Bearer agent-token" {
		t.Errorf("read %s as %q, want /api/v1/search/coverage with the agent bearer", path, authorization)
	}
	if coverage.Identity == nil || *coverage.Identity != "azure:stub.invalid/embed-v-4-0" {
		t.Errorf("read identity %v, want the body's", coverage.Identity)
	}
	if lacking := coverageLacking(coverage.Kinds); lacking != "document_block 1 (oldest 42 s), comment_block 1 (oldest 12 s), ask_part 1 (oldest 5 s)" {
		t.Errorf("the body's lacking kinds read %q", lacking)
	}
	for _, kind := range []struct {
		name                    string
		got                     searchCoverageCounts
		items, current, lacking int64
		oldest                  int64
	}{
		{"total", coverage.Total, 10, 7, 3, 42},
		{"issue", coverage.Kinds.Issue, 4, 4, 0, 0},
		{"document_block", coverage.Kinds.DocumentBlock, 2, 1, 1, 42},
		{"comment_block", coverage.Kinds.CommentBlock, 2, 1, 1, 12},
		{"message_block", coverage.Kinds.MessageBlock, 1, 1, 0, 0},
		{"ask_part", coverage.Kinds.AskPart, 1, 0, 1, 5},
	} {
		if kind.got.Items != kind.items || kind.got.Current != kind.current || kind.got.Lacking != kind.lacking || kind.got.Failed != 0 {
			t.Errorf("%s counts %+v, want %d items, %d current, %d lacking and none failed", kind.name, kind.got, kind.items, kind.current, kind.lacking)
		}
		oldest := kind.got.OldestLackingSeconds
		if kind.oldest == 0 && oldest != nil || kind.oldest != 0 && (oldest == nil || *oldest != kind.oldest) {
			t.Errorf("%s oldest wait %v, want %d s (null when zero)", kind.name, oldest, kind.oldest)
		}
	}

	status, body = http.StatusServiceUnavailable, "upstream connect error"
	if _, err := reader.readCoverage(t.Context()); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Errorf("error %v, want the 503 named", err)
	}
	status, body = http.StatusOK, "<html>a proxy's page</html>"
	if _, err := reader.readCoverage(t.Context()); err == nil || !strings.Contains(err.Error(), "invalid character") {
		t.Errorf("error %v, want the body that does not decode named", err)
	}
}

func seedFinishResolve(t *testing.T, args ...string) (seedFinishFlags, error) {
	t.Helper()
	fs := flag.NewFlagSet("seed-finish", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var f seedFinishFlags
	f.register(fs)
	if err := parseArgs(fs, args); err != nil {
		return f, err
	}
	return f, f.resolve()
}

func TestSeedFinishReadsItsCredentialsFromFiles(t *testing.T) {
	const (
		pg          = "postgres://dispatch:pg-secret@10.139.0.3:5432/dispatch?sslmode=require"
		token       = "dispatch-agent-token"
		dispatchURL = "http://10.138.0.21:8766"
	)
	pgFile := credentialFileAt(t, "pg-url", pg+"\n")
	tokenFile := credentialFileAt(t, "dispatch-token", token+" \t\n")
	bothFiles := func() []string {
		return []string{"-pg-file", pgFile, "-url", dispatchURL, "-token-file", tokenFile}
	}
	given := func(replace, with string) []string {
		args := bothFiles()
		for i, a := range args {
			if a == replace {
				args[i] = with
			}
		}
		return args
	}

	f, err := seedFinishResolve(t, bothFiles()...)
	if err != nil {
		t.Fatalf("seed-finish given both its credentials as files was refused: %v", err)
	}
	if f.pg != pg || f.token != token {
		t.Errorf("-pg is %q and -token %q, want each its file's content with the trailing white space trimmed",
			redactPG(f.pg), f.token)
	}

	_, err = seedFinishResolve(t, append(bothFiles(), "-pg", "postgres://dispatch@10.139.0.3:5432/dispatch")...)
	var both *bothCredentialFormsError
	if !errors.As(err, &both) || both.Flag != "-pg" || both.FileFlag != "-pg-file" {
		t.Errorf("-pg given with -pg-file too: refusal %v, want one naming the two forms", err)
	}
	const fileSecret = "file-secret-4c2e"
	unparsed := "host=10.139.0.3 user=dispatch password = '" + fileSecret + "' sslmode=invalid"
	_, err = seedFinishResolve(t, given(pgFile, credentialFileAt(t, "unparsed-pg", unparsed+"\n"))...)
	if err == nil || !strings.Contains(err.Error(), "is not a Postgres URL") || strings.Contains(err.Error(), fileSecret) {
		t.Errorf("a -pg-file pgx cannot parse: refusal %v, want one naming -pg without the password", err)
	}
	for _, c := range []struct{ fileFlag, file string }{{"-pg-file", pgFile}, {"-token-file", tokenFile}} {
		absent := filepath.Join(t.TempDir(), "absent")
		for _, bad := range []string{absent, credentialFileAt(t, "empty", "\n")} {
			_, err := seedFinishResolve(t, given(c.file, bad)...)
			if err == nil || !strings.Contains(err.Error(), c.fileFlag) || !strings.Contains(err.Error(), bad) {
				t.Errorf("%s %s: refusal %v, want one naming the flag and the path", c.fileFlag, bad, err)
			}
		}
	}

	if _, err := seedFinishResolve(t); err == nil || !strings.Contains(err.Error(), "-pg or -pg-file is required") {
		t.Errorf("no -pg and no -pg-file: refusal %v, want one naming both forms", err)
	}
	_, err = seedFinishResolve(t, "-pg-file", pgFile, "-url", dispatchURL)
	if err == nil || !strings.Contains(err.Error(), "-token-file is required with -url") {
		t.Errorf("-url with no bearer file: refusal %v, want one naming -token-file", err)
	}
}
