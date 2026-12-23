package causepaths

import (
	"strings"
	"testing"
)

// An edit's transaction opens holding its locks (api.beginHolding) for applyEditsIn, which is a
// moved wait's site too: the version insert's R1 group comes first, as the recipe orders them.
func TestAnEditsTransactionIsTheVersionInsertGroup(t *testing.T) {
	t.Parallel()
	got := Classify(editPath)
	if got.ID != "version-insert" || got.Role != R1 || got.Frame != "dispatch/api.(*server).applyEditsIn" {
		t.Errorf("an edit's path classifies as %+v, want the R1 group version-insert by its frame applyEditsIn", got)
	}
}

// A title change opens its transaction in writeIssue once it holds the issue's owner: a moved
// wait's site, the owner lock's first among them.
func TestAWriteAtAMovedWaitSiteIsAMovedWait(t *testing.T) {
	t.Parallel()
	got := Classify(patchPath)
	if got.ID != "owner-lock" || got.Role != MovedWait || !strings.HasPrefix(got.Frame, "dispatch/api.(*server).writeIssue") {
		t.Errorf("a title change's path classifies as %+v, want the moved wait owner-lock by its frame writeIssue", got)
	}
}

// Every function that opens a transaction holding its first locks is a moved wait at least: a
// held transaction at a site no moved wait's path names is the held catch-all, never the census.
func TestEveryHeldOpenerIsAnR1PathOrAMovedWait(t *testing.T) {
	t.Parallel()
	catchAll := 0
	for _, pattern := range Held().Frames {
		parts := strings.Split(pattern, ".")
		function := "dispatch/" + parts[0] + "." + strings.Join(parts[1:], ".")
		if len(parts) == 3 {
			function = "dispatch/" + parts[0] + ".(*" + parts[1] + ")." + parts[2]
		}
		got := Classify(function + " file.go:1 < net/http.HandlerFunc.ServeHTTP")
		if got.Role == Census {
			t.Errorf("a transaction opened by %s classifies as the census's %s", pattern, got.ID)
		}
		if got.ID == Held().ID {
			catchAll++
		}
	}
	if catchAll == 0 {
		t.Error("no held opener falls to the catch-all, so the test reads none of it")
	}
}

// The production check classifies by frames alone, so each R1 group and each moved wait names at
// least one, and the census's other none.
func TestEveryR1PathAndMovedWaitHasAFrame(t *testing.T) {
	t.Parallel()
	roles := map[Role]int{}
	for _, path := range Paths() {
		roles[path.Role]++
		if path.Role != Census && len(path.Frames) == 0 {
			t.Errorf("%s %s names no frame, so no long transaction of it would be classified as one", path.Role, path.ID)
		}
		if path.Role == MovedWait && path.Wait == "" {
			t.Errorf("moved wait %s names no lock", path.ID)
		}
	}
	if roles[R1] != 5 || roles[MovedWait] == 0 || roles[Census] == 0 {
		t.Errorf("the table's roles are %v, want the five R1 groups, the moved waits and the census", roles)
	}
}

// A search by meaning opens in beginSearchScan for beginMeaningScan: its census path, ahead of the
// keyword search's. A transaction fixture of the test hook is no row's: the census's other.
func TestASearchByMeaningIsItsCensusPathAndAFixtureIsOther(t *testing.T) {
	t.Parallel()
	if got := Classify(meaningPath); got.ID != "meaning-search" || got.Role != Census {
		t.Errorf("a search by meaning classifies as %+v, want the census path meaning-search", got)
	}
	if got := Classify(fixturePath); got.ID != OtherID || got.Role != Census || got.Frame != "" {
		t.Errorf("a transaction fixture classifies as %+v, want the census's other", got)
	}
	if got := Classify(""); got.ID != OtherID {
		t.Errorf("an empty path classifies as %+v, want the census's other", got)
	}
}

// The display tree retention opens each of its statements in texttreefill.retain, under the fill's
// lease: its census path. The fill's own transactions, which open in the source's reads and the
// trees' inserts, are no row's: the census's other.
func TestTheDisplayTreeRetentionIsItsCensusPath(t *testing.T) {
	t.Parallel()
	const (
		retention = "dispatch/texttreefill.retain texttreefill.go:921 < dispatch/texttreefill.pass < dispatch/texttreefill.Run.func1 < dispatch/duty.exclusiveOn.func2"
		fill      = "dispatch/texttreefill.readSource texttreefill.go:705 < dispatch/texttreefill.nextBatch < dispatch/texttreefill.fillOneBatch < dispatch/texttreefill.fillVersion"
	)
	if got := Classify(retention); got.ID != "text-tree-retention" || got.Role != Census || got.Frame != "dispatch/texttreefill.retain" {
		t.Errorf("a statement of the retention classifies as %+v, want the census path text-tree-retention by its frame retain", got)
	}
	if got := Classify(fill); got.ID != OtherID {
		t.Errorf("a batch read of the fill classifies as %+v, want the census's other", got)
	}
}

