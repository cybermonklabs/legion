//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestEveryPostReaderIsListed fails on each GET route that reads a post or its attempts
// (postRoutes) that postReaders leaves out, and on an entry that names a route the table does
// not serve.
func TestEveryPostReaderIsListed(t *testing.T) {
	t.Parallel()
	served := servedRoutes()
	listed := map[string]int{}
	for _, reader := range testserver.PostReaders {
		if reader.Method == "" {
			continue
		}
		listed[reader.Name()]++
		if !served[reader.Name()] {
			t.Errorf("postReaders reads %s, which the route table does not serve", reader.Name())
		}
	}
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		if listed[name] > 1 {
			t.Errorf("postReaders reads %s %d times", name, listed[name])
		}
	}
	for _, route := range postRoutes(true) {
		if listed[route] == 0 {
			t.Errorf("%s reads a post or its attempts, and postReaders leaves it out", route)
		}
	}
}

// TestEveryReaderOfAMovedPostReadsItsComment reads, through each reader of postReaders, a moved
// post of the kind it reads, which the seed wrote into the message tables as a base write after
// the migration does, and a post of that kind written on this build, and holds what the reader
// gives to the comment with the post's id: the reader names the post, and each of the comment's
// fields it gives (comparedCommentFields) is the comment's.
func TestEveryReaderOfAMovedPostReadsItsComment(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReleaseOneRig(t)
	rig.StartRelay(t)
	for _, reader := range testserver.PostReaders {
		t.Run(reader.Name(), func(t *testing.T) {
			posts := map[string]string{"written on this build": reader.Posts.Write(t, rig)}
			if reader.Posts.Moved != "" {
				posts["moved: "+string(reader.Posts.Moved)] = rig.MovedPost(t, reader.Posts.Moved)
			}
			for _, what := range slices.Sorted(maps.Keys(posts)) {
				t.Run(what, func(t *testing.T) {
					id := posts[what]
					comment := rig.CommentFields(t, id)
					requireReadAsComment(t, id, reader.Read(t, rig, id), comment)
				})
			}
		})
	}
}

var comparedCommentFields = []string{"author", "body", "created_at", "issue_key", "deleted_at"}

func requireReadAsComment(t *testing.T, id string, read any, comment map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatalf("encode what the reader gave: %v", err)
	}
	var answer any
	if err := json.Unmarshal(encoded, &answer); err != nil {
		t.Fatalf("decode what the reader gave: %v", err)
	}
	named := false
	apitest.WalkJSON(answer, func(value any) {
		object, ok := value.(map[string]any)
		if !ok {
			if value == id {
				named = true
			}
			return
		}
		if object["id"] != id {
			return
		}
		named = true
		for _, field := range comparedCommentFields {
			given, gives := object[field]
			if !gives {
				continue
			}
			if !sameField(given, comment[field]) {
				t.Errorf("the reader gives the post's %s as %v, and its comment holds %v", field, given, comment[field])
			}
		}
	})
	if !named {
		t.Errorf("the reader gave nothing of post %s: %s", id, encoded)
	}
}

func sameField(given, held any) bool {
	if reflect.DeepEqual(given, held) {
		return true
	}
	givenText, isText := given.(string)
	heldText, heldIsText := held.(string)
	if !isText || !heldIsText {
		return false
	}
	givenTime, err := time.Parse(time.RFC3339Nano, givenText)
	if err != nil {
		return false
	}
	heldTime, err := time.Parse(time.RFC3339Nano, heldText)
	return err == nil && givenTime.Equal(heldTime)
}
