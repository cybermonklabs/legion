//go:build testhooks

package graph_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const referencesAccessConcurrentReads = 8

type referencesAccessClient struct {
	handler http.Handler
	agent   func(method, path string) http.Header
}

func (c referencesAccessClient) Do(t testing.TB, method, path string, body any, login string, header http.Header) (int, bool, []byte) {
	t.Helper()
	var reader io.Reader = http.NoBody
	switch body := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(body)
	default:
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the body of %s %s: %v", method, path, err)
		}
		reader = bytes.NewReader(data)
	}
	request := httptest.NewRequest(method, path, reader)
	request.Header.Set("Content-Type", "application/json")
	for name, values := range header {
		request.Header[textproto.CanonicalMIMEHeaderKey(name)] = values
	}
	switch login {
	case "":
	case apitest.ReferencesAccessAgentReader:
		maps.Copy(request.Header, c.agent(method, path))
	default:
		request.Header.Set("X-Dispatch-User", login)
	}
	response := httptest.NewRecorder()
	c.handler.ServeHTTP(response, request)
	return response.Code, response.Header().Get("ETag") != "", response.Body.Bytes()
}

// TestEachReferencesAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead is Part 1 of
// c-access with a private project, over the nodes the second reader may read. Two servers, each on a
// database of its own, take c-access's seed and the same seed without the rows the second reader may
// not read, and each is sent its own world's whole reads, paired by name: every form of a read as the
// second reader and as the agent whose token names the public project alone, one form for each node
// as the first, and those of X as the third. Each answer of the second reader and of the agent,
// normalized by its world, must be the same on both databases, and carry an ETag on both or on
// neither; the third reader's answers must be the same on both too, with the status that her read names; and a read must not err alike on both. The first reader may read
// every row, so her answers on the two databases differ: the comparison of hers must fail, or the
// normalizer erases a difference. To stay within the 60 s of a small target, both databases are
// seeded at once, eight reads go at a time and each connection keeps the plan of a statement
// (planCacheStore), except that of a read of more than 100 blocks.
//
//nolint:paralleltest // its two databases and their reads already run side by side (withReferencesAccessArms) to end within a case's 60-second cap, and a test beside it would share their processors.
func TestEachReferencesAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead(t *testing.T) {
	withReferencesAccessArms(t, apitest.NewReferencesAccessWorld(), func(t *testing.T, full, without referencesAccessArm) {
		compareReferencesAccess(t, full, without, func(read apitest.ReferencesAccessRead) bool {
			return read.Readable && !read.Backlinks
		})
		referencesAccessTimestampSwap(t, full.world, full.client)
	})
}

// TestEachBacklinksAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead is Part 1 of
// c-access with a private project, over the backlinks read of each issue: whole and by relation, and
// of each but Y by its counts and by windows of one row too, a request for each offset. Each answer
// of the second reader, of the agent and of the third must be the same on both databases, and the second reader's
// reads must hold every readable row. On the full seed, whose rows include private, reserved and
// deleted ones and then the rows of linkBothWays, the summary and the pages of its mentions must be
// the parts of the whole lists, and the summary with mentions=false the one that a database without
// a mention gives.
//
//nolint:paralleltest // its two databases and their reads already run side by side (withReferencesAccessArms) to end within a case's 60-second cap, and a test beside it would share their processors.
func TestEachBacklinksAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead(t *testing.T) {
	withReferencesAccessArms(t, apitest.NewReferencesAccessWorld(), func(t *testing.T, full, without referencesAccessArm) {
		compareReferencesAccess(t, full, without, func(read apitest.ReferencesAccessRead) bool { return read.Backlinks })
		requireReadableRows(t, full)
		linkBothWays(t, full)
		requireSummaryOfTheWholeList(t, full)
		requireLinksOnPurposeAlone(t, full)
	})
}

func requireReadableRows(t *testing.T, full referencesAccessArm) {
	t.Helper()
	reads := map[string]apitest.ReferencesAccessRead{}
	for _, read := range full.world.Reads() {
		reads[read.Name] = read
	}
	for _, issue := range []string{"X", "Y"} {
		rows := full.world.Citing(issue)
		if len(rows) == 0 {
			t.Errorf("the seed holds no readable row that links to %s", issue)
		}
		for _, name := range []string{"GET /api/v1/references to=" + issue, "GET /api/v1/issues/{key}/references of " + issue} {
			read, held := reads[name+" as "+apitest.ReferencesAccessSecondReader]
			if !held {
				t.Errorf("the seed sends no read %q as the second reader", name)
				continue
			}
			status, _, body := read.Send(t, full.client)
			answer := full.world.Normalize(status, body)
			for _, row := range rows {
				if !bytes.Contains(answer, []byte(row)) {
					t.Errorf("%s leaves out %s, which links to %s and which its reader may read", read.Name, row, issue)
				}
			}
		}
	}
}

