//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func measureWord(n uint64) string {
	const consonants, vowels = "bdfgklmnprstvz", "aeiou"
	var b strings.Builder
	for n += 70; n > 0; n /= 70 {
		b.WriteByte(consonants[n%14])
		b.WriteByte(vowels[n/14%5])
	}
	return b.String()
}

func measureText(seed uint64, size int) string {
	r := rand.New(rand.NewPCG(seed, 7))
	z := rand.NewZipf(r, 1.1, 2, 30000)
	var b strings.Builder
	b.WriteString("# Measure\n\n")
	for i := 1; b.Len() < size-2; i++ {
		b.WriteString(measureWord(z.Uint64()))
		if i%40 == 0 {
			b.WriteString(".\n\n")
		} else {
			b.WriteByte(' ')
		}
	}
	return b.String()
}

type measured []time.Duration

func (m measured) String() string {
	if len(m) == 0 {
		return "none"
	}
	s := slices.Sorted(slices.Values(m))
	at := func(part float64) time.Duration {
		return s[min(len(s)-1, int(part*float64(len(s))))].Round(time.Millisecond)
	}
	over := 0
	for _, d := range s {
		if d > time.Second {
			over++
		}
	}
	return fmt.Sprintf("n=%d median=%v p90=%v p95=%v max=%v over1s=%d", len(s), at(0.5), at(0.9), at(0.95), s[len(s)-1].Round(time.Millisecond), over)
}

type measureWorld struct {
	*searchAtCutWorld
	t      *testing.T
	number map[string]int
	mu     sync.Mutex
}

func newMeasureWorld(t *testing.T) *measureWorld {
	w := &measureWorld{searchAtCutWorld: newSearchAtCutWorld(t, "MSR", "Stow the marlinspike", "The marlinspike notes."), t: t, number: map[string]int{}}
	return w
}

func (w *measureWorld) document(name string) string {
	id := apitest.AsOfUpload(w.t, w.handler, "/api/v1/issues/"+w.issue, name, "# "+name+"\n\nThe marlinspike lies aft.\n").ID
	w.number[id] = 1
	return id
}

func (w *measureWorld) save(ctx context.Context, id, text string) (took time.Duration, madeWords bool, err error) {
	w.mu.Lock()
	w.number[id]++
	number := w.number[id]
	w.mu.Unlock()
	statement, args, err := versions.Insert(versions.InsertParams{
		Columns: "artifact_id, number, authors", Values: "$1::uuid, $2, '[]'", Returning: "search is not null",
		Args: []any{id, number}, Markdown: text, SchemaVersion: 1,
	})
	if err != nil {
		return 0, false, err
	}
	started := time.Now()
	err = w.database.Pool.QueryRow(ctx, statement, args...).Scan(&madeWords)
	return time.Since(started), madeWords, err
}

func (w *measureWorld) fillAll() (fills measured) {
	for {
		started := time.Now()
		filled, err := w.database.FillVersionWords(w.t.Context())
		if err != nil {
			w.t.Fatal(err)
		}
		if filled.ID == "" {
			return fills
		}
		fills = append(fills, time.Since(started))
	}
}

func (w *measureWorld) searchesAt(cut asof.Cut, word string, atOnce int) (took measured, codes map[int]int) {
	target := testserver.WithAsOf(w.t, "/api/v1/search/results?"+apitest.Keywords(word).Encode(), cut)
	took, codes = make(measured, atOnce), map[int]int{}
	var mu sync.Mutex
	var group sync.WaitGroup
	for n := range atOnce {
		group.Go(func() {
			started := time.Now()
			response := apitest.DispatchRequest(w.t, w.handler, http.MethodGet, target, nil, "alice")
			took[n] = time.Since(started)
			mu.Lock()
			codes[response.Code]++
			mu.Unlock()
		})
	}
	group.Wait()
	return took, codes
}

func add(into, from map[int]int) {
	for code, n := range from {
		into[code] += n
	}
}

func TestMeasureASaveBesideTheStep(t *testing.T) {
	w := newMeasureWorld(t)
	ctx := t.Context()
	w.fillAll()
	id := w.document("large.md")
	w.fillAll()
	const size = 1000 * 1000
	var alone, beside, renamed, fills measured
	var own int
	save := func(round int, into *measured) {
		took, made, err := w.save(ctx, id, measureText(uint64(round), size))
		if err != nil {
			t.Fatal(err)
		}
		if made {
			own++
		}
		*into = append(*into, took)
	}
	save(0, &alone)
	fills = append(fills, w.fillAll()...)
	expected := fills[len(fills)-1]
	const rounds = 24
	for round := range rounds {
		save(3*round+1, &alone)
		waiting := w.number[id]
		done := make(chan time.Duration, 1)
		go func() {
			started := time.Now()
			if _, err := w.database.FillVersionWords(ctx); err != nil {
				t.Error(err)
			}
			done <- time.Since(started)
		}()
		time.Sleep(expected * time.Duration(round) / (rounds - 2))
		if round%2 == 0 {
			save(3*round+2, &beside)
		} else {
			started := time.Now()
			if _, err := w.database.Pool.Exec(ctx, `update artifact_versions set summary = 'Named' where artifact_id = $1::uuid and number = $2`, id, waiting); err != nil {
				t.Fatal(err)
			}
			renamed = append(renamed, time.Since(started))
		}
		fills = append(fills, <-done)
		w.fillAll()
	}
	t.Errorf("MEASURED one document of 1 MB: save alone %s; save beside the step %s; rename of the version beside the step %s; the step %s; saves that made their own words %d",
		alone, beside, renamed, fills, own)
}

