package nativeclient

import (
	"bufio"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/sessionmailruns"
)

// clusterFind is one kind of complaint: in how many runs of each set it came, and the shortest run that shows it.
type clusterFind struct {
	Key    string
	In     map[string]int
	Seeds  []string
	Late   bool
	Script sessionmailruns.Script
	Faults []sessionmailruns.At
	Broken []string
	Log    []string
}

func (f *clusterFind) size() int { return len(f.Script.Steps) + len(f.Faults) }

func (f *clusterFind) runs() (n int) {
	for _, k := range f.In {
		n += k
	}
	return n
}

func (f *clusterFind) takes(other *clusterFind) {
	for set, n := range other.In {
		f.In[set] += n
	}
	f.Seeds = append(f.Seeds, other.Seeds...)
	f.Seeds = f.Seeds[:min(8, len(f.Seeds))]
	if other.Late != f.Late && f.Late || other.Late == f.Late && other.size() < f.size() {
		f.Late, f.Script, f.Faults, f.Broken, f.Log = other.Late, other.Script, other.Faults, other.Broken, other.Log
	}
}

// TestCluster is one part of run.py. STEP is "play", for the runs of SEEDS=from-to that KIND draws, "join", for the finds
// of all shares, "shorten", for every SHARES-th find from SHARE on, "print", or "replay", for the RUN lines of the file IN.
func TestCluster(t *testing.T) {
	switch os.Getenv("STEP") {
	case "play":
		clusterPlay(t)
	case "join":
		clusterWrites(t, clusterJoined(t))
	case "shorten":
		clusterShortens(t)
	case "print":
		clusterPrints(t)
	case "replay":
		clusterReplays(t)
	default:
		t.Fatal("no STEP")
	}
}

func clusterRuns(t *testing.T) *sessionmailruns.Runs {
	raw, err := os.ReadFile(os.Getenv("RUNS"))
	if err != nil {
		t.Fatal(err)
	}
	all, err := sessionmailruns.Read(raw)
	if err != nil {
		t.Fatal(err)
	}
	all.Form = libraryForm()
	return &all
}

func clusterFile(t *testing.T, name string) (io.Writer, func()) {
	file, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(name, ".gz") {
		to := bufio.NewWriter(file)
		return to, func() { to.Flush(); file.Close() }
	}
	zip, _ := gzip.NewWriterLevel(file, gzip.BestSpeed)
	return zip, func() { zip.Close(); file.Close() }
}

func clusterPlay(t *testing.T) {
	all, set, out := clusterRuns(t), os.Getenv("SET"), os.Getenv("OUT")
	var from, to uint64
	if _, err := fmt.Sscanf(os.Getenv("SEEDS"), "%d-%d", &from, &to); err != nil {
		t.Fatal(err)
	}
	kind := os.Getenv("KIND")
	draw := map[string]func(uint64) sessionmailruns.Run{"drawn": all.Random, "more": all.RandomMore, "beside": all.RandomMore}[kind]
	if draw == nil {
		t.Fatalf("no such kind: %q", kind)
	}
	verdicts, closesVerdicts := clusterFile(t, out+".tsv")
	defer closesVerdicts()
	logs, closesLogs := clusterFile(t, out+".gz")
	defer closesLogs()
	whole, closesWhole := clusterFile(t, out+".runs.gz")
	defer closesWhole()
	begun, finds, skipped, played, broken := time.Now(), map[string]*clusterFind{}, map[string]int{}, 0, 0
	for seed := from; seed < to; seed++ {
		run := mends(draw(seed))
		if !playable(run) {
			skipped["the steps make no run"]++
			continue
		}
		clear(huntPanics)
		ok := true
		if kind == "beside" {
			run, ok = all.Beside(run, seed, func(less sessionmailruns.Run) (sessionmailruns.Outcome, bool) { return plays(t, all, less) })
		}
		var result sessionmailruns.Outcome
		if ok {
			clear(huntPanics)
			result, ok = plays(t, all, run)
		}
		if !ok {
			for why := range huntPanics {
				skipped[huntNumbers.ReplaceAllString(why, "#")]++
			}
			continue
		}
		played++
		what, name := "held", strings.ReplaceAll(run.String(), " ", "_")
		if len(result.Broken) > 0 {
			broken++
			what = "broken"
		}
		if result.Missed {
			what += " missed"
		}
		words, _ := json.Marshal(result.Broken)
		fmt.Fprintf(verdicts, "%s\t%s\t%s\n", name, what, words)
		fmt.Fprintf(logs, "=== RUN T/%s %s\n%s\n", name, what, strings.Join(result.Log, "\n"))
		if thinUnsafe > 0 {
			fmt.Fprintln(logs, "unsafe: the core's check before a receipt fails")
		}
		fmt.Fprintf(whole, "%s\t%s\n", name, clusterShort(run))
		kinds := map[string]bool{}
		for _, b := range result.Broken {
			kinds[huntNumbers.ReplaceAllString(b, "#")] = true
		}
		for key := range kinds {
			f := &clusterFind{Key: key, In: map[string]int{set: 1}, Seeds: []string{fmt.Sprintf("%s %d", set, seed)}, Late: thinLate, Script: run.Script, Faults: run.Faults, Broken: result.Broken}
			if finds[key] == nil {
				finds[key] = f
			} else {
				finds[key].takes(f)
			}
		}
	}
	clusterWrites(t, finds)
	for why, n := range skipped {
		fmt.Printf("skipped\t%d\t%.150s\n", n, why)
	}
	fmt.Printf("share\t%d\t%d\t%d\t%d\t%d\t%s\n", from, to, played, broken, int(to-from)-played, time.Since(begun).Round(time.Second))
}

