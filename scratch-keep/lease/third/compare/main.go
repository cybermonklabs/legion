// Command compare plays every sequence of answers that a real service could give through the library's judge, the
// tester's judge, the lease part and the third version, and says where they differ on who holds the role.
package main

import (
	"cmp"
	"flag"
	"fmt"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	model "thirdcomparison/compare/model"
	part "thirdcomparison/compare/part"
)

func main() {
	var s settings
	var out string
	flag.IntVar(&s.answers, "answers", 3, "play every sequence of up to so many answers")
	flag.BoolVar(&s.restores, "restores", false, "also play those that need the leases to come back from an earlier moment")
	flag.BoolVar(&s.anyCall, "any-call", false, "also play calls that no library by the list sends")
	flag.BoolVar(&s.allAnswers, "all-answers", false, "also play unavailable and not_allowed, and the own lease as handed back")
	flag.BoolVar(&s.unsent, "unsent", false, "also put one call that could not be sent at every place")
	flag.BoolVar(&s.atOnce, "at-once", false, "each question that follows an answer goes out in the same instant")
	flag.BoolVar(&s.ownClaims, "own-claims", false, "the frozen version takes each claim for one of its own, not for a later try")
	flag.BoolVar(&s.onlyRestores, "only-restores", false, "of the longest sequences, play only those that need a restore")
	flag.StringVar(&out, "out", "", "write the result to this file as well")
	needs := flag.String("needs", "", "play only sequences with these answers in the end, such as held,held,done,higher")
	share := flag.String("share", "", "play one share of the sequences, such as 0/15")
	save := flag.String("save", "", "write what this share has counted to this file, for -merge")
	merge := flag.Bool("merge", false, "add up the files of all shares, and report them as one run")
	var plays string
	var every int
	flag.StringVar(&plays, "plays", "", "write some of the sequences to this file, for the fidelity tests")
	flag.IntVar(&every, "every", 1, "write each so many-th whole sequence to -plays")
	count := flag.Bool("count", false, "with -mutants, only say how many there are")
	mutants := flag.Bool("mutants", false, "play every wrong change that mutate has put into the part")
	base := flag.String("base", "", "with -mutants, the file with what the part does without a change; it is made if it is not there")
	from := flag.Int("from", 1, "with -mutants, the first one")
	to := flag.Int("to", 0, "with -mutants, the last one, or 0 for all")
	isBeside := flag.Bool("beside", false, "only say what the others make of the one answer that the sequences do not have")
	flag.Parse()
	if *isBeside {
		fmt.Print(beside())
		return
	}
	if *mutants && *count {
		fmt.Printf("%d wrong changes\n", len(part.Mutants)-1)
		return
	}
	if *mutants {
		debug.SetGCPercent(-1)
		debug.SetMemoryLimit(512 << 20)
		if err := playMutants(os.Stdout, *base, *from, *to); err != nil {
			fail(err)
		}
		return
	}
	if *merge {
		run, settings, err := merged(flag.Args())
		if err == nil {
			err = run.writes(settings, out)
		}
		if err != nil {
			fail(err)
		}
		return
	}
	for name := range strings.SplitSeq(*needs, ",") {
		if kind := slices.Index(neededNames[:], name); kind >= 0 {
			s.needs[kind]++
		} else if *needs != "" {
			fail(fmt.Errorf("-needs knows %v, and not %q", neededNames, name))
		}
	}
	if *share != "" {
		if n, err := fmt.Sscanf(*share, "%d/%d", &s.share, &s.of); n != 2 || err != nil || s.share < 0 || s.share >= s.of {
			fail(fmt.Errorf("-share is %q, and it has to be such as 0/15", *share))
		}
	}
	if s.answers < 1 || s.answers > mostAnswers {
		fmt.Fprintf(os.Stderr, "compare: -answers is %d, and it has to be 1 to %d\n", s.answers, mostAnswers)
		os.Exit(2)
	}
	// Little stays in use, so the collector runs only when the limit is near.
	debug.SetGCPercent(-1)
	debug.SetMemoryLimit(512 << 20)
	begun := time.Now()
	run := search{settings: s, tally: newTally()}
	if plays != "" {
		f, err := os.Create(plays)
		if err != nil || every < 1 {
			fmt.Fprintln(os.Stderr, "compare: -plays:", err, "-every", every)
			os.Exit(2)
		}
		defer f.Close()
		run.whole = newSampler(every, f).takes
	}
	run.run()
	fmt.Fprintf(os.Stderr, "%.0f seconds\n", time.Since(begun).Seconds())
	if *save != "" {
		if err := run.save(*save); err != nil {
			fail(err)
		}
	}
	if s.of > 1 {
		fmt.Printf("SHARE %s: %s\n", *share, run.lastLine())
		return
	}
	if err := run.writes(fmt.Sprintf("%+v", s), out); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "compare:", err)
	os.Exit(1)
}

// writes gives the report, to a file with the kinds that met if there is one, and then the last line.
func (s *search) writes(settings, out string) error {
	text := s.report(settings)
	if out == "" {
		fmt.Println(text)
		fmt.Println(s.lastLine())
		return nil
	}
	var kinds strings.Builder
	fmt.Fprintf(&kinds, "# Which kinds met\n\nEach cell has the whole sequences of 1 / 2 / ... answers in which one answer brings both kinds together.\n")
	s.writeKinds(&kinds, s.answers, 0)
	if s.restores {
		fmt.Fprintf(&kinds, "\n# The same for the restores\n")
		s.writeKinds(&kinds, s.answers, 1)
	}
	if err := os.WriteFile(out, []byte(text+"\n"+kinds.String()+"\n"+s.lastLine()+"\n"), 0o644); err != nil {
		return err
	}
	fmt.Println(s.lastLine())
	return nil
}

