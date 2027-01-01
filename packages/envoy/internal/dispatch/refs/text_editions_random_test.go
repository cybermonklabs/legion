package refs

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type randomPost struct {
	id      string
	owner   store.Owner
	body    string
	deleted bool
}

type randomEditions struct {
	*editionsWorld
	random *rand.Rand
	owners []store.Owner
	posts  []*randomPost
	asks   []*model.Ask
}

func newRandomEditions(t *testing.T, seed uint64) *randomEditions {
	w := newEditionsWorld(t)
	return &randomEditions{
		editionsWorld: w, random: rand.New(rand.NewPCG(10504, seed)),
		owners: []store.Owner{store.IssueOwner("EDN-1"), store.ArtifactOwner(w.document)},
	}
}

func (r *randomEditions) body() string {
	parts := []string{"A", "A", "B 🙂 b", "x\r\ny", "x\ny", "- one\n- two", "- one\n- three", "# Head", "# Head\nunder", "  A", "A b c d e f g", "A b c d e f h", "> said", "`code`", "[a]: https://example.test"}
	body := strings.Repeat("\n", r.random.IntN(2))
	for range 1 + r.random.IntN(5) {
		body += parts[r.random.IntN(len(parts))] + []string{"\n\n", "\n\n", "\n \n", "\r\n\r\n", "\n"}[r.random.IntN(5)]
	}
	if r.random.IntN(2) == 0 {
		return strings.TrimSpace(body)
	}
	return body
}

func (r *randomEditions) savePost() {
	if len(r.posts) == 0 || r.random.IntN(8) == 0 {
		post := &randomPost{owner: r.owner, body: r.body()}
		r.save(func(s *editionsSave) {
			post.id = s.post(post.body)
			if r.random.IntN(6) > 0 {
				s.index(post.id)
			}
		})
		r.posts = append(r.posts, post)
		return
	}
	post := r.posts[r.random.IntN(len(r.posts))]
	if post.deleted || !slices.Contains(r.owners, post.owner) {
		return
	}
	r.owner = post.owner
	r.save(func(s *editionsSave) {
		switch r.random.IntN(20) {
		case 0:
			s.index(post.id)
			s.remove(post.id)
			post.deleted = true
			return
		case 1:
			s.exec(`delete from comments where id = $1`, post.id)
			post.deleted = true
			return
		case 2:
			s.reword(post.id, post.body)
		case 3, 4:
			post.body += strings.Repeat(" ", 1+r.random.IntN(3))
			s.reword(post.id, post.body)
		case 5:
			post.body = r.body()
			s.reword(post.id, post.body)
			s.index(post.id)
			post.body = r.body()
			s.reword(post.id, post.body)
		default:
			post.body = r.body()
			s.reword(post.id, post.body)
		}
		if r.random.IntN(6) > 0 {
			s.index(post.id)
		}
	})
}

func (r *randomEditions) saveAsk() {
	labels := func() []string {
		all := []string{"yes", "no", "no", "later — after the release", "later"}
		r.random.Shuffle(len(all), func(first, second int) { all[first], all[second] = all[second], all[first] })
		return all[:r.random.IntN(len(all))]
	}
	questions := []string{"Which?", "Why?", "Which\r\none?", "Which\none?"}
	question := questions[r.random.IntN(len(questions))]
	if len(r.asks) == 0 || r.random.IntN(6) == 0 {
		r.save(func(s *editionsSave) { r.asks = append(r.asks, s.open(question, labels()...)) })
		return
	}
	ask := r.asks[r.random.IntN(len(r.asks))]
	owner := *store.OwnerOf(ask.IssueKey, ask.ArtifactID)
	if !slices.Contains(r.owners, owner) {
		return
	}
	r.owner = owner
	r.save(func(s *editionsSave) {
		again := 1 + r.random.IntN(2)
		for range again {
			if r.random.IntN(4) == 0 {
				s.answer(ask, []string{"bob", "carol"}[r.random.IntN(2)], []string{"", "fine"}[r.random.IntN(2)], "yes")
			} else {
				s.rewordAsk(ask, question, labels()...)
			}
		}
	})
}

