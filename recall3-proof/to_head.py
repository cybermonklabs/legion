"""to_head.py compile|times FILE: the repair of the check for the search head, each passage replaced exactly once.
compile: what the head needs to build it. times: the time of a statement that reads several projects."""
import sys
part, path = sys.argv[1:]
s = open(path).read()
def put(old, new, n=1):
    global s
    assert s.count(old) == n, (s.count(old), old[:90])
    s = s.replace(old, new)
if part == "compile":
    put("""	// Preserve no-project exact queue work so waiting item counts and derived shares match production;
	// meaning_keyed still keeps only partition windows for recall.
	q := s.newMeaningQueue(parameters, []*meaningVectorArmKind{arm}, meaningVectorReadProjects(parameters), meaningVectorReadsNoProject(parameters), deadline,""",
        """	q := s.newMeaningQueue(parameters, []*meaningVectorArmKind{arm}, meaningVectorReadProjects(parameters), deadline,""")
    put("range searchScanSettings(s.meaningArmsScan(), ", "range searchScanSettings(searchMeaningScan, ")
    put("""[]*meaningVectorArmKind{arm}, nil, false, time.Now()""", """[]*meaningVectorArmKind{arm}, nil, time.Now()""")
    put("""	filled, err := store.ReadSearchItemsFillDone(ctx, m.holder)
	if err != nil {
		return "", err
	}
	if !filled {
		return "search_items_fill", nil
	}
""", "")
    put("""	filled, err := store.ReadSearchItemsFillDone(ctx, m.holder)
	if err != nil {
		return err
	}
	if !filled {
		return errors.New("search_items_fill_not_ready")
	}
""", "")
    put("	filled, err = store.ReadMeaningVectorsFillDone(ctx, m.holder)", "	filled, err := store.ReadMeaningVectorsFillDone(ctx, m.holder)")
else:
    put("""type mrBatchTime struct {
	Elapsed  time.Duration
""", """type mrBatchTime struct {
	Elapsed  time.Duration
	Shared   bool
""")
    put("""	if !strings.HasPrefix(data.SQL, "/* meaning ") {
		return
	}
	project := ""
	if len(data.Args) > searchMeaningSeenParam+3 {
		project, _ = data.Args[searchMeaningSeenParam+3].(string)
	}
""", """	// A candidate statement names a project for each of its rows, and nothing reads its time.
	if !strings.HasPrefix(data.SQL, "/* meaning ") || strings.HasPrefix(data.SQL, "/* meaning candidates ") {
		return
	}
	var projects []string
	if len(data.Args) > searchMeaningSeenParam+3 {
		switch read := data.Args[searchMeaningSeenParam+3].(type) {
		case string:
			projects = []string{read}
		case []string:
			projects = read
		}
	}
""")
    put("""	key := mrBatchKey{Marker: strings.SplitN(data.SQL, " */", 2)[0], Project: project}
	t.mu.Lock()
	t.values[key] = append(t.values[key], entry)
	t.mu.Unlock()
""", """	marker := strings.SplitN(data.SQL, " */", 2)[0]
	t.mu.Lock()
	for index, project := range projects {
		entry.Shared = index > 0
		key := mrBatchKey{Marker: marker, Project: project}
		t.values[key] = append(t.values[key], entry)
	}
	t.mu.Unlock()
""")
    put("""func (t *mrBatchTimes) read(kind, graph, project string) (time.Duration, bool) {""", """func (t *mrBatchTimes) read(kind, graph, project string) (mrBatchTime, bool) {""")
    put("""			return entries[i].Elapsed, true
		}
	}
	return 0, false
""", """			return entries[i], true
		}
	}
	return mrBatchTime{}, false
""")
    put("""			elapsed, completed := m.times.read(kind, arm.graph.Key, proj)
""", """			statement, completed := m.times.read(kind, arm.graph.Key, proj)
""")
    put("""				logged.ElapsedNS = int64(elapsed)
""", """				logged.ElapsedNS = int64(statement.Elapsed)
""")
    put("""			logged.Path, logged.Completed = "read_exactly_bound", exactSet[slice.project]
			elapsed, _ := m.times.read("exact", arm.graph.Key, slice.project)
			logged.ElapsedNS = int64(elapsed)
""", """			logged.Path, logged.Completed = "read_exactly_bound", exactSet[slice.project]
			statement, _ := m.times.read("exact", arm.graph.Key, slice.project)
			logged.ElapsedNS, logged.SharedStatement = int64(statement.Elapsed), statement.Shared
""")
    for kind in ("exact", "short"):
        put(f"""			elapsed, _ := m.times.read("{kind}", arm.graph.Key, slice.project)
			logged.ElapsedNS = int64(elapsed)
""", f"""			statement, _ := m.times.read("{kind}", arm.graph.Key, slice.project)
			logged.ElapsedNS = int64(statement.Elapsed)
""")
    put("""	ElapsedNS       int64        `json:"elapsed_ns,omitempty"`
""", """	ElapsedNS       int64        `json:"elapsed_ns,omitempty"`
	SharedStatement bool         `json:"shared_statement,omitempty"`
""")
    put("""						zBound++
						exactMS += ms
""", """						zBound++
						// The slice that a statement names first counts the statement's time.
						if !slice.SharedStatement {
							exactMS += ms
						}
""")
open(path, "w").write(s)
