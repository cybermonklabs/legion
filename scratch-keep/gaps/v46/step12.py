"""step12.py : no call goes more than a handful of times in a minute, whatever the reason."""
K='/legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy/nativeclient/'; G='/legion/scratch/tmp/core62/gaps/v46/'
def edit(p,pairs):
    t=open(p).read()
    for a,b in pairs:
        assert t.count(a)==1,(p,t.count(a),a); t=t.replace(a,b)
    open(p,'w').write(t)
edit(K+'inbox_test.go',[
('	hasSpoken     bool\n','	hasSpoken     bool\n	went          map[string][]time.Time\n	causes        []time.Time\n'),
('had: map[string]bool{}, ','had: map[string]bool{}, went: map[string][]time.Time{}, '),
('''func (w *mailWorld) sends(what string, was *airCall, c *airCall) *airCall {
	c.at = w.now
''','''var searchAnswers = []string{
	"the page comes", "the receipt is answered", "the refusal is answered", "time passes", "the host call succeeds", "the host call fails",
	"the read's answer is lost", "the receipt's answer is lost", "the refusal's answer is lost", "the service makes the page",
}

func lastMinute(times []time.Time, now time.Time) []time.Time {
	return slices.DeleteFunc(slices.Clone(times), func(at time.Time) bool { return now.Sub(at) >= time.Minute })
}

func (w *mailWorld) mayGo() int {
	unanswered := 0
	for pause, at := w.box.limits.repeat, time.Duration(0); at < time.Minute; pause = min(2*pause, w.box.limits.repeatMost) {
		unanswered++
		at += pause
	}
	return unanswered + len(w.stored) + int(w.losses) + len(lastMinute(w.causes, w.now))
}

func (w *mailWorld) sends(what string, was *airCall, c *airCall) *airCall {
	c.at = w.now
	w.went[what+c.ofID] = append(lastMinute(w.went[what+c.ofID], w.now), w.now)
	if n, most := len(w.went[what+c.ofID]), w.mayGo(); n > most {
		w.fails("a %s goes %d times in a minute, and at most %d have a reason", what, n, most)
	}
'''),
('func (w *mailWorld) happens(event string) (happened bool) {\n','''func (w *mailWorld) happens(event string) (happened bool) {
	defer func() {
		if happened && !slices.Contains(searchAnswers, event) {
			w.causes = append(lastMinute(w.causes, w.now), w.now)
		}
	}()
'''),
('	v.had, v.shownAs,','	v.causes, v.went = slices.Clone(v.causes), maps.Clone(v.went)\n	v.had, v.shownAs,'),
('	clear(w.had)\n','	clear(w.had)\n	clear(w.went)\n'),
('	fmt.Fprint(&s, w.here, w.pageEnds, w.counted)\n','''	fmt.Fprint(&s, w.here, w.pageEnds, w.counted)
	for _, what := range slices.Sorted(maps.Keys(w.went)) {
		if left := w.mayGo() - len(lastMinute(w.went[what], w.now)); left < 4 {
			fmt.Fprint(&s, what, left)
		}
	}
'''),
])
edit(G+'builds.py',[("sys.path.insert(0,G+'v46'); import older_builds as O","b('rate-1','11 | a number that the service does not have is asked for without end',(M,'if m.reach <= m.number.Seq || !m.rests() {','if m.reach <= m.number.Seq {'))\nsys.path.insert(0,G+'v46'); import older_builds as O")])
