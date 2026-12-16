// Package proxyreplay records HTTP inputs and replays verified bodies for one command.
// A capture contains record.json, bodies/<sha256>, requests.log, and responses/<sha256>
// for responses that cannot be fetched later by a version-fixed path (versionFixed).
package proxyreplay

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Record binds request paths to the final answers from Upstream.
// Field order is alphabetical so WriteRecord produces sorted JSON keys.
type Record struct {
	Responses []Response `json:"responses"`
	Upstream  string     `json:"upstream"`
}

// Response identifies a body in bodies/<sha256>. File names its committed copy,
// relative to the capture directory; a materialized replay may omit that field.
// File is empty only for successful answers at a version-fixed path (versionFixed).
type Response struct {
	ContentType string `json:"content_type"`
	File        string `json:"file"`
	Path        string `json:"path"`
	SHA256      string `json:"sha256"`
	Status      int    `json:"status"`
}

// ReadRecord rejects unknown, duplicate, null and missing required fields, trailing
// JSON, unsorted or repeated paths, and values that cannot be replayed exactly.
func ReadRecord(r io.Reader) (Record, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Record{}, err
	}
	keys := json.NewDecoder(bytes.NewReader(data))
	if err := checkJSON(keys, 0); err != nil {
		return Record{}, err
	}
	if _, err := keys.Token(); err != io.EOF {
		return Record{}, fmt.Errorf("record: expected one JSON value")
	}
	// Pointers distinguish an omitted field from an explicitly empty value.
	var fields struct {
		Responses *[]struct {
			ContentType *string `json:"content_type"`
			File        *string `json:"file"`
			Path        *string `json:"path"`
			SHA256      *string `json:"sha256"`
			Status      *int    `json:"status"`
		} `json:"responses"`
		Upstream *string `json:"upstream"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fields); err != nil {
		return Record{}, fmt.Errorf("record: %w", err)
	}
	if fields.Responses == nil || fields.Upstream == nil {
		return Record{}, fmt.Errorf("record: responses and upstream are required")
	}
	record := Record{Responses: make([]Response, 0, len(*fields.Responses)), Upstream: *fields.Upstream}
	for i, row := range *fields.Responses {
		if row.ContentType == nil || row.Path == nil || row.SHA256 == nil || row.Status == nil {
			return Record{}, fmt.Errorf("record: response %d requires content_type, path, sha256 and status", i)
		}
		response := Response{ContentType: *row.ContentType, Path: *row.Path, SHA256: *row.SHA256, Status: *row.Status}
		if row.File != nil {
			response.File = *row.File
		}
		record.Responses = append(record.Responses, response)
	}
	if err := record.validate(); err != nil {
		return Record{}, err
	}
	return record, nil
}

// checkJSON catches duplicate and non-exact keys that encoding/json otherwise accepts.
func checkJSON(d *json.Decoder, depth int) error {
	token, err := d.Token()
	if err != nil {
		return fmt.Errorf("record: %w", err)
	}
	switch token {
	case nil:
		return fmt.Errorf("record: null is not a field value")
	case json.Delim('{'):
		seen := make(map[string]bool)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return fmt.Errorf("record: duplicate or invalid key %q", key)
			}
			seen[name] = true
			switch {
			case depth == 0 && (name == "responses" || name == "upstream"):
			case depth == 2 && (name == "content_type" || name == "file" || name == "path" || name == "sha256" || name == "status"):
			default:
				return fmt.Errorf("record: unknown key %q", name)
			}
			if err := checkJSON(d, depth+1); err != nil {
				return err
			}
		}
		_, err = d.Token()
		return err
	case json.Delim('['):
		for d.More() {
			if err := checkJSON(d, depth+1); err != nil {
				return err
			}
		}
		_, err = d.Token()
		return err
	default:
		return nil
	}
}

// WriteRecord sorts a copy of the rows and writes two-space JSON with a final newline.
func WriteRecord(w io.Writer, record Record) error {
	record.Responses = slices.Clone(record.Responses)
	slices.SortFunc(record.Responses, func(a, b Response) int { return strings.Compare(a.Path, b.Path) })
	if err := record.validate(); err != nil {
		return err
	}
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	return encoder.Encode(record)
}

func (record Record) validate() error {
	if err := validateUpstream(record.Upstream); err != nil {
		return err
	}
	if len(record.Responses) == 0 {
		return fmt.Errorf("record: no responses")
	}
	for i, response := range record.Responses {
		fail := func(reason string) error { return fmt.Errorf("record: path %q: %s", response.Path, reason) }
		if err := validatePath(response.Path); err != nil {
			return fail(err.Error())
		}
		if i > 0 && record.Responses[i-1].Path >= response.Path {
			return fail("responses must be sorted by path, each path once")
		}
		if response.Status < 200 || response.Status > 599 {
			return fail("status must be a final HTTP status from 200 through 599")
		}
		if strings.TrimSpace(response.ContentType) != response.ContentType {
			return fail("content_type contains surrounding whitespace")
		}
		for _, character := range response.ContentType {
			if (character < 32 && character != '\t') || character == 127 {
				return fail("content_type contains a control character")
			}
		}
		digest, err := hex.DecodeString(response.SHA256)
		if err != nil || len(digest) != 32 || response.SHA256 != strings.ToLower(response.SHA256) {
			return fail("sha256 must be 64 lowercase hexadecimal digits")
		}
		if response.File != "" && response.File != "responses/"+response.SHA256 {
			return fail("file must be responses/<sha256> or empty in a materialized record")
		}
	}
	return nil
}

func validateUpstream(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("upstream must be an HTTPS base URL without credentials, query or fragment")
	}
	return nil
}

func validatePath(path string) error {
	u, err := url.ParseRequestURI(path)
	if err != nil || !strings.HasPrefix(path, "/") || u.IsAbs() || u.Host != "" || u.RequestURI() != path {
		return fmt.Errorf("path must be a request path starting with /")
	}
	if strings.Contains(u.Path, "..") || strings.Contains(u.Path, "//") || strings.Contains(u.EscapedPath(), "..") || strings.Contains(u.EscapedPath(), "//") {
		return fmt.Errorf("path must contain neither .. nor //")
	}
	return nil
}

var moduleVersion = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?(\+incompatible)?$`)

