# Runs in the Job, in packages/envoy: measures only. Adds to the timed test which edit holds what, and what a long hold ran.
import re
p='internal/dispatch/docs/block_index_timed_test.go'; s=open(p).read()
def r(a,b,once=True):
    global s
    assert (s.count(a)==1) or not once,(s.count(a),a); s=s.replace(a,b)
if 'type editTransaction struct' not in s:
    r('	backend  uint32\n	from, to time.Time\n','	in       editTransaction\n	from, to time.Time\n')
    r('type madeEdit struct {','type editTransaction struct {\n	backend uint32\n	began   time.Time\n}\n\ntype madeEdit struct {')
    r('edit.backend == hold.PID && !hold.First.Before(edit.from) && !hold.First.After(edit.to)','edit.in.backend == hold.PID && edit.in.began.Equal(hold.XactStart)')
    r('edit.backend, edit.err = editAsAgent(','edit.in, edit.err = editAsAgent(')
    i=s.index('func editAsAgent('); j=s.index('\n}\n',i); f=s[i:j]
    f=f.replace('(backend uint32, err error) {','(in editTransaction, err error) {').replace('return 0, fmt','return in, fmt')
    f=f.replace('	backend = tx.Conn().PgConn().PID()\n','	in.backend = tx.Conn().PgConn().PID()\n	if err := tx.QueryRow(ctx, `select transaction_timestamp()`).Scan(&in.began); err != nil {\n		return in, err\n	}\n').replace('return backend, ','return in, ')
    s=s[:i]+f+s[j:]
r('	runtime.GC()\n	holds := storetest.SampleAdvisoryHolds(','	runtime.GC()\n	statBefore := h.service.store.Pool.Stat()\n	holds := storetest.SampleAdvisoryHolds(')
r('	made.writer = <-stopped\n','''	made.writer = <-stopped
	statAfter := h.service.store.Pool.Stat()
	var lateBegin time.Duration
	for _, edit := range made.writer {
		lateBegin = max(lateBegin, edit.in.began.Sub(edit.from))
	}
	say("DIAG %s run %d: pool of %d, %d acquires found it empty, acquires took %s in all; %d edits, the longest wait for its transaction %s", made.row, made.run,
		statAfter.MaxConns(), statAfter.EmptyAcquireCount()-statBefore.EmptyAcquireCount(), rounded(statAfter.AcquireDuration()-statBefore.AcquireDuration()), len(made.writer), rounded(lateBegin))
''')
r('		made.holds = append(made.holds, hold)\n	}\n','''		made.holds = append(made.holds, hold)
	}
	for kind, some := range map[string][]storetest.AdvisoryHold{"server": made.holds, "edit": made.edits} {
		var sum time.Duration
		for _, hold := range some {
			sum += hold.Held()
			if hold.Held() > 1500*time.Millisecond {
				say("DIAG %s run %d: %s hold of %s from %s, backend %d: %s", made.row, made.run, kind, rounded(hold.Held()), hold.First.UTC().Format("15:04:05.000"), hold.PID, hold.Longest())
			}
		}
		say("DIAG %s run %d: %d holds of the %s, %s in all", made.row, made.run, len(some), kind, rounded(sum))
		say("TOTAL %s %s: %s", made.row, kind, storetest.TotalParts(some))
		say("ORDER %s %s: %s", made.row, kind, storetest.HoldOrder(some))
	}
''')
open(p,'w').write(s)
p='internal/dispatch/store/storetest/holds.go'; s=open(p).read()
r("coalesce(a.query, '')","coalesce(a.query, '') || ' @' || coalesce(a.wait_event_type || ':' || a.wait_event, 'cpu')")
r('	Query       string\n}\n','''	Query       string
	parts       map[string]time.Duration
}

func (h AdvisoryHold) Longest() string {
	names := make([]string, 0, len(h.parts))
	for name := range h.parts {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool { return h.parts[names[i]] > h.parts[names[j]] })
	var b strings.Builder
	for _, name := range names[:min(6, len(names))] {
		fmt.Fprintf(&b, "[%s %s] ", h.parts[name].Round(time.Millisecond), name)
	}
	return b.String()
}

func TotalParts(holds []AdvisoryHold) string {
	sums, counts := map[string]time.Duration{}, map[string]int{}
	var names []string
	for _, hold := range holds {
		for name, part := range hold.parts {
			if counts[name] == 0 {
				names = append(names, name)
			}
			sums[name] += part
			counts[name]++
		}
	}
	sort.Slice(names, func(i, j int) bool { return sums[names[i]] > sums[names[j]] })
	var b strings.Builder
	for _, name := range names[:min(22, len(names))] {
		fmt.Fprintf(&b, "[%s in %d: %s] ", sums[name].Round(time.Millisecond), counts[name], name)
	}
	return b.String()
}

func HoldOrder(holds []AdvisoryHold) string {
	sorted := append([]AdvisoryHold(nil), holds...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].First.Before(sorted[j].First) })
	var b strings.Builder
	for _, hold := range sorted {
		read := ""
		for name := range hold.parts {
			if strings.HasPrefix(name, "select v.number, case when v.markdown") {
				read = "R"
			}
		}
		fmt.Fprintf(&b, "%s+%d%s ", hold.First.UTC().Format("04:05.00"), hold.Held().Milliseconds(), read)
	}
	return b.String()
}
''')
r('				if i, seen := index[key]; seen {\n','''				if i, seen := index[key]; seen {
					words := strings.Fields(statement)
					part := strings.Join(words[:min(18, len(words))], " ")
					if len(words) > 18 {
						part += " .. " + words[len(words)-1]
					}
					holds[i].parts[part] += at.Sub(holds[i].Last)
''')
r('Samples: 1, Query: statement}','Samples: 1, Query: statement, parts: map[string]time.Duration{}}')
r('	"fmt"\n	"sync"\n','	"fmt"\n	"sort"\n	"strings"\n	"sync"\n')
open(p,'w').write(s)
