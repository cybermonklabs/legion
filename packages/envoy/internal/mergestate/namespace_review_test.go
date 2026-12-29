package mergestate

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestReviewDistinctCanonicalRepositoriesDoNotOverwrite(t *testing.T) {
	a := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	b := PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{a: {"s1"}, b: {"s1"}})
	if err := listener.headPushed(a, "main"); err != nil {
		t.Fatal(err)
	}
	if err := listener.headPushed(b, "main"); err != nil {
		t.Fatal(err)
	}
	data, _, err := bucket.Get(Key(a))
	if err != nil {
		t.Fatal(err)
	}
	var got Record
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.PullRequest != a {
		t.Fatalf("signed %s/%s#%s was overwritten by %s/%s#%s at key %s", a.Owner, a.Repo, a.Number, got.Owner, got.Repo, got.Number, Key(a))
	}
}

type namespaceSubscribers struct {
	subject PullRequest
	session string
}

func (s namespaceSubscribers) Sessions(p PullRequest) []string {
	if Topic(p) == Topic(s.subject) {
		session := s.session
		if session == "" {
			session = "s1"
		}
		return []string{session}
	}
	return nil
}
func (s namespaceSubscribers) Subscriptions() ([]Subscription, error) {
	s.subject.TopicOnly = true
	return []Subscription{{PullRequest: s.subject, Sessions: s.Sessions(s.subject)}}, nil
}

type namespaceGitHub struct {
	seen      []PullRequest
	conflicts bool
}

func resolveThenPass(ctx context.Context, reader *Reader) {
	reader.ResolveTopics(ctx)
	reader.Pass(ctx)
}

func (g *namespaceGitHub) MergeStates(_ context.Context, _ int64, pulls []PullRequest) (Read, error) {
	g.seen = append(g.seen, pulls...)
	mergeable := Mergeable
	if g.conflicts {
		mergeable = Conflicting
	}
	return readEach(pulls, Answer{State: "OPEN", Head: "head", Base: "main", Mergeable: mergeable}), nil
}

func TestReviewTopicResolutionKeepsCanonicalStorage(t *testing.T) {
	subject, ok := NamesPullRequest("notifications.github.acme.site_io.pr.1.>")
	if !ok {
		t.Fatal("the subscription was not recognized")
	}
	canonical := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	github := &namespaceGitHub{}
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Installation: byOwner, Now: listener.Now,
		NewResolver: resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) { return []PullRequest{canonical}, nil })}
	resolveThenPass(context.Background(), reader)
	resolveThenPass(context.Background(), reader)
	if len(github.seen) != 1 || github.seen[0] != canonical {
		t.Fatalf("queried %v, want exactly canonical %v", github.seen, canonical)
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	data, _, err := bucket.Get(Key(canonical))
	if err != nil {
		t.Fatal(err)
	}
	var got Record
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.PullRequest != canonical {
		t.Fatalf("canonical record contains %v", got.PullRequest)
	}
	other := PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}
	if err := listener.headPushed(other, "main"); err != nil {
		t.Fatal(err)
	}
	data, _, err = bucket.Get(Key(canonical))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.PullRequest != canonical {
		t.Fatalf("a signed delivery of %v replaced canonical %v with %v", other, canonical, got.PullRequest)
	}
}

