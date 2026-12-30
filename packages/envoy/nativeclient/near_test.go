package nativeclient

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/sessionmailruns"
)

// nearScript is an order that a reader has found, as a script. Rule is what the judge has to say of it, so that another
// fault of the same core does not count as this one.
type nearScript struct {
	Name, Rule string
	Steps      []map[string]any
	Faults     []struct {
		Call string
		N    int
		Name string
	}
}

func (s nearScript) run(d *rand.Rand, t *testing.T) (run sessionmailruns.Run) {
	run.Script.Name = s.Name
	for _, step := range s.Steps {
		raw, _ := json.Marshal(step)
		var one sessionmailruns.Step
		if err := json.Unmarshal(raw, &one); err != nil {
			t.Fatal(err)
		}
		if one.Do != "start" && d != nil && d.IntN(2) == 0 {
			by := []float64{0.01, 0.02, 0.05, 0.1, 0.3, 1, 3}[d.IntN(7)]
			if d.IntN(2) == 0 {
				by = -by
			}
			raw, _ = json.Marshal(map[string]any{"at": max(0.01, step["at"].(float64)+by)})
			_ = json.Unmarshal(raw, &one)
		}
		run.Script.Steps = append(run.Script.Steps, one)
	}
	slices.SortStableFunc(run.Script.Steps, func(a, b sessionmailruns.Step) int {
		if a.At < b.At {
			return -1
		} else if a.At > b.At {
			return 1
		}
		return 0
	})
	for _, f := range s.Faults {
		n := f.N
		if d != nil {
			n = max(1, n+d.IntN(5)-2)
		}
		run.Faults = append(run.Faults, sessionmailruns.At{Call: fmt.Sprintf("%s %d", f.Call, n), Fault: sessionmailruns.Fault{Name: f.Name}})
	}
	return run
}

func nearText(run sessionmailruns.Run) string {
	var out []string
	for _, s := range run.Script.Steps {
		raw, _ := json.Marshal(s)
		m := map[string]any{}
		_ = json.Unmarshal(raw, &m)
		for k, v := range m {
			if v == nil || v == "" || v == 0.0 && k != "at" || v == false {
				delete(m, k)
			}
		}
		raw, _ = json.Marshal(m)
		out = append(out, string(raw))
	}
	return "[" + strings.Join(out, ",") + "] " + run.String()
}

// near plays each script of the file NEAR as it stands and VARIANTS times with other times, and says how often the judge
// names its rule. ONE picks a script, and prints the log of its first run that does.
func near(t *testing.T, play func(sessionmailruns.Run) sessionmailruns.Outcome) {
	raw, err := os.ReadFile(os.Getenv("NEAR"))
	if err != nil {
		t.Fatal(err)
	}
	var all []nearScript
	if err := json.Unmarshal(raw, &all); err != nil {
		t.Fatal(err)
	}
	variants := 200
	fmt.Sscan(os.Getenv("VARIANTS"), &variants)
	number := regexp.MustCompile(`[0-9]+(\.[0-9]+)?|notifications\.[a-z.]*`)
	for _, s := range all {
		if one := os.Getenv("ONE"); one != "" && s.Name != one {
			continue
		}
		rule := regexp.MustCompile(s.Rule)
		hits, others := 0, map[string]int{}
		var first *sessionmailruns.Run
		var shown sessionmailruns.Outcome
		plain := "holds"
		for i := range variants + 1 {
			d := rand.New(rand.NewPCG(uint64(i), 17))
			if i == 0 {
				d = nil
			}
			run := s.run(d, t)
			if !playable(run) {
				continue
			}
			out := play(run)
			if i == 0 && len(out.Broken) > 0 {
				plain = out.Broken[0]
				if at := slices.IndexFunc(out.Broken, rule.MatchString); at >= 0 {
					plain = "FOUND " + out.Broken[at]
				}
			}
			if i == 0 && os.Getenv("ONE") != "" {
				fmt.Printf("as it stands: %q\n%s\n", out.Broken, strings.Join(out.Log, "\n"))
			}
			if slices.ContainsFunc(out.Broken, rule.MatchString) {
				hits++
				if first == nil {
					first, shown = &run, out
				}
			}
			for _, b := range out.Broken {
				if !rule.MatchString(b) {
					others[number.ReplaceAllString(b, "#")]++
				}
			}
		}
		fmt.Printf("## %s: its rule in %d of %d; as it stands: %.200s\n", s.Name, hits, variants+1, plain)
		if first != nil && !strings.HasPrefix(plain, "FOUND") {
			fmt.Printf("   first with: %s\n   %q\n", nearText(*first), shown.Broken)
		}
		if os.Getenv("ONE") != "" && first != nil {
			fmt.Println(strings.Join(shown.Log, "\n"))
		}
		keys := []string{}
		for k := range others {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, func(a, b string) int { return others[b] - others[a] })
		for _, k := range keys[:min(len(keys), 4)] {
			fmt.Printf("   also %d times: %.200s\n", others[k], k)
		}
	}
}