func (r *randomEditions) saves(count int) {
	r.t.Helper()
	for range count {
		r.owner = r.owners[r.random.IntN(len(r.owners))]
		if r.random.IntN(4) == 0 {
			r.saveAsk()
		} else {
			r.savePost()
		}
	}
}

func (w *editionsWorld) requireEqual(what string) map[string]int64 {
	w.t.Helper()
	var place json.RawMessage
	var differs []store.OpenTableCopyItem
	counts := map[string]int64{}
	waits := false
	for done := false; !done; {
		if err := w.step(func(tx pgx.Tx) error {
			compared, err := (&TextEditions{}).Compare(w.t.Context(), tx, place)
			place, done, waits, differs = compared.Next, compared.Done, waits || compared.Waits, append(differs, compared.Differs...)
			for name, count := range compared.Counts {
				counts[name] += count
			}
			return err
		}); err != nil {
			w.t.Fatalf("%s: compare text_editions: %v", what, err)
		}
	}
	for _, item := range differs[:min(len(differs), 5)] {
		w.t.Errorf("%s: %s %s differs in %s\n\t%s", what, item.Kind, item.ID, item.Detail, strings.Join(w.editions(item.Kind, item.ID), "\n\t"))
	}
	if open := w.read(`select concat_ws(' ', kind, id, why, detail) from table_copy_open`); waits || len(open) > 0 {
		w.t.Errorf("%s: the comparison waits for the texts %q", what, open)
	}
	if len(differs) > 0 {
		w.t.Fatalf("%s: %d texts differ", what, len(differs))
	}
	return counts
}

// TestTextEditionsFollowRandomSaves compares the rows after many saves of every kind, with the texts
// that the follow left to the job done by it.
func TestTextEditionsFollowRandomSaves(t *testing.T) {
	t.Parallel()
	r := newRandomEditions(t, 1)
	for range 5 {
		r.saves(100)
		r.again()
		r.requireEqual("after random saves")
	}
	if counts := r.requireEqual("at the end"); counts["comments"] < 20 || counts["questions"] < 10 || counts["editions"] < 200 {
		t.Errorf("the comparison read %v, which is too little to prove much", counts)
	}
	r.exec(`delete from text_editions`)
	if _, err := r.fill(); err != nil {
		t.Fatal(err)
	}
	r.requireEqual("after a fill of the same texts")
}

// TestTextEditionsFillBesideSaves fills the table with the texts from before its triggers while saves and
// changes of keys go on.
func TestTextEditionsFillBesideSaves(t *testing.T) {
	t.Parallel()
	r := newRandomEditions(t, 2)
	r.before(func() { r.saves(300) })
	if copied := r.read(`select count(*)::text from text_editions`); !slices.Equal(copied, []string{"0"}) {
		t.Fatalf("before the fill text_editions holds %s rows", copied)
	}
	ctx, stop := context.WithCancel(t.Context())
	moved := make(chan error, 1)
	go func() {
		for {
			if _, err := r.database.Pool.Exec(ctx, `update artifacts set project_key = case project_key when 'EDN' then 'EDP' else 'EDN' end where id = $1`, r.document); err != nil {
				if ctx.Err() != nil {
					err = nil
				}
				moved <- err
				return
			}
		}
	}()
	filled := make(chan error, 1)
	go func() {
		for range 3 {
			if _, err := r.fill(); err != nil {
				filled <- err
				return
			}
		}
		filled <- nil
	}()
	r.owners = r.owners[:1]
	for len(filled) == 0 {
		r.saves(5)
	}
	if err := testwait.Receive(t, "the fill beside the saves", filled); err != nil {
		t.Errorf("fill beside saves: %v", err)
	}
	stop()
	if err := testwait.Receive(t, "the changes of keys", moved); err != nil {
		t.Errorf("change the keys beside saves: %v", err)
	}
	r.again()
	r.requireEqual("after three fills beside saves")
}
