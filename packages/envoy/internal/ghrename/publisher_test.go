package ghrename

import (
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

type recordingBus struct {
	published []contracts.Envelope
	calls     int
	failOn    int
	failWith  error
}

func (b *recordingBus) publish(item contracts.Envelope) error {
	b.calls++
	if b.failOn == b.calls {
		return b.failWith
	}
	b.published = append(b.published, item)
	return nil
}

func (b *recordingBus) Publish(item contracts.Envelope) error { return b.publish(item) }

func (b *recordingBus) PublishEachWithin(_ context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	if err := b.publish(item); err != nil {
		return err
	}
	if published != nil {
		published(item.Topic, false, false)
	}
	return nil
}

func (b *recordingBus) MaxPayload(context.Context) (int64, bool) { return 1 << 20, true }

func (b *recordingBus) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, _, _ string, published func(string, bool, bool, int)) (uint64, error) {
	if err := b.PublishEachWithin(ctx, item, nil); err != nil {
		return 0, err
	}
	if published != nil {
		published(item.Topic, false, false, 0)
	}
	return uint64(b.calls), nil
}

func (b *recordingBus) PublishStoredOnceWithin(ctx context.Context, item contracts.Envelope, _ string) (uint64, error) {
	if err := b.PublishEachWithin(ctx, item, nil); err != nil {
		return 0, err
	}
	return uint64(b.calls), nil
}

func (b *recordingBus) PublishCICopyWithin(ctx context.Context, item contracts.Envelope, privateKey string, _ int64, published func(string, bool, bool, int)) (uint64, error) {
	return b.PublishStoredEachWithin(ctx, item, "", privateKey, published)
}

func (b *recordingBus) CIStreamInfoWithin(context.Context, string) (bus.NotificationStreamState, error) {
	return bus.NotificationStreamState{}, nil
}

func (b *recordingBus) topics() []string {
	var topics []string
	for _, item := range b.published {
		topics = append(topics, item.Topic)
	}
	return topics
}

var publishMethods = []struct {
	name    string
	publish func(*Publisher, contracts.Envelope) error
}{
	{"Publish", func(p *Publisher, item contracts.Envelope) error { return p.Publish(item) }},
	{"PublishEachWithin", func(p *Publisher, item contracts.Envelope) error {
		return p.PublishEachWithin(context.Background(), item, nil)
	}},
}

func testEnvelope(topic string) contracts.Envelope {
	expires, kept := int64(1700000600000), int64(1700000500000)
	return contracts.Envelope{
		EventID:        "evt_01HQ8ZZZZZZZZZZZZZZZZZZZZZ",
		Source:         "github",
		SourceEventID:  "d34db33f-0000-4000-8000-000000000001",
		SourceSession:  "ses_source",
		Topic:          topic,
		DedupeKey:      "github.d34db33f-0000-4000-8000-000000000001",
		IssuedAt:       1700000400000,
		ExpiresAt:      &expires,
		KeptAt:         &kept,
		PayloadSummary: "sjawhar commented on pr 7706",
		PayloadRef:     "payloads/7706",
		Payload:        `{"action":"created"}`,
		TraceID:        "trace-7706",
		Sender:         &contracts.EnvelopeSender{SessionID: "ses_sender", Machine: "mach", Roles: []string{"reviewer"}},
		InReplyTo:      "evt_01HQ8YYYYYYYYYYYYYYYYYYYYY",
		Supersedes:     "evt_01HQ8XXXXXXXXXXXXXXXXXXXXX",
		Urgency:        "normal",
		ExpectsReply:   contracts.ExpectsReplyOptional,
		GithubEvent:    "issue_comment",
		GithubBody:     `{"action":"created","comment":{"body":"looks good"}}`,
		GithubBodyOmitted: &contracts.EnvelopeGithubBodyOmitted{
			BodyOmitted: "a test marker", BodyBytes: 2 << 20, Event: "issue_comment", Delivery: "d34db33f-0000-4000-8000-000000000001",
			Repository: "cybermonklabs/legion", ObjectID: "1", Number: "7706",
		},
	}
}

func mustParse(t *testing.T, value string) Renames {
	t.Helper()
	renames, err := Parse(value)
	if err != nil {
		t.Fatalf("Parse(%q) refused the value: %v, want the pairs it holds", value, err)
	}
	return renames
}

type duplicateBus struct {
	recordingBus
	held, resent []string
}

func (b *duplicateBus) PublishEachWithin(_ context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	if err := b.publish(item); err != nil {
		return err
	}
	if published != nil {
		published(item.Topic, slices.Contains(b.held, item.Topic), slices.Contains(b.resent, item.Topic))
	}
	return nil
}

