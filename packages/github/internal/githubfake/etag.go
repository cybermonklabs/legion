package githubfake

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
)

// shaMediaType is the media type whose answer is a commit's SHA alone, and whose ETag is that SHA.
const shaMediaType = "application/vnd.github.sha"

// canonicalAccept folds the Accept values that ask for GitHub's default JSON into one, since
// GitHub answers each of them with the same representation.
func canonicalAccept(accept string) string {
	folded := strings.Join(strings.Fields(strings.ToLower(accept)), " ")
	switch folded {
	case "", "*/*", "application/json", "application/vnd.github+json", "application/vnd.github.v3+json":
		return "application/vnd.github+json"
	}
	return folded
}

// etagOf is a 200's validator: a digest of its body, the request's exact Authorization text and its
// canonical Accept, each length-prefixed so that no two triples digest alike.
func etagOf(body []byte, authorization, accept string) string {
	h := sha256.New()
	for _, part := range [][]byte{body, []byte(authorization), []byte(accept)} {
		_ = binary.Write(h, binary.BigEndian, uint64(len(part)))
		h.Write(part)
	}
	return `W/"` + hex.EncodeToString(h.Sum(nil)) + `"`
}

// withValidator gives a 200 its ETag, in the media type the request asked for, and answers 304
// where the request's If-None-Match holds that ETag. A sha request of an answer that names no SHA
// answers 415, as GitHub answers a media type a route does not serve.
func withValidator(rep reply, r *http.Request) reply {
	accept := canonicalAccept(r.Header.Get("Accept"))
	etag := etagOf(rep.body, r.Header.Get("Authorization"), accept)
	if accept == shaMediaType {
		var object struct {
			SHA string `json:"sha"`
		}
		if err := json.Unmarshal(rep.body, &object); err != nil || object.SHA == "" {
			return message(http.StatusUnsupportedMediaType, "Unsupported 'Accept' header: "+r.Header.Get("Accept"))
		}
		rep.body = []byte(object.SHA)
		rep.header.Set("Content-Type", shaMediaType+"; charset=utf-8")
		etag = `"` + object.SHA + `"`
	}
	rep.header.Set("ETag", etag)
	if matches(strings.Join(r.Header.Values("If-None-Match"), ","), etag) {
		return reply{status: http.StatusNotModified, header: http.Header{"ETag": {etag}}}
	}
	return rep
}

// matches reports whether an If-None-Match list names etag, by weak comparison as RFC 9110 has it
// for If-None-Match.
func matches(ifNoneMatch, etag string) bool {
	want := strings.TrimPrefix(etag, "W/")
	for _, tag := range strings.Split(ifNoneMatch, ",") {
		tag = strings.TrimSpace(tag)
		if tag == "*" || (tag != "" && strings.TrimPrefix(tag, "W/") == want) {
			return true
		}
	}
	return false
}