func TestMeasureASearchAtTheBoundWithTheStepStopped(t *testing.T) {
	w := newMeasureWorld(t)
	ctx := t.Context()
	var documents []string
	for n := range 60 {
		documents = append(documents, w.document(fmt.Sprintf("doc-%d.md", n)))
	}
	for n, id := range documents[10:] {
		if _, _, err := w.save(ctx, id, measureText(uint64(n), 40*1000)+" marlinspike"); err != nil {
			t.Fatal(err)
		}
		if n%10 == 9 {
			w.fillAll()
		}
	}
	w.fillAll()
	measure := func(name string) {
		cut := w.Cut(t)
		w.Fill(t, cut)
		for _, word := range []string{"marlinspike", "absent"} {
			one, five, codes := measured{}, measured{}, map[int]int{}
			for range 4 {
				took, got := w.searchesAt(cut, word, 1)
				one = append(one, took...)
				add(codes, got)
			}
			for range 5 {
				took, got := w.searchesAt(cut, word, 5)
				five = append(five, took...)
				add(codes, got)
			}
			t.Errorf("MEASURED %s, word %q: one at a time %s; five at once %s; answers by status %v", name, word, one, five, codes)
		}
	}
	measure("no text waits")
	var waiting, own int
	for n := range 6 {
		_, made, err := w.save(ctx, documents[n], measureText(uint64(1000+n), 995*1000))
		if err != nil {
			t.Fatal(err)
		}
		if made {
			own++
		} else {
			waiting++
		}
	}
	measure(fmt.Sprintf("the step stopped, %d texts of 995 kB wait (%d more saves made their own words)", waiting, own))
	pastTheTriggers(t, w.database, `update artifact_versions set search = null where octet_length(markdown) > 900000`,
		`update document_search d set search = null from artifact_versions v
			where v.artifact_id = d.artifact_id and v.number = d.number and v.search is null`)
	standing, err := w.database.VersionsWithoutWords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	measure(fmt.Sprintf("the step stopped, %d texts of %d bytes in all wait", standing.Versions, standing.Bytes))
	started := time.Now()
	t.Errorf("MEASURED the step makes them one after the other: %s, %v in all", w.fillAll(), time.Since(started).Round(time.Millisecond))
}

func TestMeasureSearchesWhileSavesRunAtTenTimesTheLoad(t *testing.T) {
	w := newMeasureWorld(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var documents []string
	for n := range 24 {
		documents = append(documents, w.document(fmt.Sprintf("doc-%d.md", n)))
	}
	w.fillAll()
	sizes := []int{20 * 1000, 30 * 1000, 150 * 1000, 800 * 1000}
	texts := make([][]string, len(sizes))
	for index, size := range sizes {
		for n := range 6 {
			texts[index] = append(texts[index], measureText(uint64(100*index+n), size)+" marlinspike")
		}
	}
	var group sync.WaitGroup
	var wakes [search.VersionWordsBuilders]<-chan struct{}
	var signal [search.VersionWordsBuilders]chan struct{}
	for n := range wakes {
		signal[n] = make(chan struct{}, 1)
		wakes[n] = signal[n]
	}
	group.Go(func() { search.RunVersionWords(ctx, w.database, wakes) })
	var mu sync.Mutex
	var saves, large measured
	var own atomic.Int64
	group.Go(func() {
		tick := time.NewTicker(time.Second / time.Duration(len(sizes)))
		defer tick.Stop()
		for n := 0; ; n++ {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			group.Go(func() {
				took, made, err := w.save(ctx, documents[n%len(documents)], texts[n%len(sizes)][n/len(sizes)%6])
				if err != nil {
					if ctx.Err() == nil {
						t.Error(err)
					}
					return
				}
				if made {
					own.Add(1)
				}
				mu.Lock()
				saves = append(saves, took)
				if sizes[n%len(sizes)] > 700*1000 {
					large = append(large, took)
				}
				mu.Unlock()
				for _, wake := range signal {
					select {
					case wake <- struct{}{}:
					default:
					}
				}
			})
		}
	})
	var took measured
	codes := map[int]int{}
	var oldest, waiting []int64
	for until := time.Now().Add(100 * time.Second); time.Now().Before(until); {
		cut := apitest.DatabaseCut(t, w.database)
		apitest.FillTextVersionsPast(t, w.database, cut)
		for _, word := range []string{"marlinspike", measureWord(40)} {
			standing, err := w.database.VersionsWithoutWords(ctx)
			if err != nil {
				t.Fatal(err)
			}
			waiting = append(waiting, standing.Bytes)
			if standing.Versions > 0 {
				oldest = append(oldest, time.Since(standing.Oldest).Milliseconds())
			}
			five, got := w.searchesAt(cut, word, 5)
			took = append(took, five...)
			add(codes, got)
		}
	}
	stop()
	group.Wait()
	slices.Sort(waiting)
	slices.Sort(oldest)
	last := func(values []int64) int64 {
		if len(values) == 0 {
			return 0
		}
		return values[len(values)-1]
	}
	t.Errorf("MEASURED four saves and 1 MB a second: searches five at once %s, by status %v; saves %s; saves of 800 kB %s; saves that made their own words %d of %d; waiting bytes median %d, most %d; oldest wait most %d ms",
		took, codes, saves, large, own.Load(), len(saves), waiting[len(waiting)/2], last(waiting), last(oldest))
}
