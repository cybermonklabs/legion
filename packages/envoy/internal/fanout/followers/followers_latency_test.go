//go:build natslive

package followers

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

var sampleLength = flag.Duration("followers.sample", 50*time.Second, "how long the latency test asks its 40 questions a second")

const (
	latencySessions = 21_700
	askedASecond    = 40
	latencyLimit    = 500 * time.Millisecond
	onTimeOf        = 2_000
	leastTopics     = 3
	longListsTopic  = "notifications.team.longlists"
)

func latencySession(i int) string {
	return fmt.Sprintf("01a2%04x-%04x-7%03x-8%03x-%012x", i>>16, i&0xffff, i%4096, i*7%4096, i*2_654_435_761)
}

var listLengths = []struct{ above, topics float64 }{
	{1.0 / latencySessions, 791}, {0.01, 269}, {0.1, 41}, {0.25, 20}, {0.5, 4}, {1, leastTopics},
}

// latencyTopics is the length of the list of session i, spread over the sessions as README.md says.
func latencyTopics(i int) int {
	above := float64(i*7_919%latencySessions+1) / latencySessions
	next := 1
	for above > listLengths[next].above {
		next++
	}
	from, to := listLengths[next-1], listLengths[next]
	slope := math.Log(to.topics/from.topics) / math.Log(to.above/from.above)
	return max(leastTopics, int(math.Round(from.topics*math.Pow(above/from.above, slope))))
}

func latencyList(i int) listText {
	own := fmt.Sprintf("P%02d", i%40)
	topics := []string{
		fmt.Sprintf("notifications.dispatch.issue.%s-%d", own, i/40),
		fmt.Sprintf("notifications.team.team%02d", i%50),
		fmt.Sprintf("notifications.github.org.repo%03d.>", i%300),
	}
	if i%10 == 0 {
		topics = append(topics, "notifications.dispatch.issue.*", "notifications.github.org.*.ci.>")
	}
	length := latencyTopics(i)
	if length >= 269 {
		topics = append(topics, longListsTopic)
	}
	for next := len(topics); next < length; next++ {
		topics = append(topics, fmt.Sprintf("notifications.dispatch.issue.P%02d-%d", (i+next)%40, (i*31+next*17)%20_000))
	}
	projects := []string{own}
	for next := range i % 5 {
		projects = append(projects, fmt.Sprintf("P%02d", (i+next*7+1)%40))
	}
	return listOf(latencySession(i), fmt.Sprintf("legion-p%02d", i%40), projects, topics)
}

func latencyQuestions(t *testing.T) [][]byte {
	t.Helper()
	var questions [][]byte
	for _, topic := range []string{
		"notifications.dispatch.issue.P07-3", "notifications.team.team07",
		"notifications.github.org.repo007.pr.12.comment", "notifications.github.org.repo008.ci.run", longListsTopic,
	} {
		text, err := native.FanoutQuestion{V: native.FanoutQuestionVersion, Requester: native.FanoutRequester{Sees: native.FanoutSeesPublic, Projects: []string{"P01", "P02", "P03"}}, Topic: topic}.Encode()
		if err != nil {
			t.Fatal(err)
		}
		questions = append(questions, text)
	}
	return questions
}

func loadLists(t *testing.T, memories ...*memory) {
	t.Helper()
	encoded := make([][]byte, latencySessions)
	for i := range encoded {
		text, err := json.Marshal(latencyList(i))
		if err != nil {
			t.Fatal(err)
		}
		encoded[i] = text
	}
	var loading sync.WaitGroup
	for _, m := range memories {
		loading.Go(func() {
			decoded := make(map[string]route.ListEntry, len(encoded))
			for i, body := range encoded {
				entry, err := decodeList(body)
				if err != nil {
					t.Errorf("list %d: %v", i, err)
					return
				}
				decoded[native.SessionListPrefix+latencySession(i)] = entry
			}
			for slice, s := range m.slices {
				s.decoded = decoded
				for i, body := range encoded {
					if err := s.apply(native.SessionListPrefix+latencySession(i), body); err != nil {
						t.Errorf("slice %d, list %d: %v", slice, i, err)
						return
					}
				}
			}
		})
	}
	loading.Wait()
	if t.Failed() {
		t.FailNow()
	}
}

