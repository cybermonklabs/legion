package githubapp

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

// A charged request with no body goes to the transport with an empty body net/http can ask for
// again (askedBeforeResends), framed by its method. Over HTTP/1, a request of any method but POST,
// PUT and PATCH carries it as a request with no body: neither Content-Length nor Transfer-Encoding,
// and nothing after the headers. REPORT shows it, a method net/http would otherwise send in chunks
// at once, and GET, which net/http would otherwise read first for up to 200 ms. A POST carries it as
// one empty last chunk (INFRA-3663).
func TestAnEmptyChargedBodyIsFramedByItsMethod(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		method, transferEncoding, body string
	}{
		{http.MethodGet, "", ""},
		{"REPORT", "", ""},
		{http.MethodPost, "chunked", "0\r\n\r\n"},
	} {
		t.Run(row.method, func(t *testing.T) {
			t.Parallel()
			request, err := http.NewRequest(row.method, "https://api.github.com/repos/acme/widgets/commits/abc/pulls", nil)
			if err != nil {
				t.Fatal(err)
			}
			asked := askedBeforeResends(request, func() error { return nil })
			if asked.GetBody == nil {
				t.Fatalf("the charged %s has no GetBody, want one that asks its permit first", row.method)
			}
			var wire bytes.Buffer
			if err := asked.Write(&wire); err != nil {
				t.Fatalf("write the charged %s: %v", row.method, err)
			}
			head, body, found := strings.Cut(wire.String(), "\r\n\r\n")
			if !found {
				t.Fatalf("the charged %s wrote no end of its headers:\n%q", row.method, wire.String())
			}
			fields := map[string]string{}
			for _, line := range strings.Split(head, "\r\n")[1:] {
				name, value, _ := strings.Cut(line, ":")
				fields[strings.ToLower(name)] = strings.TrimSpace(value)
			}
			if length, sent := fields["content-length"]; sent {
				t.Errorf("the charged %s sent Content-Length: %s, want none:\n%q", row.method, length, wire.String())
			}
			if got := fields["transfer-encoding"]; got != row.transferEncoding {
				t.Errorf("the charged %s sent Transfer-Encoding %q, want %q:\n%q", row.method, got, row.transferEncoding, wire.String())
			}
			if body != row.body {
				t.Errorf("the charged %s sent %q after its headers, want %q", row.method, body, row.body)
			}
		})
	}
}
