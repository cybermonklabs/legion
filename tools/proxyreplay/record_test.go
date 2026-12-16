package proxyreplay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestRecordJSONIsSortedAndStable(t *testing.T) {
	t.Parallel()
	a := responseFor("/a", 404, "", nil)
	z := responseFor("/z?query=one&other=two", 200, "application/octet-stream", []byte("exact\r\n"))
	record := Record{Upstream: "https://proxy.example", Responses: []Response{z, a}}
	var first, second bytes.Buffer
	if err := WriteRecord(&first, record); err != nil {
		t.Fatal(err)
	}
	expected := fmt.Sprintf("{\n  \"responses\": [\n    {\n      \"content_type\": \"\",\n      \"file\": \"\",\n      \"path\": \"/a\",\n      \"sha256\": \"%s\",\n      \"status\": 404\n    },\n    {\n      \"content_type\": \"application/octet-stream\",\n      \"file\": \"\",\n      \"path\": \"/z?query=one&other=two\",\n      \"sha256\": \"%s\",\n      \"status\": 200\n    }\n  ],\n  \"upstream\": \"https://proxy.example\"\n}\n", a.SHA256, z.SHA256)
	if first.String() != expected {
		t.Fatalf("record bytes:\n%s\nwant:\n%s", first.String(), expected)
	}
	if record.Responses[0] != z {
		t.Fatal("writer reordered its caller's slice")
	}
	read, err := ReadRecord(bytes.NewReader(first.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteRecord(&second, read); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("read/write changed the lock bytes")
	}
}

func TestRecordReaderAllowsMaterializedRowsWithoutFile(t *testing.T) {
	t.Parallel()
	response := responseFor("/module/@v/list", 200, "text/plain", []byte("v1.0.0\n"))
	record := Record{Upstream: "https://proxy.example", Responses: []Response{response}}
	var encoded bytes.Buffer
	if err := WriteRecord(&encoded, record); err != nil {
		t.Fatal(err)
	}
	withoutFile := strings.ReplaceAll(encoded.String(), "      \"file\": \"\",\n", "")
	read, err := ReadRecord(strings.NewReader(withoutFile))
	if err != nil || !reflect.DeepEqual(read, record) {
		t.Fatalf("materialized record = %#v, %v", read, err)
	}
}

func TestRecordReaderRejectsMalformedRecords(t *testing.T) {
	t.Parallel()
	response := responseFor("/module/@v/v1.0.0.info", 200, "application/json", []byte("{}"))
	valid := Record{Upstream: "https://proxy.example", Responses: []Response{response}}
	data, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	base := string(data)
	cases := map[string]string{
		"unknown root key":          strings.Replace(base, "{", "{\"extra\":1,", 1),
		"unknown row key":           strings.Replace(base, "\"status\":200", "\"status\":200,\"extra\":1", 1),
		"nonexact row key":          strings.Replace(base, `"status":200`, `"Status":200`, 1),
		"nonexact root key":         strings.Replace(base, `"upstream"`, `"Upstream"`, 1),
		"invalid header control":    strings.Replace(base, `"content_type":"application/json"`, `"content_type":"text/plain\u0001"`, 1),
		"invalid header whitespace": strings.Replace(base, `"content_type":"application/json"`, `"content_type":" text/plain "`, 1),
		"duplicate key":             strings.Replace(base, "\"status\":200", "\"status\":404,\"status\":200", 1),
		"missing type":              strings.Replace(base, "\"content_type\":\"application/json\",", "", 1),
		"missing upstream":          strings.Replace(base, ",\"upstream\":\"https://proxy.example\"", "", 1),
		"null type":                 strings.Replace(base, "\"content_type\":\"application/json\"", "\"content_type\":null", 1),
		"null responses":            `{"responses":null,"upstream":"https://proxy.example"}`,
		"trailing JSON":             base + " {}",
		"truncated JSON":            base[:len(base)-1],
		"bad digest":                strings.Replace(base, response.SHA256, "00", 1),
		"nonfinal status":           strings.Replace(base, "\"status\":200", "\"status\":101", 1),
		"bad status":                strings.Replace(base, "\"status\":200", "\"status\":600", 1),
		"insecure source":           strings.Replace(base, "https://proxy.example", "http://proxy.example", 1),
		"source query":              strings.Replace(base, "https://proxy.example", "https://proxy.example?token=secret", 1),
		"relative path":             strings.Replace(base, response.Path, "relative", 1),
		"double slash":              strings.Replace(base, response.Path, "/module//file", 1),
		"dot traversal":             strings.Replace(base, response.Path, "/module/../file", 1),
		"encoded traversal":         strings.Replace(base, response.Path, "/module/%2e%2e/file", 1),
		"unsafe file":               strings.Replace(base, "\"file\":\"\"", "\"file\":\"../outside\"", 1),
		"duplicate path":            fmt.Sprintf(`{"responses":[%s,%s],"upstream":"https://proxy.example"}`, mustJSON(t, response), mustJSON(t, response)),
		"unsorted paths":            fmt.Sprintf(`{"responses":[%s,%s],"upstream":"https://proxy.example"}`, mustJSON(t, responseFor("/z", 200, "", nil)), mustJSON(t, responseFor("/a", 200, "", nil))),
		"empty record":              `{"responses":[],"upstream":"https://proxy.example"}`,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := ReadRecord(strings.NewReader(input)); err == nil {
				t.Fatalf("accepted malformed record: %s", input)
			}
		})
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestOnlyVersionFixedSuccessfulFilesCanOmitCommittedBodies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path   string
		status int
		fixed  bool
	}{
		{"/example.org/module/@v/v1.2.3.info", 200, true},
		{"/example.org/module/@v/v1.2.3.mod", 200, true},
		{"/example.org/module/@v/v0.0.0-20260101000000-abcdef012345.zip", 200, true},
		{"/example.org/module/@v/v2.0.0+incompatible.zip", 200, true},
		{"/example.org/module/@v/list", 200, false},
		{"/example.org/module/@latest", 200, false},
		{"/example.org/module/@v/v1.2.3.mod", 404, false},
		{"/example.org/module/@v/v1.2.3.mod?query=1", 200, false},
		{"/example.org/module/@v/latest.info", 200, false},
		{"/example.org/module/@v/v1.zip", 200, false},
		{"/example.org/module/@v/v01.2.3.info", 200, false},
		{"/sumdb/sum.golang.org/supported", 200, false},
		{"/sumdb/sum.golang.org/tile/8/0/001", 200, false},
		{"/sumdb/example/@v/v1.2.3.mod", 200, false},
		{"/webkit/archive.zip", 200, false},
		// npm registry tarballs, unscoped and scoped, with a prerelease and a name that holds '-'.
		{"/typescript/-/typescript-5.9.3.tgz", 200, true},
		{"/@biomejs/biome/-/biome-2.5.15.tgz", 200, true},
		{"/@typescript/native-preview/-/native-preview-7.0.0-dev.20260707.2.tgz", 200, true},
		{"/typescript-language-server/-/typescript-language-server-6.0.1.tgz", 200, true},
		{"/typescript/-/typescript-5.9.3.tgz", 404, false},
		{"/typescript/-/typescript-5.9.3.tgz?x=1", 200, false},
		{"/typescript/-/other-5.9.3.tgz", 200, false},
		{"/typescript/-/typescript-latest.tgz", 200, false},
		{"/typescript/-/typescript-5.9.tgz", 200, false},
		{"/@biomejs/biome/-/@biomejs/biome-2.5.15.tgz", 200, false},
		{"/@biomejs%2fbiome/-/biome-2.5.15.tgz", 200, false},
		// npm metadata answers change as versions are published, so their bytes are kept.
		{"/pnpm/11.24.0", 200, false},
		{"/pnpm", 200, false},
		{"/-/npm/v1/keys", 200, false},
		// Playwright's browser builds, each at its revision's path.
		{"/builds/webkit/2370/webkit-debian-13.zip", 200, true},
		{"/builds/ffmpeg/1013/ffmpeg-linux.zip", 200, true},
		{"/builds/webkit/latest/webkit-debian-13.zip", 200, false},
		{"/builds/webkit/2370/webkit-debian-13.json", 200, false},
		// GitHub tarballs of one commit; a branch or a tag can move, so its answer is kept.
		{"/repos/obra/superpowers/tarball/c62ffea", 200, true},
		{"/repos/sjawhar/pi-codegraph/tarball/228954889c3fafdce1c1abeb317538ac8499e1d6", 200, true},
		{"/repos/obra/superpowers/tarball/v7.0.2", 200, false},
		{"/repos/obra/superpowers/tarball/main", 200, false},
		{"/repos/obra/superpowers/tarball/c62ff", 200, false},
		{"/repos/obra/superpowers/zipball/c62ffea", 200, false},
	}
	for _, test := range cases {
		if got := versionFixed(Response{Path: test.path, Status: test.status}); got != test.fixed {
			t.Errorf("versionFixed(%s, %d) = %v", test.path, test.status, got)
		}
	}
}
