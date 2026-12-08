package cijobs

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPopulationAndCensusBundleTheirAnswers(t *testing.T) {
	t.Parallel()
	for _, population := range []bool{true, false} {
		t.Run(fmt.Sprint("population=", population), func(t *testing.T) {
			r := newEngineRig(t)
			p, err := readPopulation(r.dir)
			if err != nil {
				t.Fatal(err)
			}
			if population {
				p.Installations[0].Listed = false
				p.Installations[0].Repositories = nil
			}
			writeTestJSON(t, filepath.Join(r.dir, "population.json"), p)
			r.reply = func(call string) Answer {
				if population {
					page := 1
					if strings.Contains(call, "page=2") {
						page = 2
					}
					if strings.Contains(call, "page=3") {
						page = 3
					}
					a := answerJSON(map[string]any{"total_count": 3, "repositories": []any{map[string]any{"full_name": fmt.Sprint("owner-a/repo-", page)}}})
					if page < 3 {
						a.Header = http.Header{"Link": {fmt.Sprintf("<https://api.github.com/installation/repositories?per_page=100&page=%d>; rel=\"next\"", page+1)}}
					}
					return a
				}
				return answerJSON(map[string]any{"total_count": 1, "workflow_runs": []any{map[string]any{"run_attempt": 1}}})
			}
			if population {
				p, err = r.engine.Population(t.Context(), r.dir, r.options.Installation, fixture(t, "daemon-rate-reading-own-error.log"), "0000000001", nil)
			} else {
				_, err = r.engine.Census(t.Context(), r.dir, r.options.Installation, r.options.WindowEnd)
			}
			if err != nil {
				t.Fatal(err)
			}
			parts := p.Installations[0].Parts
			if !population {
				var c censusProgress
				b, e := os.ReadFile(filepath.Join(r.dir, "ci-census-"+r.options.Installation+".json"))
				if e != nil {
					t.Fatal(e)
				}
				if e = json.Unmarshal(b, &c); e != nil {
					t.Fatal(e)
				}
				parts = c.Parts
			}
			if len(parts) != 1 {
				t.Fatalf("%d answers produced %d parts, want one", len(r.calls), len(parts))
			}
			if err := verifyPart(r.dir, parts[0]); err != nil {
				t.Fatal(err)
			}
			if answers := partAnswers(t, filepath.Join(r.dir, parts[0].Name)); len(answers) != len(r.calls) || parts[0].First != answers[0].Seq || parts[0].Last != answers[len(answers)-1].Seq {
				t.Fatalf("lost answers or sequence range: %+v", parts)
			}
		})
	}
}