func TestPublisherReportsEachTopicWithItsOwnAnswer(t *testing.T) {
	const (
		current = "notifications.github.cybermonklabs.legion.pr.7706"
		former  = "notifications.github.sjawhar.legion.pr.7706"
	)
	for _, c := range []struct {
		name         string
		held, resent []string
		failOn       int
		want         []string
	}{
		{name: "neither held", want: []string{current + " stored", former + " stored"}},
		{name: "the envelope held", held: []string{current}, want: []string{current + " duplicate", former + " stored"}},
		{name: "only the copy held", held: []string{former}, want: []string{current + " stored", former + " duplicate"}},
		{name: "the copy's resend held", held: []string{former}, resent: []string{former}, want: []string{current + " stored", former + " duplicate resent"}},
		{name: "the copy fails", failOn: 2, want: []string{current + " stored"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			bus := &duplicateBus{held: c.held, resent: c.resent}
			bus.failOn, bus.failWith = c.failOn, errors.New("refused")
			p := Publishing(bus, mustParse(t, "sjawhar/legion=cybermonklabs/legion"), nil)
			var reported []string
			err := p.PublishEachWithin(context.Background(), testEnvelope(current), func(topic string, duplicate, resent bool) {
				answer := topic + " stored"
				if duplicate {
					answer = topic + " duplicate"
				}
				if resent {
					answer += " resent"
				}
				reported = append(reported, answer)
			})
			if (err != nil) != (c.failOn != 0) {
				t.Fatalf("PublishEachWithin = %v, want an error only when the copy fails", err)
			}
			if !slices.Equal(reported, c.want) {
				t.Fatalf("reported %q, want %q", reported, c.want)
			}
		})
	}
}

func TestPublisherFansOutToTheFormerName(t *testing.T) {
	const pair = "sjawhar/legion=cybermonklabs/legion"

	cases := []struct {
		name    string
		renames string
		topic   string
		want    []string
	}{
		{
			name:    "a pair names the repository",
			renames: pair,
			topic:   "notifications.github.cybermonklabs.legion.pr.7706",
			want: []string{
				"notifications.github.cybermonklabs.legion.pr.7706",
				"notifications.github.sjawhar.legion.pr.7706",
			},
		},
		{
			name:    "a mention copy of the same repository",
			renames: pair,
			topic:   "notifications.github.cybermonklabs.legion.pr.7706.mention",
			want: []string{
				"notifications.github.cybermonklabs.legion.pr.7706.mention",
				"notifications.github.sjawhar.legion.pr.7706.mention",
			},
		},
		{
			name:    "no pair configured",
			renames: "",
			topic:   "notifications.github.cybermonklabs.legion.pr.7706",
			want:    []string{"notifications.github.cybermonklabs.legion.pr.7706"},
		},
		{
			name:    "a topic no pair names",
			renames: pair,
			topic:   "notifications.github.acme.site.pr.1",
			want:    []string{"notifications.github.acme.site.pr.1"},
		},
		{
			name:    "the former name itself, which is never rewritten again",
			renames: pair,
			topic:   "notifications.github.sjawhar.legion.pr.7706",
			want:    []string{"notifications.github.sjawhar.legion.pr.7706"},
		},
		{
			name:    "a topic of another source",
			renames: pair,
			topic:   "notifications.slack.c0123456789.thread",
			want:    []string{"notifications.slack.c0123456789.thread"},
		},
	}

	for _, tc := range cases {
		for _, method := range publishMethods {
			t.Run(tc.name+"/"+method.name, func(t *testing.T) {
				bus := &recordingBus{}
				publisher := Publishing(bus, mustParse(t, tc.renames), logging.NewWithWriter("test", &logtest.Buffer{}))

				if err := method.publish(publisher, testEnvelope(tc.topic)); err != nil {
					t.Fatalf("%s of %q: %v, want the publish to succeed", method.name, tc.topic, err)
				}

				got := bus.topics()
				if len(got) != len(tc.want) || bus.calls != len(tc.want) {
					t.Fatalf("%s of %q put %v on the bus in %d calls, want %v in %d",
						method.name, tc.topic, got, bus.calls, tc.want, len(tc.want))
				}
				for i, want := range tc.want {
					if got[i] != want {
						t.Errorf("%s of %q: publish %d went to %q, want %q (the envelope's own topic goes first, its copy second)",
							method.name, tc.topic, i+1, got[i], want)
					}
				}
			})
		}
	}
}

func TestPublisherCopyDiffersOnlyInTopic(t *testing.T) {
	for _, method := range publishMethods {
		t.Run(method.name, func(t *testing.T) {
			bus := &recordingBus{}
			publisher := Publishing(bus, mustParse(t, "sjawhar/legion=cybermonklabs/legion"), logging.NewWithWriter("test", io.Discard))
			item := testEnvelope("notifications.github.cybermonklabs.legion.pr.7706.mention")

			if err := method.publish(publisher, item); err != nil {
				t.Fatalf("%s: %v, want the publish to succeed", method.name, err)
			}

			if len(bus.published) != 2 {
				t.Fatalf("%s put %v on the bus, want the envelope and its copy", method.name, bus.topics())
			}
			original, copied := bus.published[0], bus.published[1]
			if !reflect.DeepEqual(original, item) {
				t.Errorf("%s published %+v as the original, want the envelope it was given, %+v", method.name, original, item)
			}
			if copied.Topic != "notifications.github.sjawhar.legion.pr.7706.mention" {
				t.Errorf("%s published the copy on %q, want the same subject under the former name", method.name, copied.Topic)
			}
			equalised := copied
			equalised.Topic = original.Topic
			if !reflect.DeepEqual(equalised, original) {
				t.Errorf("%s published a copy differing from its envelope in more than Topic:\ncopy     %+v\nenvelope %+v",
					method.name, copied, original)
			}
		})
	}
}

