package refs

import (
	"context"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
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
	parts := []string{"A", "A", "B 🙂 b", "x\r\ny", "x\ny", "- one\n- two", "- one\n- three", "# Head", "# Head\nunder", "  A", "A b c d e f g", "A b c d e f h", "> said", "`code`", "<details>", "end \t", "[a]: https://example.test"}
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

func (r *randomEditions) indexOwed() {
	r.t.Helper()
	owed := r.read(`select comment_id::text from comment_block_state where owed_at is not null`)
	for _, post := range r.posts {
		if slices.Contains(owed, post.id) {
			r.owner = post.owner
			r.save(func(s *editionsSave) { s.index(post.id) })
		}
	}
}

// TestTextEditionsFollowRandomSaves compares the rows after many saves of every kind, with the texts
// that the follow left to the job done by it.
func TestTextEditionsFollowRandomSaves(t *testing.T) {
	t.Parallel()
	r := newRandomEditions(t, 1)
	for range 5 {
		r.saves(100)
		r.again()
		r.indexOwed()
		r.again()
		r.requireEqual("after random saves")
	}
	if counts := r.requireEqual("at the end"); counts["comments"] < 20 || counts["questions"] < 10 || counts["editions"] < 200 {
		t.Errorf("the comparison read %v, which is too little to prove much", counts)
	}
	r.exec(`delete from text_editions`)
	if err := r.fill(); err != nil {
		t.Fatal(err)
	}
	r.again()
	r.requireEqual("after a fill of the same texts")
}

func (r *randomEditions) moveDocument(ctx context.Context, mostDeadlocks int, begin func(tx pgx.Tx) error) (<-chan error, *atomic.Int64) {
	ended, moves := make(chan error, 1), &atomic.Int64{}
	go func() {
		for deadlocks := 0; ; {
			if err := pgx.BeginFunc(ctx, r.database.Pool, func(tx pgx.Tx) error {
				if err := begin(tx); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `update artifacts set project_key = case project_key when 'EDN' then 'EDP' else 'EDN' end where id = $1`, r.document)
				return err
			}); err != nil {
				if store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) && deadlocks < mostDeadlocks {
					deadlocks++
					continue
				}
				if ctx.Err() != nil {
					err = nil
				}
				ended <- err
				return
			}
			moves.Add(1)
		}
	}()
	return ended, moves
}

// TestTextEditionsFollowSavesBesideChangesOfTheirKeys moves a document to another project while its
// comments and questions are saved. Both take the lock of the document, so a deadlock is a fault.
func TestTextEditionsFollowSavesBesideChangesOfTheirKeys(t *testing.T) {
	t.Parallel()
	r := newRandomEditions(t, 3)
	r.owners = r.owners[1:]
	r.saves(40)
	ctx, stop := context.WithCancel(t.Context())
	moved, moves := r.moveDocument(ctx, 0, func(tx pgx.Tx) error {
		_, err := store.HoldOwner(ctx, tx, store.ArtifactOwner(r.document))
		return err
	})
	for saved := 0; len(moved) == 0 && (saved < 100 || moves.Load() < 20); saved += 10 {
		r.saves(10)
	}
	stop()
	if err := testwait.Receive(t, "the changes of keys", moved); err != nil {
		t.Errorf("change the keys beside saves of the same document: %v", err)
	}
	r.indexOwed()
	r.again()
	r.requireEqual("after saves beside changes of their keys")
	if strays := r.read(`select distinct coalesce(e.project_key, 'none') || ', not ' || a.project_key from text_editions e, artifacts a where a.id = $1 and e.project_key is distinct from a.project_key`, r.document); len(strays) > 0 {
		t.Errorf("rows of text_editions have the project %q of their document", strays)
	}
}

// TestTextEditionsFillBesideSaves fills the table with the texts from before its triggers while saves and
// changes of keys go on. These changes take no lock of the document, so some of them can end in a deadlock.
func TestTextEditionsFillBesideSaves(t *testing.T) {
	t.Parallel()
	r := newRandomEditions(t, 2)
	r.before(func() { r.saves(300) })
	if copied := r.read(`select count(*)::text from text_editions`); !slices.Equal(copied, []string{"0"}) {
		t.Fatalf("before the fill text_editions holds %s rows", copied)
	}
	ctx, stop := context.WithCancel(t.Context())
	moved, _ := r.moveDocument(ctx, 10, func(pgx.Tx) error { return nil })
	filled := make(chan error, 1)
	go func() {
		for range 3 {
			if err := r.fill(); err != nil {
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
	r.indexOwed()
	r.again()
	r.requireEqual("after three fills beside saves")
}