func TestReviewNewGenerationDuringTopicResolution(t *testing.T) {
	// A successful old resolution makes the canonical record with the old generation's sessions;
	// discovery leaves it as it is when the new generation resolves, and the next scan finds s2 new
	// to it and owes it a second read. A failed old resolution makes nothing, and the new generation
	// makes the record with both sessions: one read.
	for _, tc := range []struct {
		name  string
		fail  bool
		reads int
	}{{"success", false, 2}, {"failure", true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			subject := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
			canonical := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
			listener, bucket, _ := newTestListener(nil)
			listener.Subscribers = namespaceSubscribers{subject: subject, session: "s1"}
			now := time.Unix(100, 0)
			listener.Now = func() time.Time { return now }
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			before, _ := readRecord(t, bucket, subject)
			github := &namespaceGitHub{}
			reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Installation: byOwner, Now: listener.Now}
			reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
				now = now.Add(time.Second)
				listener.Subscribers = namespaceSubscribers{subject: subject, session: "s2"}
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				if tc.fail {
					return nil, errors.New("injected resolution error")
				}
				return []PullRequest{canonical}, nil
			})
			resolveThenPass(context.Background(), reader)
			newer, _ := readRecord(t, bucket, subject)
			if newer.OwedSeq <= before.OwedSeq || newer.Resolved || !newer.Due(now) {
				t.Fatalf("old resolution delayed or settled the new request: before=%+v after=%+v", before, newer)
			}
			reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) { return []PullRequest{canonical}, nil })
			resolveThenPass(context.Background(), reader)
			resolveThenPass(context.Background(), reader)
			resolved, _ := readRecord(t, bucket, subject)
			if !resolved.Resolved {
				t.Fatal("the current generation did not resolve")
			}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			canon, _ := readRecord(t, bucket, canonical)
			if canon.InterestUntil < newer.InterestUntil {
				t.Fatal("the new interest lease was lost")
			}
			sawNewSession := false
			for _, session := range canon.Observed {
				sawNewSession = sawNewSession || session == "s2"
			}
			if !sawNewSession {
				t.Fatal("the scan after resolution lost the observed new session")
			}
			if _, _, err := bucket.Get(Key(subject)); err != nil {
				t.Fatalf("resolved discovery marker was not retained: %v", err)
			}
			if _, _, err := bucket.Get(Key(canonical)); err != nil {
				t.Fatalf("retirement lost the canonical record: %v", err)
			}
			now = now.Add(QuerySpacing)
			resolveThenPass(context.Background(), reader)
			if len(github.seen) != tc.reads {
				t.Fatalf("got %d reads, want %d", len(github.seen), tc.reads)
			}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			resolveThenPass(context.Background(), reader)
			if len(github.seen) != tc.reads {
				t.Fatal("a steady scan invented a fresh session")
			}
		})
	}
}

func TestReviewTopicRequestRetiredDuringResolutionMakesNoUnsubscribedRead(t *testing.T) {
	// A discovery that outlives its topic record makes no read with no subscriber. When a new
	// session makes the topic record again while that discovery still holds its old catalog, the old
	// discovery neither settles nor delays the new record, whether it succeeds or fails: the new
	// record stays due, and its own discovery finds the repository that became available.
	for _, tc := range []struct {
		name           string
		recreate, fail bool
	}{
		{"the topic record stays removed", false, false},
		{"a new session makes the topic record again and the old discovery succeeds", true, false},
		{"a new session makes the topic record again and the old discovery fails", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subject := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
			canonical := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
			added := PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}
			listener, bucket, _ := newTestListener(nil)
			listener.Subscribers = namespaceSubscribers{subject: subject}
			now := time.Unix(100, 0)
			listener.Now = func() time.Time { return now }
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			if _, _, err := bucket.Get(Key(subject)); err != nil {
				t.Fatal(err)
			}
			github := &namespaceGitHub{}
			lookups := 0
			reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Installation: byOwner, Now: listener.Now,
				NewResolver: resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
					lookups++
					if lookups > 1 {
						return []PullRequest{canonical, added}, nil
					}
					listener.Subscribers = staticSubscribers{}
					now = now.Add(3*ScanInterval + time.Second)
					if err := listener.Scan(); err != nil {
						t.Fatal(err)
					}
					if tc.recreate {
						if _, _, err := bucket.Get(Key(subject)); !errors.Is(err, nats.ErrKeyNotFound) {
							t.Fatalf("control: the scan kept the topic record of the session that left: %v", err)
						}
						// acme/site_io becomes available to the App, and a new session makes the topic
						// record again while this discovery still holds its old catalog.
						listener.Subscribers = namespaceSubscribers{subject: subject, session: "s2"}
						if err := listener.Scan(); err != nil {
							t.Fatal(err)
						}
					}
					if tc.fail {
						return nil, ErrNoInstalledRepository
					}
					return []PullRequest{canonical}, nil
				})}
			resolveThenPass(context.Background(), reader)
			if !tc.recreate {
				resolveThenPass(context.Background(), reader)
				if _, _, err := bucket.Get(Key(subject)); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Fatalf("resolution recreated a retired topic request: %v", err)
				}
				if len(github.seen) != 0 {
					t.Fatalf("read without a subscriber: %v", github.seen)
				}
				return
			}
			if marker, kept := readRecord(t, bucket, subject); !kept || marker.Resolved || !marker.Due(now) {
				t.Fatalf("the old discovery settled or delayed the topic record a new session made: %+v", marker)
			}
			resolveThenPass(context.Background(), reader)
			resolveThenPass(context.Background(), reader)
			read := false
			for _, p := range github.seen {
				read = read || p == added
			}
			if lookups != 2 || !read {
				t.Fatalf("the topic was resolved %d times in all and GitHub read %v, want 2 and %s/%s#%s", lookups, github.seen, added.Owner, added.Repo, added.Number)
			}
		})
	}
}