// A claim renewal sends each statement from embedqueue.extendClaim, through runWithin: its census
// path, embedding-claims. A retry sends from retryPending, whose death of a row tries the row's
// meaning vector owner key in its statement: the moved wait meaning-owner-key.
func TestTheEmbeddingQueuesRenewalIsItsCensusPath(t *testing.T) {
	t.Parallel()
	const (
		renewal = "dispatch/embedqueue.runWithin claim.go:212 < dispatch/embedqueue.extendClaim < dispatch/embedqueue.(*claimRenewal).renew < dispatch/embedqueue.Deps.embedDocuments"
		retry   = "dispatch/embedqueue.runWithin claim.go:212 < dispatch/embedqueue.runBounded < dispatch/embedqueue.retryPending < dispatch/embedqueue.retryRows"
	)
	if got := Classify(renewal); got.ID != "embedding-claims" || got.Role != Census || got.Frame != "dispatch/embedqueue.extendClaim" {
		t.Errorf("a statement of the renewal classifies as %+v, want the census path embedding-claims by its frame extendClaim", got)
	}
	if got := Classify(retry); got.ID != "meaning-owner-key" || got.Role != MovedWait || got.Frame != "dispatch/embedqueue.retryPending" {
		t.Errorf("a statement of the retry classifies as %+v, want the moved wait meaning-owner-key by its frame retryPending", got)
	}
}

// The card harness's corpus load sends each statement of its plan from runLoadStatement, inside the
// one transaction loadCardCorpus opens: its census path, load-card-corpus, not the census's other.
func TestTheCardCorpusLoadIsItsCensusPath(t *testing.T) {
	t.Parallel()
	const load = "main.runLoadStatement load_card_corpus.go:215 < main.runLoadPlan < main.loadCardCorpus < main.runSubcommand"
	if got := Classify(load); got.ID != "load-card-corpus" || got.Role != Census || got.Frame != "main.runLoadPlan" {
		t.Errorf("a statement of the corpus load classifies as %+v, want the census path load-card-corpus by its frame runLoadPlan", got)
	}
}

// A frame is read as runtime.Frame names a function: a method of a pointer or of a value, a
// closure of either however deep, a method value, and type arguments.
func TestFramesReadMethodsClosuresAndTypeArguments(t *testing.T) {
	t.Parallel()
	for function, want := range map[string]frame{
		"dispatch/docs.(*Service).windowDocument.func2.1":  {pkg: "docs", recv: "Service", name: "windowDocument"},
		"dispatch/embedqueue.CountsDeps.repairParts.func3": {pkg: "embedqueue", recv: "CountsDeps", name: "repairParts"},
		"dispatch/api.settleDeliveryAttempt[...]":          {pkg: "api", name: "settleDeliveryAttempt"},
		"dispatch/api.(*server).patchIssue-fm":             {pkg: "api", recv: "server", name: "patchIssue"},
		"dispatch/embedqueue.commitEmbeddings":             {pkg: "embedqueue", name: "commitEmbeddings"},
		"dispatch/api.(*holder[...]).take.gowrap1":         {pkg: "api", recv: "holder", name: "take"},
		"net/http.HandlerFunc.ServeHTTP":                   {pkg: "http", recv: "HandlerFunc", name: "ServeHTTP"},
	} {
		got, ok := parseFunction(function)
		got.text = ""
		if !ok || got != want {
			t.Errorf("%s reads as %+v (%t), want %+v", function, got, ok, want)
		}
	}
	if _, ok := parseFunction("main"); ok {
		t.Error(`"main", with no package, reads as a function`)
	}
}

// A table this package could not classify by is refused, not read in part.
func TestTheTableRefusesWhatItCannotClassifyBy(t *testing.T) {
	t.Parallel()
	other := `{"id":"other","title":"every other","role":"census","kinds":[],"statements":[],"frames":[]}`
	held := `"held":{"id":"held","title":"held","role":"moved-wait","frames":["api.beginHolding"]}`
	for what, data := range map[string]string{
		"a frame that is no function": `{"paths":[{"id":"a","title":"a","role":"r1","frames":["beginHolding"]},` + other + `],` + held + `}`,
		"an unknown role":             `{"paths":[{"id":"a","title":"a","role":"maybe","frames":["api.a"]},` + other + `],` + held + `}`,
		"no other last":               `{"paths":[` + other + `,{"id":"a","title":"a","role":"r1","frames":["api.a"]}],` + held + `}`,
		"an id twice":                 `{"paths":[{"id":"other","title":"a","role":"r1","frames":["api.a"]},` + other + `],` + held + `}`,
		"a held catch-all of R1":      `{"paths":[` + other + `],"held":{"id":"held","title":"held","role":"r1","frames":["api.a"]}}`,
	} {
		if _, err := load([]byte(data)); err == nil {
			t.Errorf("a table with %s loads", what)
		}
	}
	if _, err := load([]byte(`{"paths":[` + other + `],` + held + `}`)); err != nil {
		t.Errorf("the least table does not load: %v", err)
	}
}