// TestAReferencesReadOfANodeTheReaderMayNotReadAnswersAsOneNoNodeHolds is Part 1 of c-access with a
// private project, over each node the second reader may not read: the full seed holds it and the
// other database holds no node at its address. Every form of a read is sent as the second reader and
// as the agent. One form for each node as the first reader shows that the seed holds it, and the reads of one node as
// the third show that it is missing for her too where a read takes her, and the refusal of the others,
// which the route answers before it looks for a node.
//
//nolint:paralleltest // its two databases and their reads already run side by side (withReferencesAccessArms) to end within a case's 60-second cap, and a test beside it would share their processors.
func TestAReferencesReadOfANodeTheReaderMayNotReadAnswersAsOneNoNodeHolds(t *testing.T) {
	withReferencesAccessArms(t, apitest.NewReferencesAccessWorld(), func(t *testing.T, full, without referencesAccessArm) {
		compareReferencesAccess(t, full, without, func(read apitest.ReferencesAccessRead) bool { return !read.Readable })
	})
}

// TestEachReferencesAnswerIsItsAnswerWithoutTheItemsAnotherReserved is Part 1 of c-access with no
// private project, where the second reader reads every project and only the first reader's
// reservation decides: one database holds her reserved constraint, lens and finding and the other
// does not, and each answer of the second reader must be the same on both.
//
//nolint:paralleltest // its two databases and their reads already run side by side (withReferencesAccessArms) to end within a case's 60-second cap, and a test beside it would share their processors.
func TestEachReferencesAnswerIsItsAnswerWithoutTheItemsAnotherReserved(t *testing.T) {
	withReferencesAccessArms(t, apitest.NewReferencesAuthorHalfWorld(), func(t *testing.T, full, without referencesAccessArm) {
		compareReferencesAccess(t, full, without, func(apitest.ReferencesAccessRead) bool { return true })
	})
}