func TestReviewAmbiguousTopicDiscoveryTellsEveryRepository(t *testing.T) {
	for _, tc := range []struct {
		name  string
		known bool
	}{{"none-known", false}, {"one-canonical-known", true}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			subject := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
			a := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
			b := PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}
			w.listener.Subscribers = namespaceSubscribers{subject: subject}
			followForReview(t, w, 1)
			if tc.known {
				if err := w.listener.headPushed(a, "main"); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.listener.Scan(); err != nil {
				t.Fatal(err)
			}
			github := &namespaceGitHub{conflicts: true}
			resolutions := 0
			reader := &Reader{Bucket: func() (Bucket, error) { return w.bucket, nil }, GitHub: github, Installation: byOwner, Now: w.listener.Now,
				NewResolver: resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
					resolutions++
					return []PullRequest{a, b}, nil
				})}
			resolveThenPass(context.Background(), reader)
			resolveThenPass(context.Background(), reader)
			w.clock = w.clock.Add(ConfirmWait)
			if err := w.listener.Scan(); err != nil {
				t.Fatal(err)
			}
			resolveThenPass(context.Background(), reader)
			if err := w.listener.PublishPending(context.Background()); err != nil {
				t.Fatal(err)
			}
			for _, session := range []int{1, 2} {
				if session == 2 {
					followForReview(t, w, session)
					w.listener.Subscribers = namespaceSubscribers{subject: subject, session: "s2"}
					if err := w.listener.Scan(); err != nil {
						t.Fatal(err)
					}
					resolveThenPass(context.Background(), reader)
				}
				messages, err := fetchCopies(testwait.Context(t), w.stream.consumers[session], 2)
				if err != nil || len(messages) != 2 {
					t.Fatalf("late session %d consumed %d copies, want both repositories: %v", session, len(messages), err)
				}
				seen := map[string]bool{}
				for _, message := range messages {
					var envelope contracts.Envelope
					if err := json.Unmarshal(message.Data, &envelope); err != nil {
						t.Fatal(err)
					}
					var payload Payload
					if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
						t.Fatal(err)
					}
					if payload.Number != "1" || payload.HeadSHA != "head" || seen[payload.Repo] {
						t.Fatalf("wrong or repeated copy: %+v", payload)
					}
					seen[payload.Repo] = true
					if err := message.AckSync(); err != nil {
						t.Fatal(err)
					}
				}
				if !seen["acme/site.io"] || !seen["acme/site_io"] {
					t.Fatalf("wrong canonical receipts: %v", seen)
				}
			}
			for range 3 {
				if err := w.listener.Scan(); err != nil {
					t.Fatal(err)
				}
				resolveThenPass(context.Background(), reader)
			}
			if resolutions != 2 {
				t.Fatalf("resolved discovery %d times, want once for each newly observed session", resolutions)
			}
			for _, canonical := range []PullRequest{a, b} {
				reads := 0
				for _, p := range github.seen {
					if p == canonical {
						reads++
					}
				}
				if reads != 2 {
					t.Fatalf("read canonical %v %d times, want two confirmations", canonical, reads)
				}
			}
			w.listener.Subscribers = staticSubscribers{}
			w.clock = w.clock.Add(3*ScanInterval + time.Second)
			if err := w.listener.Scan(); err != nil {
				t.Fatal(err)
			}
			if _, _, err := w.bucket.Get(Key(subject)); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("inactive discovery marker was not retired: %v", err)
			}
			t.Log("both late sessions consumed one copy for each canonical repository; discovery ran once per session and expired after departure")
		})
	}
}