func TestInputCommandsResumeOldSingleAnswerParts(t *testing.T) {
	t.Parallel()
	for _, population := range []bool{true, false} {
		t.Run(fmt.Sprint("population=", population), func(t *testing.T) {
			r := newEngineRig(t)
			p, err := readPopulation(r.dir)
			if err != nil {
				t.Fatal(err)
			}
			first := Answer{Seq: 1, Installation: r.options.Installation, Status: 200, Purpose: "census-probe", Body: json.RawMessage(`{"total_count":1,"workflow_runs":[]}`)}
			prefix := "ci-census-"
			if population {
				prefix = "ci-population-"
				first.Purpose = "installation-repositories"
				first.Body = json.RawMessage(`{"total_count":3,"repositories":[{"full_name":"owner-a/repo-1"}]}`)
			}
			name := prefix + r.options.Installation + "-00001.tar.gz"
			b, err := compressedAnswer(first)
			if err != nil {
				t.Fatal(err)
			}
			b = append(b, partEnd...)
			if err = os.WriteFile(filepath.Join(r.dir, name), b, 0600); err != nil {
				t.Fatal(err)
			}
			size, hash, err := partDigest(filepath.Join(r.dir, name))
			if err != nil {
				t.Fatal(err)
			}
			old := Part{Name: name, Size: size, SHA256: hash, First: 1, Last: 1}
			if population {
				i := &p.Installations[0]
				i.Listed = false
				i.Page = 2
				i.Seq = 1
				i.Parts = []Part{old}
				i.Repositories = []Repository{{Name: "owner-a/repo-1"}}
			} else {
				pending := []Request{}
				for day := range 7 {
					from := r.now.AddDate(0, 0, day-7)
					pending = append(pending, Request{Purpose: "census-day", Page: 1, From: from, To: from.AddDate(0, 0, 1)})
				}
				writeTestJSON(t, filepath.Join(r.dir, "ci-census-"+r.options.Installation+".json"), censusProgress{End: r.now, Probed: true, Pending: pending, Seq: 1, Parts: []Part{old}, Result: Census{Installation: r.options.Installation, Repositories: 1, WithRuns: 1, Calls: map[string]int{}}})
			}
			writeTestJSON(t, filepath.Join(r.dir, "population.json"), p)
			if err = r.engine.saveCharges(r.dir, r.options.Installation, &requestCharges{Seq: 1, PodID: r.engine.PodID}); err != nil {
				t.Fatal(err)
			}
			r.reply = func(call string) Answer {
				if population {
					if strings.Contains(call, "&page=1") || strings.Contains(call, "?page=1&") {
						t.Fatal("re-read an old page")
					}
					page := 2
					if strings.Contains(call, "page=3") {
						page = 3
					}
					a := answerJSON(map[string]any{"total_count": 3, "repositories": []any{map[string]any{"full_name": fmt.Sprint("owner-a/repo-", page)}}})
					if page == 2 {
						a.Header = http.Header{"Link": {"<https://api.github.com/installation/repositories?per_page=100&page=3>; rel=\"next\""}}
					}
					return a
				}
				return answerJSON(map[string]any{"total_count": 1, "workflow_runs": []any{}})
			}
			var parts []Part
			if population {
				p, err = r.engine.Population(t.Context(), r.dir, r.options.Installation, fixture(t, "daemon-rate-reading-own-error.log"), "0000000001", nil)
				parts = p.Installations[0].Parts
			} else {
				_, err = r.engine.Census(t.Context(), r.dir, r.options.Installation, r.now)
				var c censusProgress
				b, e := os.ReadFile(filepath.Join(r.dir, "ci-census-"+r.options.Installation+".json"))
				if e != nil {
					t.Fatal(e)
				}
				if e = json.Unmarshal(b, &c); e != nil {
					t.Fatal(e)
				}
				parts = c.Parts
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(parts) != 2 || parts[0] != old {
				t.Fatalf("old evidence replaced or new answers not bundled: %+v", parts)
			}
			if err = verifyPart(r.dir, old); err != nil {
				t.Fatal(err)
			}
			if got := partAnswers(t, filepath.Join(r.dir, parts[1].Name)); len(got) != len(r.calls) {
				t.Fatalf("new answers=%d calls=%d", len(got), len(r.calls))
			}
		})
	}
}

func TestInputCommandsCloseTheirPartOnPause(t *testing.T) {
	t.Parallel()
	for _, population := range []bool{true, false} {
		t.Run(fmt.Sprint("population=", population), func(t *testing.T) {
			r := newEngineRig(t)
			p, err := readPopulation(r.dir)
			if err != nil {
				t.Fatal(err)
			}
			p.Installations[0].Listed = !population
			writeTestJSON(t, filepath.Join(r.dir, "population.json"), p)
			r.engine.Transport = transportFunc(func(context.Context, string) (Answer, error) {
				a := answerJSON(map[string]any{"total_count": 1, "workflow_runs": []any{}, "repositories": []any{}})
				a.Header = http.Header{"X-Ratelimit-Limit": {"100"}, "X-Ratelimit-Remaining": {"1"}, "Link": {"<https://api.github.com/installation/repositories?per_page=100&page=2>; rel=\"next\""}}
				return a, nil
			})
			if population {
				_, err = r.engine.Population(t.Context(), r.dir, r.options.Installation, fixture(t, "daemon-rate-reading-own-error.log"), "0000000001", nil)
			} else {
				_, err = r.engine.Census(t.Context(), r.dir, r.options.Installation, r.now)
			}
			var pause *PausedError
			if !errors.As(err, &pause) {
				t.Fatalf("want pause, got %v", err)
			}
			entries, err := os.ReadDir(r.dir)
			if err != nil {
				t.Fatal(err)
			}
			parts := 0
			for _, entry := range entries {
				if strings.HasSuffix(entry.Name(), ".open") {
					t.Fatal("pause kept an open part")
				}
				if strings.HasSuffix(entry.Name(), ".tar.gz") {
					parts++
				}
			}
			if parts != 1 {
				t.Fatalf("closed parts=%d", parts)
			}
		})
	}
}

func TestPopulationAndCensusPartsKeepTheTwentyFiveMebibyteBound(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{"ci-population-1", "ci-census-1"} {
		t.Run(prefix, func(t *testing.T) {
			dir := t.TempDir()
			var parts []Part
			var open *Part
			writer := answerParts{dir: dir, prefix: prefix, parts: &parts, open: &open}
			random := make([]byte, 2<<20)
			_, _ = rand.NewChaCha8([32]byte{7}).Read(random)
			padding := hex.EncodeToString(random)
			for seq := uint64(1); seq <= 12; seq++ {
				if err := writer.append(Answer{Seq: seq, BodyText: padding}); err != nil {
					t.Fatal(err)
				}
				if err := writer.closeAtThreshold(); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.close(); err != nil {
				t.Fatal(err)
			}
			if len(parts) != 2 || parts[0].Size < DefaultPartBytes {
				t.Fatalf("expected a 20 MiB close and a final part, got %+v", parts)
			}
			answers := 0
			for _, part := range parts {
				if part.Size > MaxPartBytes {
					t.Fatalf("part exceeds 25 MiB: %+v", part)
				}
				if err := verifyPart(dir, part); err != nil {
					t.Fatal(err)
				}
				answers += len(partAnswers(t, filepath.Join(dir, part.Name)))
			}
			if answers != 12 {
				t.Fatalf("saved %d answers, want 12", answers)
			}
		})
	}
}

func TestInputPartRestoreKeepsOnlyItsSavedOpenFrontier(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var parts []Part
	var open *Part
	writer := answerParts{dir: dir, prefix: "ci-census-1", parts: &parts, open: &open}
	if err := writer.append(Answer{Seq: 1, Body: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	saved := *open
	if err := writer.append(Answer{Seq: 2, Body: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	// Simulate a close that reached disk before the manifest with the first answer's cursor.
	if err := writer.close(); err != nil {
		t.Fatal(err)
	}
	parts = nil
	open = &saved
	if err := writer.restore(); err != nil {
		t.Fatal(err)
	}
	if err := writer.append(Answer{Seq: 2, Body: json.RawMessage(`{"replayed":true}`)}); err != nil {
		t.Fatal(err)
	}
	if err := writer.close(); err != nil {
		t.Fatal(err)
	}
	got := partAnswers(t, filepath.Join(dir, parts[0].Name))
	if len(got) != 2 || !strings.Contains(string(got[1].Body), "replayed") {
		t.Fatalf("uncommitted answer survived recovery: %+v", got)
	}
}