type arrivals struct {
	mu     sync.Mutex
	sent   []time.Time
	took   [native.FanoutSlices][]time.Duration
	fences int
	done   chan struct{}
	fault  string
}

func (a *arrivals) hear(msg *nats.Msg) {
	at := time.Now()
	var question, slice int
	_, fenced := fmt.Sscanf(msg.Subject, natsgrant.FanoutDispatchAnswers+".sample.%d", &question)
	_, headed := fmt.Sscanf(string(msg.Data[:min(len(msg.Data), 40)]), `{"v":1,"slice":%d,"log_id"`, &slice)
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case fenced != nil:
		if a.fences++; a.fences == 2 {
			close(a.done)
		}
	case headed != nil:
		a.fault = fmt.Sprintf("an answer to question %d that is no slice's: %.200s", question, msg.Data)
	default:
		a.took[slice] = append(a.took[slice], at.Sub(a.sent[question]))
	}
}

//nolint:paralleltest // it measures latency, which a test beside it would add to
func TestEachSliceAnswersFortyQuestionsASecondWithinHalfASecond(t *testing.T) {
	began := time.Now()
	first, second := newMemory(0, 1, 2, 3), newMemory(4, 5, 6, 7)
	loadLists(t, first, second)
	private := PrivateList{Readable: true, Synced: true, ReadStart: Now(), Projects: map[string]bool{"P05": true, "P06": true, "P07": true}}
	first.private, second.private = private, private
	r := newRig(t, first, second)
	questions := latencyQuestions(t)
	if first := r.askRaw(questions[0]); len(Missing(first)) != 0 || len(followersOf(first)) == 0 {
		t.Fatalf("a question before the sample got %d followers from %d slices", len(followersOf(first)), len(first))
	}
	count := int(sampleLength.Seconds() * askedASecond)
	heard := &arrivals{sent: make([]time.Time, count), done: make(chan struct{})}
	if _, err := r.asker.Subscribe(natsgrant.FanoutDispatchAnswers+".sample.>", heard.hear); err != nil {
		t.Fatal(err)
	}
	if err := r.asker.Flush(); err != nil {
		t.Fatal(err)
	}
	ready := time.Now()
	for i := range count {
		due := ready.Add(time.Duration(i) * time.Second / askedASecond)
		time.Sleep(time.Until(due))
		heard.mu.Lock()
		heard.sent[i] = due
		heard.mu.Unlock()
		if err := r.asker.PublishRequest(natsgrant.FanoutAsk, fmt.Sprintf("%s.sample.%d", natsgrant.FanoutDispatchAnswers, i), questions[i%len(questions)]); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.asker.PublishRequest(natsgrant.FanoutAsk, natsgrant.FanoutDispatchAnswers+".sample.end", []byte("no question")); err != nil {
		t.Fatal(err)
	}
	<-heard.done
	if heard.fault != "" {
		t.Fatal(heard.fault)
	}
	t.Logf("%d lists in each of 8 slices were read in %v; %d questions took %v", latencySessions, ready.Sub(began), count, time.Since(ready))
	for slice, took := range heard.took {
		slices.Sort(took)
		onTime, _ := slices.BinarySearch(took, latencyLimit+1)
		if len(took) != count || onTime < count-count/onTimeOf {
			t.Errorf("slice %d answered %d of %d questions, %d within %v, want all but %d", slice, len(took), count, onTime, latencyLimit, count/onTimeOf)
		}
		if len(took) > 0 {
			t.Logf("slice %d: %d of %d within %v, median %v, 99%% %v, longest %v", slice, onTime, count, latencyLimit, took[len(took)/2], took[len(took)*99/100], took[len(took)-1])
		}
	}
}
