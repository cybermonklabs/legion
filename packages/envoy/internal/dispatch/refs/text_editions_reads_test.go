package refs

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
)

// partWords is every text that the reads of this package give of one part of a comment to who, by the name of the read.
func (w *editionsWorld) partWords(who model.Actor, comment, part, reply string) map[string]string {
	w.t.Helper()
	ctx, pool := w.t.Context(), w.database.Pool
	node := itemBlockNodeID(ItemComment, comment, part)
	target := Target{Kind: ItemComment.BlockKind(), ID: node}
	said := map[string]string{}
	hold := func(read, text string, err error) {
		w.t.Helper()
		if err != nil {
			w.t.Fatalf("%s of %s: %v", read, node, err)
		}
		if text != "" {
			said[read] = text
		}
	}
	texts, _, err := BlockTexts(ctx, pool, who, []Target{target})
	hold("BlockTexts", texts[target], err)
	excerpted, err := ExcerptedNodes(ctx, pool, who, []Target{target}, testOrigins)
	excerpt := ""
	if held := excerpted[target].Excerpt; held != nil {
		excerpt = held.Text
	}
	hold("ExcerptedNodes", excerpt, err)
	named, err := TargetNodes(ctx, pool, who, []Target{target}, testOrigins)
	hold("TargetNodes", named[target].Name, err)
	seen := func(project string) bool { return who.Viewer.Reads(project) }
	replied, err := ReplyBlocks(ctx, pool, who, ItemComment, []string{reply}, seen, testOrigins)
	quoted := ""
	if block := replied[reply]; block != nil {
		quoted = block.Text
		if block.Quote != nil {
			quoted += *block.Quote
		}
	}
	hold("ReplyBlocks", quoted, err)
	return said
}

func (s *editionsSave) replyTo(comment, part, quote string) string {
	s.w.t.Helper()
	id := s.post("An answer.")
	s.exec(`update comments set replies_to_block = $2, replies_to_quote = $3 where id = $1`, id, itemBlockNodeID(ItemComment, comment, part), quote)
	s.index(id)
	return id
}

// The words of a deleted comment stay in the text that its last save replaced, and no read gives them.
func TestAPartOfADeletedCommentAnswersNothing(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	var comment, reply string
	w.save(func(s *editionsSave) { comment = s.post("The first secret.\n\nThe second secret."); s.index(comment) })
	w.save(func(s *editionsSave) { reply = s.replyTo(comment, "b1", "first secret") })
	w.save(func(s *editionsSave) { s.reword(comment, "The first secret.\n\nA third secret."); s.index(comment) })
	if said := w.partWords(textsReader, comment, "b1", reply); len(said) != 4 {
		t.Fatalf("before the delete the reads give %q; want the words from each of the four", said)
	}
	w.save(func(s *editionsSave) { s.remove(comment) })
	refstest.EmptyOldPartTables(t, w.database.Pool)
	if kept := w.read(`select words from text_editions where comment_id = $1 and words like '%secret%'`, comment); len(kept) == 0 {
		t.Fatal("text_editions keeps no words of the comment, so the test shows nothing")
	}

	for _, part := range []struct {
		id      string
		removed int
	}{{"b1", 3}, {"b2", 3}} {
		if said := w.partWords(textsReader, comment, part.id, reply); len(said) > 0 {
			t.Errorf("part %s of the deleted comment reads %q; want no words", part.id, said)
		}
		if text, err := CurrentItemBlockText(t.Context(), w.database.Pool, ItemComment, itemBlockNodeID(ItemComment, comment, part.id)); err != nil || text != "" {
			t.Errorf("part %s of the deleted comment reads %q, %v; want no words", part.id, text, err)
		}
		if _, excerpt, found, err := CurrentItemBlock(t.Context(), w.database.Pool, textsReader, ItemComment, comment, part.id, testOrigins); err != nil || found || excerpt != "" {
			t.Errorf("part %s of the deleted comment stands as %q, %v, %v; want no part", part.id, excerpt, found, err)
		}
		for edition := 1; edition <= 3; edition++ {
			at, err := ItemBlockAt(t.Context(), w.database.Pool, ItemComment, comment, part.id, edition)
			if err != nil || at.Text != nil || at.Current != 3 || at.RemovedRevision != part.removed {
				t.Errorf("part %s at edition %d = %+v, %v; want no words, edition 3 current and the part gone at %d", part.id, edition, at, err, part.removed)
			}
		}
	}
}

// A status comment names issues of projects that its reader may not see, and a part of it can hold such a name.
func TestAPartOfAStatusCommentHidesTheProjectsItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	w := newEditionsWorld(t)
	parts := []string{"Dispatch reopened EDN-1 because these are open:", "- EDP-7 is open"}
	var comment, reply string
	w.save(func(s *editionsSave) {
		comment = s.post(strings.Join(parts, "\n\n"))
		s.exec(`update comments set author = jsonb_build_object('kind', 'system', 'id', $2::text) where id = $1`, comment, contracts.DispatchStatusCommentActor)
		s.index(comment)
	})
	w.save(func(s *editionsSave) { reply = s.replyTo(comment, "b2", "EDP-7") })
	refstest.EmptyOldPartTables(t, w.database.Pool)

	everything := w.partWords(textsReader, comment, "b2", reply)
	if got := everything["BlockTexts"]; got != parts[1] {
		t.Errorf("a reader of every project reads the part as %q; want %q", got, parts[1])
	}
	one := model.Actor{Kind: "user", ID: "bob", Viewer: &model.Viewer{Person: "bob", Open: true, AnyPrivate: true, Sees: []string{"EDN"}}}
	shown := ShownCommentBody(*one.Viewer, model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}, parts[1])
	if shown == parts[1] {
		t.Fatalf("the rule hides nothing of %q, so the test shows nothing", shown)
	}
	said := w.partWords(one, comment, "b2", reply)
	if got := said["BlockTexts"]; got != shown {
		t.Errorf("a reader of one project reads the part as %q; want %q", got, shown)
	}
	for read, words := range said {
		if strings.Contains(words, "EDP") {
			t.Errorf("%s shows %q to a reader who does not see EDP", read, words)
		}
	}
}
