
import sys,re
S='packages/envoy/internal/dispatch/store/turn_order_test.go'
s=open(S).read()
def one(s,a,b):
    assert s.count(a)==1,(a[:60],s.count(a)); return s.replace(a,b)
a=s.index('func TestEachTurnGoesInAnyOrderOfWritesAndSteps('); b=s.index('\n}\n',a)+3
f=s[a:b]
f=one(f,'	for seed := range uint64(150) {\n		p := newQueuePlay(t, seed)\n','	kinds := map[string][]caughtPlay{}\n	from, _ := strconv.Atoi(os.Getenv("FROM"))\n	for seed := uint64(from); seed < uint64(from)+20000; seed++ {\n		func() {\n		p := newQueuePlay(catcher{t}, seed)\n		defer func() {\n			if failed := recover(); failed != nil {\n				text, is := failed.(caughtPlay)\n				if !is {\n					panic(failed)\n				}\n				text.seed = seed\n				kind := playNumbers.ReplaceAllString(strings.SplitN(text.text, "\\n", 2)[0], "#")\n				kinds[kind] = append(kinds[kind], text)\n			}\n		}()\n')
f=f[:f.rindex('\t}\n}\n')]+'\t\t}()\n\t}\n\tfor kind, plays := range kinds {\n		least := slices.MinFunc(plays, func(a, b caughtPlay) int { return strings.Count(a.text, "\\n") - strings.Count(b.text, "\\n") })\n		t.Logf("KIND %d plays, first seed %d, shortest seed %d: %s", len(plays), plays[0].seed, least.seed, kind)\n		if strings.Contains(kind, "woke") || strings.Contains(kind, "left") || strings.Contains(kind, "waited") || strings.Contains(kind, "nobody") {\n			for _, line := range strings.Split(least.text, "\\n") {\n				t.Logf("PLAY %s", line)\n			}\n		}\n	}\n}\n'
s=s[:a]+f+s[b:]+"""
type caughtPlay struct {
	text string
	seed uint64
}

type catcher struct{ testing.TB }

func (catcher) Fatalf(format string, args ...any) { panic(caughtPlay{text: fmt.Sprintf(format, args...)}) }

var playNumbers = regexp.MustCompile(`\\d+(\\{[^}]*\\})?`)
"""
s=one(s,'	"math/rand/v2"\n','	"math/rand/v2"\n	"os"\n	"regexp"\n')
s=one(s,'	"slices"\n','	"slices"\n	"strconv"\n')
open(S,'w').write(s)
