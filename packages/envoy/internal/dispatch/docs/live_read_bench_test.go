package docs

import (
	"fmt"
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
				return s.liveTree("bench", doc)
			}},
			{"render", func(doc *crdt.Doc) (*pmdoc.Node, error) {
				tree, err := treeOf(doc)
				if err != nil {
					return nil, err
				}
				_, err = documentMarkdown(tree)
				return tree, err
			}, func(s *Service, doc *crdt.Doc) (*pmdoc.Node, error) {
				tree, err := s.liveTree("bench", doc)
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
				benchmarkRendering(b, service, live)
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

// BenchmarkKeystrokeBesideReads measures how long a peer's keystroke holds up the room's other
// browsers while reads of the room run beside it: none, one every 250 ms, or one after another,
// each through a copy or through readLive (crdt.Doc.View). ygo broadcasts a peer's update only
// once the room's update observer has returned, so a keystroke's latency here is its transaction
// on the live document, under whose lock the room's commit note classifies it (roomRendering.note:
// a splice of the block it changed), and the observer's whole turn with the room's log
// (roomRendering.observe). 120 keystrokes 20 ms apart on a 200 KiB document; each run reports the
// latencies' percentiles in milliseconds.
func BenchmarkKeystrokeBesideReads(b *testing.B) {
	live := benchmarkLiveDocument(b, 200<<10)
	texts := paragraphTexts(live)
	if len(texts) == 0 {
		b.Fatal("the document holds no paragraph text")
	}
	readers := []struct {
		name string
		read func(service *Service)
	}{
		{"none", nil},
		{"copy", func(*Service) {
			copied := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(copied, crdt.EncodeStateAsUpdateV1(live, nil), nil); err != nil {
				b.Error(err)
				return
			}
			if _, err := treeOf(copied); err != nil {
				b.Error(err)
			}
		}},
		{"readLive", func(service *Service) {
			if _, err := service.liveTree("bench", live); err != nil {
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
				service := &Service{}
				rendering := benchmarkRendering(b, service, live)
				for b.Loop() {
					stop := make(chan struct{})
					var reading sync.WaitGroup
					if reader.read != nil {
						reading.Go(func() {
							for {
								select {
								case <-stop:
									return
								case <-time.After(every):
								}
								reader.read(service)
							}
						})
					}
					latencies := make([]time.Duration, 0, 120)
					for range 120 {
						time.Sleep(20 * time.Millisecond)
						start := time.Now()
						live.Transact(func(txn *crdt.Transaction) { texts[0].Insert(txn, 0, "y", nil) })
						rendering.observe()
						latencies = append(latencies, time.Since(start))
					}
					close(stop)
					testwait.Returns(b, "the reader beside the keystrokes to stop", reading.Wait)
					slices.Sort(latencies)
					for _, percentile := range []int{50, 90, 99, 100} {
						at := min(len(latencies)*percentile/100, len(latencies)-1)
						b.ReportMetric(float64(latencies[at])/float64(time.Millisecond), fmt.Sprintf("p%d-ms", percentile))
					}
				}
			})
		}
	}
}

// benchmarkRendering is live's rendering state as a room keeps it (keepRendering), with its log
// base dropped and its note armed. The log is closed when the benchmark ends, so live does not go
// on logging for it.
func benchmarkRendering(b *testing.B, service *Service, live *crdt.Doc) *roomRendering {
	b.Helper()
	log := live.OpenUpdateLog()
	testcleanup.Add(b, log.Close)
	rendering := service.keepRendering("bench", live, log, nil, nil, nil)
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
