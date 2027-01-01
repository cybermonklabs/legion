"""people-anew-cost.py ROOT: turns the measuring driver of this checkout into one that measures known sessions on legacy sides alone, with the cost of each statement"""
import pathlib, sys
L = pathlib.Path(sys.argv[1], 'scripts/e2e/lib')
def sub(name, *pairs):
    p = L / name; t = p.read_text()
    for old, new in pairs:
        assert t.count(old) == 1, (name, t.count(old), old[:70]); t = t.replace(old, new)
    p.write_text(t)
sub('sign-in-waves-driver.go.txt',
    ('''	sides := []*wavesSide{newWavesSide(t, "legacy", filepath.Join(binaries, "main"), count), newWavesSide(t, "main", filepath.Join(binaries, "main"), count)}
''', '''	sides := []*wavesSide{newWavesSide(t, "legacy-first", filepath.Join(binaries, "main"), count)}
'''),
    ('newWavesSide(t, "candidate", filepath.Join(binaries, "candidate"), count)', 'newWavesSide(t, "legacy-change", filepath.Join(binaries, "candidate"), count)'))
sub('sign-in-waves-stops.go.txt', ('''		for turn := range rounds {
			for h, hang := range hangs {
				for _, kind := range []string{wavesNew, wavesKnown, wavesOver} {
					for i := range sides {
						sides[(turn+h+i)%len(sides)].measured(t, s, kind, turn, hang)
					}
				}
			}
		}
''', '''		if _, err := s.control.Exec(t.Context(), `create extension if not exists pg_stat_statements`); err != nil {
			t.Fatal(err)
		}
		for _, side := range sides {
			side.measured(t, s, wavesNew, -1, hangs[0])
		}
		for turn := range rounds {
			for i := range sides {
				sides[(turn+i)%len(sides)].measured(t, s, wavesKnown, turn, hangs[0])
			}
		}
		for turn := range rounds {
			sides[0].measured(t, s, wavesKnown, rounds+turn, hangs[0])
		}
'''))
sub('sign-in-waves-measure.go.txt',
    ('''	s.hubLost()
	var stop wavesStop
''', '''	s.hubLost()
	if _, err := server.control.Exec(t.Context(), `select pg_stat_statements_reset()`); err != nil {
		t.Fatal(err)
	}
	brokers := s.brokersCPU(t)
	var stop wavesStop
'''),
    ('''	testwait.Pause(2 * time.Second)
	why := map''', '''	row["brokers_cpu_ms"] = s.brokersCPU(t) - brokers
	s.statements(t, server, kind, turn)
	testwait.Pause(2 * time.Second)
	why := map'''),
    ('''func (s *wavesServer) requireDurableCommits(''', '''// brokersCPU is the processor time of the side's processes since they began, at 100 ticks a second.
func (s *wavesSide) brokersCPU(t *testing.T) (ms int64) {
	t.Helper()
	binary := s.binary + "\\x00"
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		command, err := os.ReadFile("/proc/" + entry.Name() + "/cmdline")
		if err != nil || !strings.HasPrefix(string(command)+"\\x00", binary) {
			continue
		}
		text, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		fields := strings.Fields(string(text[strings.LastIndexByte(string(text), ')')+1:]))
		for _, field := range fields[11:13] {
			ticks, err := strconv.ParseInt(field, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			ms += ticks * 10
		}
	}
	return ms
}

func (s *wavesSide) statements(t *testing.T, server *wavesServer, kind string, turn int) {
	t.Helper()
	rows, err := server.control.Query(t.Context(), `select left(regexp_replace(query, '\\s+', ' ', 'g'), 700), calls, plans, total_exec_time, total_plan_time, rows, shared_blks_hit, shared_blks_dirtied, wal_records
		from pg_stat_statements join pg_database on pg_database.oid = dbid where datname = $1 order by total_exec_time + total_plan_time desc limit 30`, s.database)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for place := 0; rows.Next(); place++ {
		var query string
		var calls, plans, count, hit, dirtied, wal int64
		var took, planned float64
		if err := rows.Scan(&query, &calls, &plans, &took, &planned, &count, &hit, &dirtied, &wal); err != nil {
			t.Fatal(err)
		}
		wavesEmit(t, map[string]any{"kind": "statement", "side": s.name, "wave": kind, "turn": turn, "place": place, "query": query, "calls": calls, "plans": plans,
			"exec_ms": int64(took), "plan_ms": int64(planned), "rows": count, "blocks_hit": hit, "blocks_dirtied": dirtied, "wal_records": wal})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func (s *wavesServer) requireDurableCommits('''))
sub('sign-in-waves-driver.go.txt', ('projectaccesstest.NewServer(t, map', 'projectaccesstest.NewReleasedServer(t, map'),
    ('''	name, hub         string
''', '''	name, hub         string
	binary, database  string
'''),
    ('''	s.loginURL = s.mainURL
''', '''	s.loginURL = s.mainURL
	s.binary = binary
	address, err := url.Parse(s.mainURL)
	if err != nil {
		t.Fatal(err)
	}
	s.database = strings.TrimPrefix(address.Path, "/")
'''),
    ('''	"net/http"
''', '''	"net/http"
	"net/url"
'''))
