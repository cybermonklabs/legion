package corecmd

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

const apiBodyLimit = 27262976

const apiSessionMove = "/api/v2/session-moves"

var apiInternalMove = regexp.MustCompile(`^/api/internal/session-moves/[A-Za-z0-9_-]+$`)

func runAPI(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	flags := x.Command().Flags()
	method, _ := flags.GetString("method")
	path, _ := flags.GetString("path")
	inline, _ := flags.GetString("body")
	file, _ := flags.GetString("body-file")
	key, _ := flags.GetString("idempotency-key")
	hasInline, hasFile := flags.Changed("body"), flags.Changed("body-file")
	switch inline {
	case "/dev/stdin", "/dev/fd/0", "/proc/self/fd/0":
		return clikit.Usage("Use --body-file - to read the request body from stdin.")
	}
	switch {
	case !slices.Contains(apiMethods, method):
		return clikit.Usage("--method accepts GET, HEAD, POST, PUT, PATCH or DELETE.")
	case hasInline && hasFile:
		return clikit.Usage("Choose either --body or --body-file.")
	case hasFile && file == "":
		return clikit.Usage("--body-file needs a path or - for stdin.")
	case (hasInline || hasFile) && (method == http.MethodGet || method == http.MethodHead):
		return clikit.Usage("--body and --body-file require POST, PUT, PATCH or DELETE.")
	case flags.Changed("idempotency-key") && (strings.TrimSpace(key) == "" ||
		strings.ContainsAny(key, "\r\n\x00")):
		return clikit.Usage("--idempotency-key needs a nonempty value without line breaks.")
	}
	if err := validateAPIPath(method, path); err != nil {
		return err
	}
	header := make(http.Header)
	if key != "" {
		header.Set("Idempotency-Key", key)
	}
	if method != http.MethodGet && method != http.MethodHead && path != apiSessionMove && !apiInternalMove.MatchString(path) {
		header.Set("Prefer", dispatchwire.RecipientPreference)
	}
	var body []byte
	if hasInline || hasFile {
		header.Set("Content-Type", "application/json")
		body = []byte(inline)
		if hasFile {
			var err error
			body, err = x.ReadFile("body-file", file, apiBodyLimit)
			if err != nil {
				return err
			}
		}
	}
	if _, err := x.Session(ctx); err != nil {
		return err
	}
	answer, err := x.Raw(ctx, method, path, header, body)
	if err != nil {
		return err
	}
	return x.Print(clikit.Bytes, answer.Body, string(answer.Body))
}

func validateAPIPath(method, path string) error {
	rawPath, _, _ := strings.Cut(path, "?")
	parsed, err := url.ParseRequestURI(path)
	if err != nil || !strings.HasPrefix(path, "/") || parsed.IsAbs() || parsed.Host != "" {
		return clikit.Usage("--path needs a Dispatch API path beginning /api/v1 or /api/v2, without a scheme or host.")
	}
	if strings.IndexFunc(path, func(r rune) bool { return r <= ' ' || r > '~' || r == '\\' || r == '#' }) >= 0 ||
		strings.ContainsAny(rawPath, "\"<>^`{|}") {
		return clikit.Usage("--path contains characters that must be percent-encoded.")
	}
	for segment := range strings.SplitSeq(parsed.Path, "/") {
		if segment == "." || segment == ".." {
			return clikit.Usage("--path cannot contain . or .. segments.")
		}
	}
	if apiInternalMove.MatchString(path) {
		if method != http.MethodPut {
			return clikit.Usage("--path for an internal session move requires --method PUT.")
		}
		return nil
	}
	normalized := "/" + strings.Join(strings.FieldsFunc(parsed.Path, func(r rune) bool { return r == '/' }), "/")
	if normalized == apiSessionMove || strings.HasPrefix(normalized, apiSessionMove+"/") {
		if path != apiSessionMove || method != http.MethodPost {
			return clikit.Usage("Use --path /api/v2/session-moves --method POST to reserve a session move.")
		}
		return nil
	}
	if rawPath == "/api/v1" || rawPath == "/api/v2" ||
		strings.HasPrefix(rawPath, "/api/v1/") || strings.HasPrefix(rawPath, "/api/v2/") {
		return nil
	}
	return clikit.Usage("--path needs a route under /api/v1 or /api/v2.")
}