var (
	// npmName is a registry package name as a tarball path names it, @scope/ unescaped.
	npmName = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*$`)
	// npmVersion is a SemVer 2.0.0 version, the only kind the npm registry publishes.
	npmVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)
	// playwrightBuild is a browser build on Playwright's CDN, kept at its revision's fixed path.
	playwrightBuild = regexp.MustCompile(`^/builds/[a-z0-9-]+/[0-9]+/[A-Za-z0-9._-]+\.zip$`)
	// githubTarball is the GitHub REST API's tarball of one commit, named by its hexadecimal id.
	githubTarball = regexp.MustCompile(`^/repos/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/tarball/[0-9a-f]{7,40}$`)
)

// versionFixed distinguishes files a later fetch can address by version and hash
// from discovery answers and checksum-database responses whose bytes must be kept.
// A version-fixed path is one whose answer stays the same bytes:
//   - a Go module proxy's .info, .mod or .zip of one version;
//   - an npm registry's tarball of one version, /<name>/-/<name>-<version>.tgz, which the
//     registry never serves with other bytes, since a version cannot be published twice;
//   - a Playwright browser build, /builds/<browser>/<revision>/<file>.zip, each revision kept
//     at its fixed path on Playwright's CDN;
//   - a GitHub tarball of one commit, /repos/<owner>/<repo>/tarball/<commit>, an archive GitHub
//     generates from the commit, whose bytes it changed once, in 2023.
//
// A version-fixed body is fetched again from the upstream and held to its sha256, so a
// changed byte fails that fetch by name; every other body is committed beside the record.
func versionFixed(response Response) bool {
	if response.Status != 200 || strings.Contains(response.Path, "?") || strings.HasPrefix(response.Path, "/sumdb/") {
		return false
	}
	if npmTarball(response.Path) || playwrightBuild.MatchString(response.Path) || githubTarball.MatchString(response.Path) {
		return true
	}
	module, file, ok := strings.Cut(response.Path, "/@v/")
	if !ok || module == "" || strings.Contains(file, "/") {
		return false
	}
	for _, extension := range []string{".info", ".mod", ".zip"} {
		if version, ok := strings.CutSuffix(file, extension); ok {
			return moduleVersion.MatchString(version)
		}
	}
	return false
}

// npmTarball reports a path of the npm registry's tarball shape: the package's name, /-/, and
// the file the registry names <name without its scope>-<version>.tgz.
func npmTarball(path string) bool {
	name, file, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/-/")
	if !ok || !npmName.MatchString(name) || strings.Contains(file, "/") {
		return false
	}
	base := name
	if _, unscoped, scoped := strings.Cut(name, "/"); scoped {
		base = unscoped
	}
	version, ok := strings.CutPrefix(file, base+"-")
	if !ok {
		return false
	}
	version, ok = strings.CutSuffix(version, ".tgz")
	return ok && npmVersion.MatchString(version)
}