func TestPublisherFailures(t *testing.T) {
	errOriginal := errors.New("the original was refused")
	errCopy := errors.New("the copy was refused")

	cases := []struct {
		name       string
		failOn     int
		failWith   error
		wantErr    error
		wantCalls  int
		wantTopics []string
	}{
		{
			name:       "the original fails",
			failOn:     1,
			failWith:   errOriginal,
			wantErr:    errOriginal,
			wantCalls:  1,
			wantTopics: nil,
		},
		{
			name:       "the copy fails",
			failOn:     2,
			failWith:   errCopy,
			wantErr:    errCopy,
			wantCalls:  2,
			wantTopics: []string{"notifications.github.cybermonklabs.legion.pr.7706"},
		},
	}

	for _, tc := range cases {
		for _, method := range publishMethods {
			t.Run(tc.name+"/"+method.name, func(t *testing.T) {
				bus := &recordingBus{failOn: tc.failOn, failWith: tc.failWith}
				publisher := Publishing(bus, mustParse(t, "sjawhar/legion=cybermonklabs/legion"), logging.NewWithWriter("test", io.Discard))

				err := method.publish(publisher, testEnvelope("notifications.github.cybermonklabs.legion.pr.7706"))

				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("%s with publish %d failing returned %v, want %v", method.name, tc.failOn, err, tc.wantErr)
				}
				if bus.calls != tc.wantCalls {
					t.Errorf("%s with publish %d failing made %d calls, want %d", method.name, tc.failOn, bus.calls, tc.wantCalls)
				}
				got := bus.topics()
				if len(got) != len(tc.wantTopics) {
					t.Fatalf("%s with publish %d failing left %v on the bus, want %v", method.name, tc.failOn, got, tc.wantTopics)
				}
				for i, want := range tc.wantTopics {
					if got[i] != want {
						t.Errorf("%s with publish %d failing: publish %d went to %q, want %q", method.name, tc.failOn, i+1, got[i], want)
					}
				}
			})
		}
	}
}

func TestPublisherDeclinedRewriteIsLoggedOnce(t *testing.T) {
	const renames = "acme/a-much-longer-former-name=acme/new"
	const current = "notifications.github.acme.new"
	const former = "notifications.github.acme.a-much-longer-former-name"

	cases := []struct {
		name     string
		length   int
		declined bool
	}{
		{name: "a rewrite of exactly SubjectMaxBytes", length: contracts.SubjectMaxBytes},
		{name: "a rewrite one byte past SubjectMaxBytes", length: contracts.SubjectMaxBytes + 1, declined: true},
	}

	for _, tc := range cases {
		for _, method := range publishMethods {
			t.Run(tc.name+"/"+method.name, func(t *testing.T) {
				tail := strings.Repeat("a", tc.length-len(former)-1)
				topic := current + "." + tail
				want := []string{topic, former + "." + tail}
				if tc.declined {
					want = want[:1]
				}

				var logged logtest.Buffer
				bus := &recordingBus{}
				publisher := Publishing(bus, mustParse(t, renames), logging.NewWithWriter("test", &logged))

				if err := method.publish(publisher, testEnvelope(topic)); err != nil {
					t.Fatalf("%s of a subject whose rewrite is %d bytes: %v, want the envelope's own publish to succeed",
						method.name, tc.length, err)
				}

				got := bus.topics()
				if len(got) != len(want) || bus.calls != len(want) {
					t.Fatalf("%s of a subject whose rewrite is %d bytes put %v on the bus in %d calls, want %d of them",
						method.name, tc.length, got, bus.calls, len(want))
				}
				for i, subject := range want {
					if got[i] != subject {
						t.Errorf("%s of a subject whose rewrite is %d bytes: publish %d went to %.60q… (%d bytes), want %.60q… (%d bytes)",
							method.name, tc.length, i+1, got[i], len(got[i]), subject, len(subject))
					}
				}

				if !tc.declined {
					if logged.Len() != 0 {
						t.Errorf("%s of a rewrite of exactly %d bytes logged %q, want nothing: the copy went out",
							method.name, contracts.SubjectMaxBytes, logged.String())
					}
					return
				}
				lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
				if logged.Len() == 0 || len(lines) != 1 {
					t.Fatalf("%s of a subject whose rewrite is too long logged %d lines (%q), want one naming the pair",
						method.name, len(lines), logged.String())
				}
				for _, want := range []string{"acme/a-much-longer-former-name", "acme/new"} {
					if !strings.Contains(lines[0], want) {
						t.Errorf("%s logged %q, want a line naming %q, the pair whose copy was skipped", method.name, lines[0], want)
					}
				}
			})
		}
	}
}
