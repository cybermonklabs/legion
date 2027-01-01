//go:build testhooks

package conversations_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

type postCopies struct {
	kind, id string
	by       string
	posts    int
	quotes   int
	edited   bool
	absent   bool
}

type postObjects struct {
	posts, quotes []map[string]any
	named         int
}

func eachAnswerObject(t *testing.T, read string, body []byte, visit func(path string, node map[string]any)) {
	t.Helper()
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("%s: decode the answer %s: %v", read, body, err)
	}
	apitest.WalkOpenAPI(answer, "", visit)
}

func findPostObjects(t *testing.T, read string, body []byte, post postCopies) postObjects {
	t.Helper()
	var found postObjects
	eachAnswerObject(t, read, body, func(_ string, node map[string]any) {
		if node["id"] == post.id {
			found.named++
			_, body := node["body"]
			if body || node["author"] != nil || node["made_at"] != nil {
				found.posts = append(found.posts, node)
			}
		}
		if block, _ := node["node"].(string); strings.HasPrefix(block, post.kind+"/"+post.id+"#") {
			found.quotes = append(found.quotes, node)
		}
	})
	return found
}

func requireStandingPostRead(t *testing.T, read string, body []byte, phrase string, post postCopies) {
	t.Helper()
	if !bytes.Contains(body, []byte(phrase)) {
		t.Fatalf("%s before the delete gives no %q, so the read after it cannot fail: %s", read, phrase, body)
	}
	found := findPostObjects(t, read, body, post)
	if len(found.posts) < post.posts || len(found.quotes) < post.quotes {
		t.Fatalf("%s before the delete carries %d copies of %s %s and %d quotes of it, want at least %d and %d: %s",
			read, len(found.posts), post.kind, post.id, len(found.quotes), post.posts, post.quotes, body)
	}
	if post.absent && found.named == 0 {
		t.Fatalf("%s before the delete names no %s %s, so its absence after the delete proves nothing: %s", read, post.kind, post.id, body)
	}
	for _, held := range append(found.posts, found.quotes...) {
		if held["deleted_at"] != nil {
			t.Fatalf("%s before the delete marks %s %s deleted: %v", read, post.kind, post.id, held)
		}
	}
	if !post.edited {
		return
	}
	for _, held := range found.posts {
		if at, _ := held["edited_at"].(string); at == "" {
			t.Fatalf("%s gives the edited %s %s with no edited_at: %v", read, post.kind, post.id, held)
		}
	}
}

func requireDeletedPostRead(t *testing.T, read string, body []byte, phrase string, post postCopies) {
	t.Helper()
	if bytes.Contains(body, []byte(phrase)) {
		t.Fatalf("%s after the delete gives the deleted text %q: %s", read, phrase, body)
	}
	found := findPostObjects(t, read, body, post)
	if post.absent {
		if found.named != 0 || len(found.quotes) != 0 {
			t.Fatalf("%s after the delete still names %s %s: %s", read, post.kind, post.id, body)
		}
		return
	}
	if len(found.posts) < post.posts || len(found.quotes) < post.quotes {
		t.Fatalf("%s after the delete carries %d copies of %s %s and %d quotes of it, want at least %d and %d, each saying it is deleted: %s",
			read, len(found.posts), post.kind, post.id, len(found.quotes), post.posts, post.quotes, body)
	}
	for _, held := range append(found.posts, found.quotes...) {
		requireDeletedMark(t, read, held, post.by)
	}
}