func resolverForPass(resolve RepositoryResolver) func() RepositoryResolver {
	return func() RepositoryResolver { return resolve }
}

func TestReviewOneRepositoryResolverSnapshotPerPass(t *testing.T) {
	now := time.Unix(100, 0)
	bucket := newMemBucket()
	var topics []PullRequest
	for _, number := range []string{"1", "2"} {
		p := PullRequest{Owner: "acme", Repo: "repo", Number: number, TopicOnly: true}
		topics = append(topics, p)
		if _, _, err := update(bucket, p, true, func(rec *Record) error {
			rec.Owe("")
			rec.InterestUntil = now.Add(3 * ScanInterval).UnixMilli()
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	factories, resolutions := 0, 0
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: &namespaceGitHub{}, Installation: byOwner, Now: func() time.Time { return now },
		NewResolver: func() RepositoryResolver {
			factories++
			return func(_ context.Context, p PullRequest) ([]PullRequest, error) {
				resolutions++
				p.TopicOnly = false
				return []PullRequest{p}, nil
			}
		}}
	resolveThenPass(context.Background(), reader)
	resolveThenPass(context.Background(), reader)
	if factories != 1 || resolutions != 2 {
		t.Fatalf("first pass: factories=%d resolutions=%d, want 1 and 2", factories, resolutions)
	}
	for _, p := range topics {
		if _, _, err := update(bucket, p, false, func(rec *Record) error { rec.Owe(""); rec.Resolved = false; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	resolveThenPass(context.Background(), reader)
	if factories != 2 || resolutions != 4 {
		t.Fatalf("next discovery pass: factories=%d resolutions=%d, want 2 and 4", factories, resolutions)
	}
}

func TestReviewLaterSessionRefreshesCanonicalDiscovery(t *testing.T) {
	subject := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	first := PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}
	added := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	listener, bucket, _ := newTestListener(nil)
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	listener.Subscribers = namespaceSubscribers{subject: subject}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	github := &namespaceGitHub{}
	catalog := []PullRequest{first}
	resolutions := 0
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Installation: byOwner, Now: listener.Now,
		NewResolver: resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
			resolutions++
			return catalog, nil
		})}
	resolveThenPass(context.Background(), reader)
	resolveThenPass(context.Background(), reader)
	if resolutions != 1 || len(github.seen) != 1 {
		t.Fatalf("initial discovery: resolutions=%d reads=%v", resolutions, github.seen)
	}
	catalog = append(catalog, added)
	listener.Subscribers = namespaceSubscribers{subject: subject, session: "s2"}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		now = now.Add(QuerySpacing)
		resolveThenPass(context.Background(), reader)
	}
	if resolutions != 2 {
		t.Fatalf("new session kept an older session's resolved catalog: resolutions=%d, want 2", resolutions)
	}
	found := false
	for _, p := range github.seen {
		found = found || p == added
	}
	if !found {
		t.Fatalf("new session never read the newly discoverable canonical repository: %v", github.seen)
	}
}