func (s *search) report(settings string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\nOf: %s.\n\n%d prefixes compared; %d answers tried against a possible service.\n\n", settings, state, s.prefixes, s.tries)
	fmt.Fprint(&b, "Each cell: the whole sequences with a difference from the third version / those where it is only left open.\n\n")
	for class, name := range []string{"No restore", "Restores"} {
		if class == 1 && !s.restores {
			continue
		}
		fmt.Fprintf(&b, "| %s: answers | whole sequences |", name)
		for _, pair := range pairNames {
			fmt.Fprintf(&b, " %s |", pair)
		}
		fmt.Fprint(&b, "\n| --- | ---: |"+strings.Repeat(" ---: |", pairs)+"\n")
		for n := 1; n <= s.answers; n++ {
			fmt.Fprintf(&b, "| %d | %d |", n, s.sequences[n][class])
			for pair := range pairNames {
				fmt.Fprintf(&b, " %d / %d |", s.differing[pair][n][class], s.open[pair][n][class])
			}
			fmt.Fprintln(&b)
		}
		fmt.Fprintln(&b)
	}
	all := make([]*difference, 0, len(s.differences))
	for _, d := range s.differences {
		all = append(all, d)
	}
	slices.SortFunc(all, func(x, y *difference) int {
		return cmp.Or(cmp.Compare(classOf(x.Open), classOf(y.Open)), cmp.Compare(classOf(x.Restored), classOf(y.Restored)), cmp.Compare(slices.Index(pairNames[:], x.Pair), slices.Index(pairNames[:], y.Pair)), cmp.Compare(len(x.Events), len(y.Events)), cmp.Compare(x.Kind, y.Kind))
	})
	fmt.Fprintf(&b, "%d kinds of first difference.\n", len(all))
	for _, d := range all {
		fmt.Fprintf(&b, "\n%s: %s (first in %d prefixes)\n", d.title(), d.Kind, d.First)
		ranks := ranksOf(d.Events)
		for _, e := range d.Events {
			fmt.Fprintf(&b, "    %s\n", eventText(e, ranks))
		}
		one, two := "third", "other"
		if d.Pair == pairNames[judgesPair] {
			one, two = "library's", "tester's"
		}
		fmt.Fprintf(&b, "    %s: %s\n    %s: %s\n", one, d.Third.text(ranks), two, d.Judge.text(ranks))
	}
	return b.String()
}

func (d *difference) title() string {
	return map[bool]string{true: "OPEN, "}[d.Open] + map[bool]string{true: "RESTORE, "}[d.Restored] + d.Pair
}

// lastLine says that the run came to its end, and how many whole sequences differ.
func (s *search) lastLine() string {
	whole := uint64(0)
	for n := range s.sequences {
		whole += s.sequences[n][0] + s.sequences[n][1]
	}
	text := fmt.Sprintf("%s: %d sequences of up to %d answers. Different from the third version:", cmp.Or(s.lacking, "COMPLETE"), whole, s.answers)
	for _, pair := range []int{libraryPair, leavingPair, testerPair, partPair} {
		sum := uint64(0)
		for n := range s.sequences {
			sum += s.differing[pair][n][0] + s.differing[pair][n][1]
		}
		text += fmt.Sprintf(" %s %d,", pairNames[pair], sum)
	}
	return strings.TrimSuffix(text, ",") + ". Of: " + state + "."
}

func ranksOf(events []model.Event) (ranks [labels]int) {
	var named []int
	for _, e := range events {
		if e.Epoch != 0 && !slices.Contains(named, e.Epoch) {
			named = append(named, e.Epoch)
		}
	}
	slices.Sort(named)
	for i, epoch := range named {
		ranks[epoch] = i + 1
	}
	return ranks
}

func (o observation) text(ranks [labels]int) string {
	state := ""
	switch {
	case o.Lives:
		state = ", own and not over"
	case o.Over:
		state = ", own and over"
	}
	return fmt.Sprintf("%s, highest epoch %d%s", o.Who, ranks[o.Top], state)
}

func eventText(e model.Event, ranks [labels]int) string {
	under := ""
	if e.Epoch != 0 {
		under = fmt.Sprintf(" %d", ranks[e.Epoch])
	}
	switch {
	case e.Kind == model.Unsent:
		return fmt.Sprintf("a %s%s cannot be sent", verbText(e.Op), under)
	case e.Kind == model.CallOut:
		return fmt.Sprintf("%s #%d goes%s", verbText(e.Op), e.ID, map[bool]string{true: " under" + under}[under != ""])
	case e.Kind == model.MailEnd:
		return fmt.Sprintf("a call for mail under%s: %s", under, answerText(e.Result))
	case e.Result == model.Released && e.Holder.Kind == model.Self:
		return fmt.Sprintf("%s #%d: lease%s, self, handed back", verbText(e.Op), e.ID, under)
	case e.Holder.Kind != model.Unknown:
		return fmt.Sprintf("%s #%d: %s%s, %s", verbText(e.Op), e.ID, answerText(e.Result), under, holderText(e.Holder))
	}
	return fmt.Sprintf("%s #%d: %s%s", verbText(e.Op), e.ID, answerText(e.Result), under)
}
