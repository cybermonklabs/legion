package docs

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// BenchmarkLiveDocumentRead measures what a read of a resident room costs by each way it can be
// taken: walking the live tree with no lock (walk, which races the room's peers), through a copy
// taken under the document's lock (copy), and through the live-document read (crdt.Doc.View, view).
func BenchmarkLiveDocumentRead(b *testing.B) {
	for _, size := range []int{51 << 10, 200 << 10} {
		live := benchmarkLiveDocument(b, size)
		name := fmt.Sprintf("%dKiB", size>>10)
		for _, read := range []struct {
			name     string
			read     func(*crdt.Doc) (*pmdoc.Node, error)
			readView func(*Service, *crdt.Doc) (*pmdoc.Node, error)
		}{
			{"tree", treeOf, func(s *Service, doc *crdt.Doc) (*pmdoc.Node, error) {
				return s.liveTree(doc)
			}},
			{"render", func(doc *crdt.Doc) (*pmdoc.Node, error) {
				tree, err := treeOf(doc)
				if err != nil {
					return nil, err
				}
				_, err = documentMarkdown(tree)
				return tree, err
			}, func(s *Service, doc *crdt.Doc) (*pmdoc.Node, error) {
				tree, err := s.liveTree(doc)
				if err != nil {
					return nil, err
				}
				_, err = documentMarkdown(tree)
				return tree, err
			}},
		} {
			b.Run(name+"/"+read.name+"/walk", func(b *testing.B) {
				for b.Loop() {
					if _, err := read.read(live); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run(name+"/"+read.name+"/copy", func(b *testing.B) {
				for b.Loop() {
					copied := newDocumentCopy()
					if err := crdt.ApplyUpdateV1(copied, crdt.EncodeStateAsUpdateV1(live, nil), nil); err != nil {
						b.Fatal(err)
					}
					if _, err := read.read(copied); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run(name+"/"+read.name+"/view", func(b *testing.B) {
				service := &Service{}
				benchmarkRendering(b, service, "bench", live)
				for b.Loop() {
					if _, err := read.readView(service, live); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
		b.Run(name+"/lock/copy", func(b *testing.B) {
			for b.Loop() {
				crdt.EncodeStateAsUpdateV1(live, nil)
			}
		})
	}
}

// The keystroke schedule of BenchmarkKeystrokeBesideReads: a run types keystrokesPerRun
// keystrokes, whose gaps are drawn from an exponential distribution with mean keystrokeArrivalMean
// by a generator seeded with keystrokeArrivalSeed, so every sample types to the same schedule and
// two samples differ only in what happened beside it.
const (
	keystrokesPerRun     = 120
	keystrokeArrivalMean = 20 * time.Millisecond
	keystrokeArrivalSeed = 1
)

// BenchmarkKeystrokeBesideReads measures how long a peer's keystroke holds up the room's other
// browsers while reads of the room run beside it: none, one every 250 ms, or one after another,
// each through a copy or through readLive (crdt.Doc.View). ygo broadcasts a peer's update only
// once the room's update observer has returned, so a keystroke's latency runs from its scheduled
// arrival until the observer's turn with the room's log has returned (roomRendering.observe): it
// counts any wait behind a read or an earlier keystroke, the transaction on the live document under
// whose lock the room's commit note classifies it (roomRendering.note), and the typist's timer
// firing late. Each run types keystrokesPerRun keystrokes into a 200 KiB document of its own and
// reports the latencies' percentiles in milliseconds; with readers beside the keystrokes it also
// reports the median length of its reads (read-p50-ms) and p50-ms over that median (p50/read-p50).
func BenchmarkKeystrokeBesideReads(b *testing.B) {
	readers := []struct {
		name string
		read func(service *Service, live *crdt.Doc)
	}{
		{"none", nil},
		{"copy", func(_ *Service, live *crdt.Doc) {
			copied := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(copied, crdt.EncodeStateAsUpdateV1(live, nil), nil); err != nil {
				b.Error(err)
				return
			}
			if _, err := treeOf(copied); err != nil {
				b.Error(err)
			}
		}},
		{"readLive", func(service *Service, live *crdt.Doc) {
			if _, err := service.liveTree(live); err != nil {
				b.Error(err)
			}
		}},
	}
	for _, reader := range readers {
		for _, every := range []time.Duration{250 * time.Millisecond, 0} {
			name := reader.name
			if reader.read != nil {
				name += "/back-to-back"
				if every > 0 {
					name = fmt.Sprintf("%s/every-%s", reader.name, every)
				}
			} else if every == 0 {
				continue
			}
			b.Run(name, func(b *testing.B) {
				// Made here, not once per row: -count runs this function once per sample, and a
				// sample of a -count=N process must type the same schedule as a -count=1 process.
				arrivals := rand.New(rand.NewPCG(keystrokeArrivalSeed, 0))
				// Built per sample: the keystrokes stay in the document, so a sample that typed into
				// another's would start from a longer paragraph.
				live := benchmarkLiveDocument(b, 200<<10)
				texts := paragraphTexts(live)
				if len(texts) == 0 {
					b.Fatal("the document holds no paragraph text")
				}
				service := &Service{}
				rendering := benchmarkRendering(b, service, "bench", live)
				for b.Loop() {
					stop := make(chan struct{})
					var reading sync.WaitGroup
					var reads []time.Duration
					if reader.read != nil {
						reading.Go(func() {
							// Back to back it reads again as soon as a read returns; a closed stop ends
							// it before its next read.
							for {
								select {
								case <-stop:
									return
								default:
								}
								if every > 0 {
									testwait.Span(b, every, "the span is the benchmark's load, a reader's pause of the row's period between reads, "+
										"not a wait for a fact; no state, synctest.Wait or later action stands in for it, "+
										"because the latencies the benchmark reports are the real clock's")
									select {
									case <-stop:
										return
									default:
									}
								}
								readFrom := time.Now()
								reader.read(service, live)
								reads = append(reads, time.Since(readFrom))
							}
						})
					}
					latencies := make([]time.Duration, 0, keystrokesPerRun)
					// Open-loop: a typist that waited a fixed span after each keystroke returned would
					// arrive at a fixed point of the read it last waited behind.
					arrival := time.Now()
					for range keystrokesPerRun {
						arrival = arrival.Add(time.Duration(arrivals.ExpFloat64() * float64(keystrokeArrivalMean)))
						testwait.Span(b, time.Until(arrival), "the span is the benchmark's load, the typist's wait for its next scheduled keystroke, "+
							"not a wait for a fact; no state, synctest.Wait or later action stands in for it, "+
							"because the latencies the benchmark reports are the real clock's")
						live.Transact(func(txn *crdt.Transaction) { texts[0].Insert(txn, 0, "y", nil) })
						rendering.observe()
						latencies = append(latencies, time.Since(arrival))
					}
					close(stop)
					testwait.Returns(b, "the reader beside the keystrokes to stop", reading.Wait)
					p50 := reportLatencyPercentiles(b, latencies)
					reportReadShare(b, len(latencies), p50, reads)
				}
			})
		}
	}
}

// reportReadShare reports a run's keystroke count and, where reads ran beside the keystrokes, the
// median read length in milliseconds and the keystrokes' p50 over it.
func reportReadShare(b *testing.B, keystrokes int, p50 time.Duration, reads []time.Duration) {
	b.Helper()
	b.ReportMetric(float64(keystrokes), "keystrokes")
	if len(reads) == 0 {
		return
	}
	slices.Sort(reads)
	readP50 := percentileOf(reads, 50)
	b.ReportMetric(float64(readP50)/float64(time.Millisecond), "read-p50-ms")
	b.ReportMetric(float64(p50)/float64(readP50), "p50/read-p50")
}

// benchmarkRendering is live's rendering state as a room keeps it (keepRendering), with its log
// base dropped and its note armed. The log is closed when the test or benchmark ends, so live does
// not go on logging for it.
func benchmarkRendering(tb testing.TB, service *Service, room string, live *crdt.Doc) *roomRendering {
	tb.Helper()
	log := live.OpenUpdateLog()
	testcleanup.Add(tb, log.Close)
	rendering := service.keepRendering(room, live, log, nil, nil, nil)
	rendering.dropLogBase(live)
	rendering.arm(live)
	return rendering
}

// benchmarkLiveDocument is a live document holding about size bytes of a spec's markdown - headings,
// marked paragraphs, lists, tables and code - after 2,000 keystrokes typed and deleted across it,
// so its delete set is a document's that people have edited. A 524 KiB document of this markdown
// passes the element limit of one document's markdown (pmdoc.MaxDocumentElements, 65,536
// elements) and is refused ("document too large to store"), so the benchmarks ask for 200 KiB.
func benchmarkLiveDocument(b *testing.B, size int) *crdt.Doc {
	b.Helper()
	var markdown strings.Builder
	for section := 0; markdown.Len() < size; section++ {
		writeProseSection(&markdown, section, "")
	}
	tree, err := pmdoc.Parse(markdown.String())
	if err != nil {
		b.Fatal(err)
	}
	update, err := encodeDocumentTree(tree)
	if err != nil {
		b.Fatal(err)
	}
	live := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(live, update, nil); err != nil {
		b.Fatal(err)
	}
	texts := paragraphTexts(live)
	for keystroke := range 2_000 {
		text := texts[keystroke*7%len(texts)]
		live.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "x", nil) })
		live.Transact(func(txn *crdt.Transaction) { text.Delete(txn, 0, 1) })
	}
	return live
}

func paragraphTexts(live *crdt.Doc) []*crdt.YXmlText {
	var texts []*crdt.YXmlText
	for _, block := range live.GetXmlFragment(fragmentName).Children() {
		paragraph, ok := block.(*crdt.YXmlElement)
		if !ok || paragraph.NodeName != "paragraph" {
			continue
		}
		for _, child := range paragraph.Children() {
			if text, ok := child.(*crdt.YXmlText); ok {
				texts = append(texts, text)
				break
			}
		}
	}
	return texts
}