func referencesAccessTimestampSwap(t *testing.T, world *apitest.ReferencesAccessWorld, client apitest.Client) {
	t.Helper()
	var path string
	for _, read := range world.Reads() {
		if read.Name == "GET /api/v1/references to=X as alice" {
			path = read.Path
			break
		}
	}
	if path == "" {
		t.Fatal("the seed has no first-reader read of X")
	}
	status, _, raw := client.Do(t, http.MethodGet, path, nil, apitest.ReferencesAccessFirstReader, nil)
	if status != http.StatusOK {
		t.Fatalf("read X for the timestamp substitution: %d %s", status, raw)
	}
	var answer struct {
		Node struct {
			MadeAt string `json:"made_at"`
		} `json:"node"`
		Edges []struct {
			Kind      string `json:"kind"`
			CreatedAt string `json:"created_at"`
			Node      struct {
				Ref string `json:"ref"`
			} `json:"node"`
		} `json:"edges"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	for index, edge := range answer.Edges {
		if edge.Kind != "attached_to" || !strings.HasSuffix(edge.Node.Ref, "/spec") {
			continue
		}
		if answer.Node.MadeAt == "" || answer.Node.MadeAt == edge.CreatedAt {
			t.Fatalf("X and its spec need distinct stored times for the substitution: issue %q, spec %q", answer.Node.MadeAt, edge.CreatedAt)
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		var edges []map[string]json.RawMessage
		if err := json.Unmarshal(body["edges"], &edges); err != nil {
			t.Fatal(err)
		}
		edges[index]["created_at"], _ = json.Marshal(answer.Node.MadeAt)
		body["edges"], _ = json.Marshal(edges)
		swapped, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		before, after := world.Normalize(status, raw), world.Normalize(status, swapped)
		if bytes.Contains(before, []byte("{UNLABELLED")) {
			t.Fatalf("the original X read has an uninventoried scalar: %s", before)
		}
		if bytes.Equal(before, after) {
			t.Fatal("replacing the spec edge's timestamp with X's distinct issue timestamp erased the difference")
		}
		t.Logf("the real-seed X/spec substitution changes normalized bytes: issue %s, spec %s", answer.Node.MadeAt, edge.CreatedAt)
		return
	}
	t.Fatal("the X read has no spec attachment for the timestamp substitution")
}

type referencesAccessArm struct {
	world    *apitest.ReferencesAccessWorld
	client   referencesAccessClient
	database apitest.ReferencesAccessDatabase
}

func withReferencesAccessArms(t *testing.T, world *apitest.ReferencesAccessWorld, compare func(t *testing.T, full, without referencesAccessArm)) {
	t.Helper()
	storetest.SkipWithoutDatabase(t)
	served, compared := make(chan referencesAccessArm, 1), make(chan struct{})
	finish := sync.OnceFunc(func() { close(compared) })
	var side sync.WaitGroup
	side.Go(func() {
		defer close(served)
		t.Run("the full seed", func(t *testing.T) {
			database, client := referencesAccessServer(t)
			served <- referencesAccessArm{world: world, client: client, database: database}
			world.Seed(t, client, database)
			<-compared
		})
	})
	t.Run("against the seed without the hidden rows", func(t *testing.T) {
		defer finish()
		database, client := referencesAccessServer(t)
		full, held := <-served
		if !held {
			t.Fatal("the full seed has no server")
		}
		without := referencesAccessArm{world: world.Without(), client: client, database: database}
		without.world.Seed(t, client, database)
		apitest.PrepareReferencesAccessScalars(t, full.world, without.world)
		compare(t, full, without)
	})
	finish()
	side.Wait()
}

func referencesAccessServer(t *testing.T) (apitest.ReferencesAccessDatabase, referencesAccessClient) {
	t.Helper()
	database := storetest.Open(t)
	database = apitest.PlanCacheStore(t, database, "force_generic_plan", 2)
	rig, agent := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: database}), testserver.NewBrokerCaller(t)
	const token = "a token that names PUB"
	held := apitest.LiveNamedToken(agent.Jkt)
	held.Person, held.Projects = apitest.ReferencesAccessAgentPerson, []string{apitest.ReferencesAccessPublicProject}
	rig.Broker.Says(token, held)
	return database.Pool, referencesAccessClient{handler: rig.Handler, agent: func(method, path string) http.Header {
		return agent.Presenting(t, method, path, token, nil).Header
	}}
}

func compareReferencesAccess(t *testing.T, full, without referencesAccessArm, compares func(apitest.ReferencesAccessRead) bool) {
	t.Helper()
	paired := map[string]apitest.ReferencesAccessRead{}
	for _, read := range without.world.Reads() {
		if compares(read) {
			paired[read.Name] = read
		}
	}
	type readPair struct{ full, without apitest.ReferencesAccessRead }
	var pairs []readPair
	sent := map[string]bool{apitest.ReferencesAccessFirstReader: false, apitest.ReferencesAccessSecondReader: false}
	controlled := map[string]bool{}
	for _, read := range full.world.Reads() {
		compared := compares(read)
		sent[read.Login] = sent[read.Login] || compared
		if !compared {
			continue
		}
		controlled[read.Of] = controlled[read.Of] || read.Login == apitest.ReferencesAccessFirstReader
		other, ok := paired[read.Name]
		if !ok {
			t.Errorf("%s: the world without the second reader's rows sends no read of that name", read.Name)
			continue
		}
		delete(paired, read.Name)
		pairs = append(pairs, readPair{read, other})
	}
	for _, reader := range slices.Sorted(maps.Keys(sent)) {
		if !sent[reader] {
			t.Errorf("%s sends none of the reads compared here", reader)
		}
	}
	for _, of := range slices.Sorted(maps.Keys(controlled)) {
		if !controlled[of] {
			t.Errorf("the first reader sends no read of %s, so a wrong address would answer alike on both databases", of)
		}
	}
	type answer struct {
		status     int
		tagged     bool
		normalized []byte
	}
	type answerPair struct{ full, without answer }
	answered := make([]answerPair, len(pairs))
	send := func(read apitest.ReferencesAccessRead, arm referencesAccessArm, into *answer) func() {
		return func() {
			status, tagged, body := read.Send(t, arm.client)
			*into = answer{status, tagged, arm.world.Normalize(status, body)}
		}
	}
	next := make(chan func(), 2*len(pairs))
	for index, pair := range pairs {
		next <- send(pair.full, full, &answered[index].full)
		next <- send(pair.without, without, &answered[index].without)
	}
	close(next)
	var readers sync.WaitGroup
	for range referencesAccessConcurrentReads {
		readers.Go(func() {
			for read := range next {
				read()
			}
		})
	}
	readers.Wait()
	if slices.ContainsFunc(answered, func(pair answerPair) bool { return pair.full.status == 0 || pair.without.status == 0 }) {
		t.Fatal("a read failed before its answer, so the two databases are not compared")
	}
	differs, firstReaderReads, firstReaderDiffers := map[string]string{}, 0, 0
	for index, pair := range pairs {
		read := pair.full
		fullStatus, withoutStatus := answered[index].full.status, answered[index].without.status
		fullTagged, withoutTagged := answered[index].full.tagged, answered[index].without.tagged
		fullAnswer, withoutAnswer := answered[index].full.normalized, answered[index].without.normalized
		for _, answer := range [][]byte{fullAnswer, withoutAnswer} {
			if bytes.Contains(answer, []byte("{UNLABELLED")) {
				t.Errorf("%s: the answer names a value no seed label names: %s", read.Name, answer)
			}
		}
		alike := fullTagged == withoutTagged && bytes.Equal(fullAnswer, withoutAnswer)
		switch {
		case read.Login == apitest.ReferencesAccessFirstReader:
			if fullStatus != read.FirstReaderStatus {
				t.Errorf("%s answers the first reader %d on the seed, want %d: %s", read.Name, fullStatus, read.FirstReaderStatus, fullAnswer)
			}
			if fullTagged != read.FirstReaderTagged {
				t.Errorf("%s answers the first reader with an ETag: %t on the seed, want %t", read.Name, fullTagged, read.FirstReaderTagged)
			}
			firstReaderReads++
			_, fullBody, _ := bytes.Cut(fullAnswer, []byte(" "))
			_, withoutBody, _ := bytes.Cut(withoutAnswer, []byte(" "))
			if !bytes.Equal(fullBody, withoutBody) {
				firstReaderDiffers++
			}
			continue
		case read.Login == apitest.ReferencesAccessThirdReader && !read.Backlinks:
			wantTagged := read.ThirdReaderStatus == http.StatusOK && !read.Pages
			if fullStatus != read.ThirdReaderStatus || fullTagged != wantTagged || !alike {
				t.Errorf("%s answers %d (an ETag: %t) on the seed and %d (%t) without the second reader's rows, want %d, an ETag: %t and one answer on both: %s",
					read.Name, fullStatus, fullTagged, withoutStatus, withoutTagged, read.ThirdReaderStatus, wantTagged, referencesAccessDifference(fullAnswer, withoutAnswer))
			}
			continue
		case alike && read.Readable && (fullStatus < 200 || fullStatus > 299):
			t.Errorf("%s reads a node the second reader may read and errs alike on both databases: %s", read.Name, fullAnswer)
		}
		if !alike {
			differs[read.Name] = referencesAccessDifference(fullAnswer, withoutAnswer)
			if fullTagged != withoutTagged {
				differs[read.Name] = fmt.Sprintf("an ETag: %t on the seed, %t without", fullTagged, withoutTagged)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(paired)) {
		t.Errorf("%s: the world without the second reader's rows sends a read the full world does not", name)
	}
	for _, name := range slices.Sorted(maps.Keys(differs)) {
		t.Errorf("%s answers otherwise on the seed than without the rows the second reader may not read: %s", name, differs[name])
	}
	if firstReaderDiffers == 0 {
		t.Errorf("none of the first reader's %d answers differs between the seed and the seed without the second reader's rows, though she may read the rows left out: the normalizer erases a difference",
			firstReaderReads)
	}
}

func referencesAccessDifference(full, without []byte) string {
	fullStatus, fullBody, _ := bytes.Cut(full, []byte(" "))
	withoutStatus, withoutBody, _ := bytes.Cut(without, []byte(" "))
	if !bytes.Equal(fullStatus, withoutStatus) {
		return fmt.Sprintf("status %s on the seed, %s without", fullStatus, withoutStatus)
	}
	var fullValue, withoutValue any
	if json.Unmarshal(fullBody, &fullValue) != nil || json.Unmarshal(withoutBody, &withoutValue) != nil {
		return "the body"
	}
	return referencesAccessFirstDifference("", fullValue, withoutValue)
}

func referencesAccessFirstDifference(path string, full, without any) string {
	switch full := full.(type) {
	case map[string]any:
		if without, ok := without.(map[string]any); ok {
			keys := slices.Sorted(maps.Keys(full))
			for key := range without {
				if _, held := full[key]; !held {
					keys = append(keys, key)
				}
			}
			for _, key := range keys {
				if difference := referencesAccessFirstDifference(strings.TrimPrefix(path+"."+key, "."), full[key], without[key]); difference != "" {
					return difference
				}
			}
			return ""
		}
	case []any:
		if without, ok := without.([]any); ok {
			if len(full) != len(without) {
				return fmt.Sprintf("%s: %d rows on the seed, %d without", path, len(full), len(without))
			}
			for index := range full {
				if difference := referencesAccessFirstDifference(fmt.Sprintf("%s[%d]", path, index), full[index], without[index]); difference != "" {
					return difference
				}
			}
			return ""
		}
	}
	if reflect.DeepEqual(full, without) {
		return ""
	}
	return fmt.Sprintf("%s: %s on the seed, %s without", path, referencesAccessShort(full), referencesAccessShort(without))
}

func referencesAccessShort(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	if len(encoded) > 100 {
		return string(encoded[:100]) + "…"
	}
	return string(encoded)
}