func clusterWrites(t *testing.T, finds map[string]*clusterFind) {
	to, closes := clusterFile(t, os.Getenv("OUT")+".finds")
	defer closes()
	line := json.NewEncoder(to)
	for _, f := range clusterSorted(finds) {
		if err := line.Encode(f); err != nil {
			t.Fatal(err)
		}
	}
}

func clusterSorted(finds map[string]*clusterFind) []*clusterFind {
	return slices.SortedFunc(maps.Values(finds), func(a, b *clusterFind) int {
		return cmp.Or(cmp.Compare(b.runs(), a.runs()), cmp.Compare(a.Key, b.Key))
	})
}

func clusterJoined(t *testing.T) map[string]*clusterFind {
	names, err := filepath.Glob(os.Getenv("IN"))
	if err != nil || len(names) == 0 {
		t.Fatalf("no finds in %s: %v", os.Getenv("IN"), err)
	}
	slices.Sort(names)
	finds := map[string]*clusterFind{}
	for _, name := range names {
		file, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		lines := json.NewDecoder(file)
		for {
			f := &clusterFind{}
			if err := lines.Decode(f); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if finds[f.Key] == nil {
				finds[f.Key] = f
			} else {
				finds[f.Key].takes(f)
			}
		}
		file.Close()
	}
	return finds
}

func clusterShortens(t *testing.T) {
	all := clusterRuns(t)
	var share, shares int
	fmt.Sscan(os.Getenv("SHARE")+" "+os.Getenv("SHARES"), &share, &shares)
	mine := map[string]*clusterFind{}
	for i, f := range clusterSorted(clusterJoined(t)) {
		if i%shares != share {
			continue
		}
		thinLate = f.Late
		run := sessionmailruns.Run{Script: f.Script, Faults: f.Faults}
		shows := func(less sessionmailruns.Run) bool {
			if !playable(less) {
				return false
			}
			out, ok := plays(t, all, less)
			return ok && slices.ContainsFunc(out.Broken, func(b string) bool { return huntNumbers.ReplaceAllString(b, "#") == f.Key })
		}
		for again := true; again; {
			again = false
			for i := len(run.Script.Steps) - 1; i >= 0; i-- {
				if s := run.Script.Steps[i]; s.Do == "start" && s.At == 0 {
					continue
				}
				less := run
				less.Script.Steps = slices.Delete(slices.Clone(run.Script.Steps), i, i+1)
				if shows(less) {
					run, again = less, true
				}
			}
			for i := len(run.Faults) - 1; i >= 0; i-- {
				less := run
				less.Faults = slices.Delete(slices.Clone(run.Faults), i, i+1)
				if shows(less) {
					run, again = less, true
				}
			}
		}
		out, _ := plays(t, all, run)
		f.Script, f.Faults, f.Broken, f.Log = run.Script, run.Faults, out.Broken, out.Log
		mine[f.Key] = f
	}
	clusterWrites(t, mine)
}

func clusterPrints(t *testing.T) {
	short := strings.NewReplacer("notifications.dispatch.issue.", "", "notifications.github.", "")
	for i, f := range clusterSorted(clusterJoined(t)) {
		in, _ := json.Marshal(f.In)
		fmt.Printf("#### %d. %d runs %s | %.260s\n", i+1, f.runs(), in, short.Replace(f.Key))
		fmt.Printf("    run    %s\n", clusterShort(sessionmailruns.Run{Script: f.Script, Faults: f.Faults}))
		fmt.Printf("    seeds  %s, late host %v\n", strings.Join(f.Seeds, ", "), f.Late)
	}
}

// clusterShort is a run as JSON without its empty fields.
func clusterShort(run sessionmailruns.Run) string {
	raw, _ := json.Marshal(run)
	var fields any
	json.Unmarshal(raw, &fields)
	raw, _ = json.Marshal(clusterFilled(fields))
	return string(raw)
}

func clusterFilled(v any) any {
	switch v := v.(type) {
	case []any:
		for i := range v {
			v[i] = clusterFilled(v[i])
		}
	case map[string]any:
		maps.DeleteFunc(v, func(k string, x any) bool {
			list, isList := x.([]any)
			return k != "at" && (x == nil || x == "" || x == false || x == 0.0 || isList && len(list) == 0)
		})
		for k := range v {
			v[k] = clusterFilled(v[k])
		}
	}
	return v
}

func clusterReplays(t *testing.T) {
	all := clusterRuns(t)
	raw, err := os.ReadFile(os.Getenv("IN"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(raw)) {
		part := strings.Split(strings.TrimSpace(line), "\t")
		if part[0] != "RUN" || len(part) != 4 {
			continue
		}
		var run sessionmailruns.Run
		if err := json.Unmarshal([]byte(part[3]), &run); err != nil {
			t.Fatalf("%s: %v", part[2], err)
		}
		out, ok := plays(t, all, run)
		words, _ := json.Marshal(out.Broken)
		fmt.Printf("REPLAY\t%s\t%s\t%v\t%s\n", part[1], part[2], ok, words)
		if os.Getenv("LOGS") != "" {
			fmt.Println(strings.Join(out.Log, "\n"))
		}
	}
}
