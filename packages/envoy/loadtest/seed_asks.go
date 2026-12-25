package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

func runSeedAsks(args []string) error {
	fs := flag.NewFlagSet("seed-asks", flag.ExitOnError)
	var ef endpointFlags
	ef.register(fs)
	censusPath := fs.String("census", "", "counts-only ask census JSON")
	seedPath := fs.String("seed", "", "seed.json path (default $LOADTEST_ROOT/seed.json)")
	preview := fs.Bool("plan-only", false, "print the plan without contacting Dispatch")
	requireReferences := fs.Bool("require-references", false, "refuse an unmeasured references census in plan-only mode")
	verify := fs.Bool("verify", false, "verify the existing seed through Dispatch's read routes")
	dispatchSeed := fs.String("dispatch-seed", "", "the dispatch-seed binary that stores the questions over the create's cap (its --stored-questions), built from the harness's tree; required when the plan holds one")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *verify && (*preview || *censusPath != "") {
		return fmt.Errorf("--verify takes neither --plan-only nor --census")
	}
	if *requireReferences && !*preview {
		return fmt.Errorf("--require-references needs --plan-only")
	}
	if !*verify && *censusPath == "" {
		return fmt.Errorf("--census is required unless --verify is given")
	}
	explicitSeed := *seedPath != ""
	if !explicitSeed {
		*seedPath = filepath.Join(loadtestRoot(), "seed.json")
	}
	dir := filepath.Dir(*seedPath)
	idsPath := filepath.Join(dir, routeSeedIDsFile)
	ctx := context.Background()
	openAPI := func() (*api, endpoints, error) {
		ep, err := ef.resolve()
		if err != nil {
			return nil, endpoints{}, err
		}
		if err := checkStack(ctx, ep); err != nil {
			return nil, endpoints{}, err
		}
		return refsAPI(ep), ep, nil
	}
	if *verify {
		ids, err := readRouteSeedIDs(idsPath)
		if err != nil {
			return err
		}
		if len(ids.Checks) == 0 {
			return fmt.Errorf("%s: no seed-asks verification expectations", idsPath)
		}
		a, _, err := openAPI()
		if err != nil {
			return err
		}
		return verifySeedAsks(ctx, a, ids.Checks)
	}
	body, err := os.ReadFile(*censusPath)
	if err != nil {
		return err
	}
	c, err := decodeAsksCensus(body, *preview && !*requireReferences)
	if err != nil {
		return fmt.Errorf("%s: %w", *censusPath, err)
	}
	sf := previewAskSeed()
	if explicitSeed || !*preview {
		sf, err = readSeed(*seedPath)
		if err != nil {
			return err
		}
	}
	plan, err := makeAskSeedPlan(c, sf)
	if err != nil {
		return err
	}
	if err := plan.print(os.Stdout); err != nil {
		return err
	}
	if *preview {
		return nil
	}
	var overCap int
	for _, a := range plan.asks {
		if a.overCap() {
			overCap++
		}
	}
	if overCap > 0 && *dispatchSeed == "" {
		return fmt.Errorf("the plan holds %d questions over the create's cap of %d units, which need --dispatch-seed", overCap, asks.InputUnits)
	}
	a, ep, err := openAPI()
	if err != nil {
		return err
	}
	s := askSeedWriter{api: a, dispatchSeed: *dispatchSeed}
	if overCap > 0 {
		if s.databaseURLFile, err = writeDatabaseURLFile(dir, ep.pg); err != nil {
			return err
		}
		defer func() { _ = os.Remove(s.databaseURLFile) }()
	}
	ids, err := writeAskSeed(ctx, s, sf, c, plan)
	if err != nil {
		return err
	}
	if overCap > 0 {
		log.Printf("seed-asks: stored %d questions over the create's cap through %s", overCap, *dispatchSeed)
	}
	if err := os.WriteFile(filepath.Join(dir, seedReadersFile), []byte(strings.Join(plan.checkReaderOrder(), "\n")+"\n"), 0o644); err != nil {
		return err
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return os.WriteFile(idsPath, append(b, '\n'), 0o644)
}

// askSeedWriter writes the seed through Dispatch's routes, and a question over the cap a create
// takes through dispatchSeed's --stored-questions on the database databaseURLFile names
// (storeQuestion).
type askSeedWriter struct {
	api                           *api
	dispatchSeed, databaseURLFile string
}

// writeDatabaseURLFile writes url to a file of its own under dir, readable by its owner alone, and
// answers its path, so no password reaches dispatch-seed's command line.
func writeDatabaseURLFile(dir, url string) (string, error) {
	f, err := os.CreateTemp(dir, "seed-asks-database-url-*")
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(url)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

var askSeedActor = sessionActor("ses-ask-seed")

func (s askSeedWriter) request(ctx context.Context, method, path string, w who, body map[string]any, out any) error {
	var payload any
	if body != nil {
		if w.person == "" {
			body["actor"] = askSeedActor
		}
		payload = body
	}
	res := s.api.call(ctx, method, path, w, payload)
	if !res.ok() {
		return fmt.Errorf("%s %s: %d %s %v", method, path, res.status, trunc(res.body), res.err)
	}
	if out != nil {
		if err := json.Unmarshal(res.body, out); err != nil {
			return fmt.Errorf("decode %s %s: %w", method, path, err)
		}
	}
	return nil
}

func parallelSeedWrites(ctx context.Context, n int, write func(context.Context, int) error) error {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(refWorkers)
	for i := range n {
		if ctx.Err() != nil {
			break
		}
		g.Go(func() error { return write(ctx, i) })
	}
	return g.Wait()
}

type seedAskOwnerResult struct {
	id     string
	checks []askSeedCheck
	asks   []seedWrittenAsk
}
type seedWrittenAsk struct {
	id, ref string
	links   int
	largest bool
}

func writeAskSeed(ctx context.Context, s askSeedWriter, sf seedFile, c asksCensus, p askSeedPlan) (routeSeedIDs, error) {
	for _, r := range p.readers[len(p.readers)-c.Open.People:] {
		// The stack's identity header signs the reader in before handAskOn checks that login.
		if err := s.request(ctx, "GET", "/api/v1/me/replies?state=inbox", who{person: r.login}, nil, nil); err != nil {
			return routeSeedIDs{}, err
		}
	}
	ids := routeSeedIDs{LargestAsksKey: p.issues[len(p.issues)-1].key, LargestReader: p.readers[len(p.readers)-1].login}
	owners := slices.Concat(p.issues, p.docs)
	type ownerWork struct{ index, requests int }
	work := make([]ownerWork, len(owners))
	for i, owner := range owners {
		work[i].index = i
		if owner.name != "" {
			work[i].requests++ // the project document
		}
		for _, ask := range owner.asks {
			work[i].requests += ask.writeRequests()
		}
	}
	slices.SortStableFunc(work, func(a, b ownerWork) int { return cmp.Compare(b.requests, a.requests) })
	written := make([]seedAskOwnerResult, len(owners))
	log.Printf("seed-asks: writing asks on %d issues and %d project documents", len(p.issues), len(p.docs))
	if err := parallelSeedWrites(ctx, len(owners), func(ctx context.Context, i int) error {
		i = work[i].index
		owner := owners[i]
		var err error
		written[i], err = s.writeOwner(ctx, owner, owner.key == ids.LargestAsksKey, c.Largest)
		return err
	}); err != nil {
		return ids, err
	}
	var links []string
	for i, owner := range written {
		if i >= len(p.issues) {
			ids.DocIDs = append(ids.DocIDs, owner.id)
		}
		ids.Checks = append(ids.Checks, owner.checks...)
		for _, ask := range owner.asks {
			if ask.largest {
				ids.LargestAskID = ask.id
			} else {
				ids.AskIDs = append(ids.AskIDs, ask.id)
			}
			for range ask.links {
				links = append(links, ask.ref)
			}
		}
	}
	log.Printf("seed-asks: writing %d backlinks and %d comment threads", len(links), len(p.threads))
	if err := s.writeBlocks(ctx, sf.Projects, "ask-seed-backlink", links); err != nil {
		return ids, err
	}
	threads := make([]string, len(p.threads))
	// The plan stores threads in ascending reply-count order.
	if err := parallelSeedWrites(ctx, len(p.threads), func(ctx context.Context, i int) error {
		i = len(p.threads) - 1 - i
		var err error
		threads[i], err = s.writeThread(ctx, sf.Issues[i%len(sf.Issues)].Key, p.threads[i])
		return err
	}); err != nil {
		return ids, err
	}
	if err := parallelSeedWrites(ctx, len(p.readers), func(ctx context.Context, i int) error {
		r := p.readers[i]
		return s.dismissThreads(ctx, r.login, threads[r.dismissedStart:r.dismissedStart+r.dismissed.count])
	}); err != nil {
		return ids, err
	}
	for i, id := range threads {
		t := p.threads[i]
		check := askSeedCheck{Member: id, Path: "/api/v1/comments/" + id, Counts: []seedCount{t.count.check("thread_replies", "replies")}, TextBytes: t.rootBytes + sumCounts(t.replyBytes)}
		if i == len(threads)-1 {
			ids.LargestCommentID = id
			check.Largest = true
			check.MinBytes = c.Largest.Comment
		} else {
			ids.CommentIDs = append(ids.CommentIDs, id)
		}
		ids.Checks = append(ids.Checks, check)
	}
	ids.Checks = append(ids.Checks, askSeedCheck{Member: "global Inbox", Path: "/api/v1/inbox", Login: seedPerson, Largest: true, MinBytes: c.Largest.Inbox,
		Counts: []seedCount{{Population: "open_asks", Field: "$", Want: c.Open.Total},
			{Population: "open_asks_human", Field: "waiting_on:human", Want: c.Open.Human},
			{Population: "open_asks_agent", Field: "waiting_on:agent", Want: c.Open.Agent},
			{Population: "open_asks_people", Field: "waiting_on_person", Want: c.Open.People}}})
	for _, r := range p.readers {
		for _, state := range []struct {
			name  string
			rank  rankedCount
			bytes int
		}{{"inbox", r.inbox, r.inboxBytes}, {"unread", r.unread, r.unreadBytes}, {"dismissed", r.dismissed, r.dismissedBytes}} {
			check := askSeedCheck{Member: r.login, Login: r.login, Path: "/api/v1/me/replies?state=" + state.name, Counts: []seedCount{state.rank.check("reader_threads_"+state.name, "rows")}, TextBytes: state.bytes, Largest: r.login == ids.LargestReader}
			if check.Largest && state.name == "inbox" {
				check.MinBytes = c.Largest.Reader
			}
			ids.Checks = append(ids.Checks, check)
		}
	}
	log.Printf("seed-asks: writing %d ordinary and %d largest reference targets", len(p.ordinaryRefs), len(p.largestRefs))
	if err := s.writeReferenceTargets(ctx, sf, p, &ids); err != nil {
		return ids, err
	}
	return ids, nil
}

func (s askSeedWriter) upload(ctx context.Context, path, name, content string) (struct{ ID, Slug string }, error) {
	var result struct {
		Artifact struct{ ID, Slug string } `json:"artifact"`
	}
	err := s.request(ctx, "POST", path, who{}, map[string]any{"name": name + ".md", "content": content}, &result)
	if err == nil && (result.Artifact.ID == "" || result.Artifact.Slug == "") {
		err = fmt.Errorf("%s: upload %s has no artifact id or slug", path, name)
	}
	return result.Artifact, err
}

func (s askSeedWriter) writeOwner(ctx context.Context, owner plannedAskOwner, largest bool, b censusLargestBytes) (seedAskOwnerResult, error) {
	var result seedAskOwnerResult
	id, pop, ownerPath, ref := owner.key, "issue_asks", "/api/v1/issues/"+owner.key, "dispatch://"+owner.key
	if owner.name != "" {
		doc, err := s.upload(ctx, "/api/v1/projects/"+owner.project+"/artifacts", owner.name, "# A seeded project document\n")
		if err != nil {
			return result, err
		}
		id, pop, ownerPath, ref = doc.ID, "document_asks", "/api/v1/artifacts/"+doc.ID, "dispatch://"+owner.project+"/artifact/"+doc.Slug
	}
	result.id = id
	list := askSeedCheck{Member: id, Path: ownerPath + "/asks", Counts: []seedCount{owner.count.check(pop, "$")}, Largest: largest}
	if largest {
		list.Path += "?thread=1"
		list.MinBytes = b.Issue
	}
	for _, planned := range owner.asks {
		ask, err := s.writeAsk(ctx, ownerPath, planned)
		if err != nil {
			return result, err
		}
		ask.ref = ref + "/ask/" + ask.id
		result.asks = append(result.asks, ask)
		check := askSeedCheck{Member: ask.id, Path: "/api/v1/asks/" + ask.id, Largest: planned.largest, TextBytes: planned.textBytes(), Counts: []seedCount{
			planned.replies.check("ask_replies", "replies"), planned.edits.check("ask_rewordings", "edits"), planned.answers.check("ask_answers", "answers"), planned.links.check("ask_inbound_links", "ask.referenced_by_count")}}
		if planned.largest {
			check.MinBytes = b.Ask
		}
		result.checks = append(result.checks, check)
		list.TextBytes += planned.question
		if largest {
			list.TextBytes += planned.textBytes() - planned.question
		}
	}
	result.checks = append(result.checks, list)
	return result, nil
}

type seedAskWrite struct {
	ID       string  `json:"id"`
	EditedAt *string `json:"edited_at"`
	Answer   *struct {
		At string `json:"at"`
	} `json:"answer"`
}

func (s askSeedWriter) writeAsk(ctx context.Context, owner string, p *plannedAsk) (seedWrittenAsk, error) {
	var opened seedAskWrite
	question := seedText(p.question, 0)
	created, overCap := dispatchtext.HeadUnits16(question, asks.InputUnits)
	if err := s.request(ctx, "POST", owner+"/asks", who{}, map[string]any{"question": created, "options": []map[string]string{{"label": seedAnswerOption}}}, &opened); err != nil {
		return seedWrittenAsk{}, err
	}
	if opened.ID == "" {
		return seedWrittenAsk{}, fmt.Errorf("%s/asks: no ask id", owner)
	}
	id := opened.ID
	if overCap {
		if err := s.storeQuestion(ctx, id, question); err != nil {
			return seedWrittenAsk{}, err
		}
	}
	path := "/api/v1/asks/" + id
	if p.askedOf != "" {
		if err := s.request(ctx, "PUT", path+"/asked-of", who{person: seedPerson}, map[string]any{"asked_of": p.askedOf}, nil); err != nil {
			return seedWrittenAsk{}, err
		}
	}
	for i := range p.edits.count {
		opened = seedAskWrite{}
		if err := s.request(ctx, "PATCH", path, who{}, map[string]any{"question": seedText(p.question, i+1)}, &opened); err != nil {
			return seedWrittenAsk{}, err
		}
		if opened.EditedAt == nil {
			return seedWrittenAsk{}, fmt.Errorf("%s: rewording has no edited_at", path)
		}
	}
	for i, n := range p.replyBytes {
		body := map[string]any{"body": seedText(n, i), "ask_id": id}
		if i == len(p.replyBytes)-1 && p.turn == "agent" {
			body["turn"] = "agent"
		}
		if err := s.request(ctx, "POST", owner+"/comments", who{}, body, nil); err != nil {
			return seedWrittenAsk{}, err
		}
	}
	for i, n := range p.answerBytes {
		body := map[string]any{"expected_edited_at": opened.EditedAt, "selected": []string{seedAnswerOption}}
		if n > 0 {
			body["text"] = seedText(n, i)
		}
		if i > 0 {
			if opened.Answer == nil || opened.Answer.At == "" {
				return seedWrittenAsk{}, fmt.Errorf("%s: previous answer has no timestamp", path)
			}
			body["expected_answer_at"] = opened.Answer.At
		}
		if err := s.request(ctx, "POST", path+"/answer", who{person: "person-ask-answerer"}, body, &opened); err != nil {
			return seedWrittenAsk{}, err
		}
	}
	if p.answers.count == 0 && p.turn == "" {
		if err := s.request(ctx, "POST", path+"/resolve", who{}, map[string]any{"kind": "resolved", "reason": "The seeded decision was withdrawn."}, nil); err != nil {
			return seedWrittenAsk{}, err
		}
	}
	return seedWrittenAsk{id: id, links: p.links.count, largest: p.largest}, nil
}

// storeQuestion stores question, longer than a create takes, over the cut one the create took, as
// an ask written before the server capped questions holds it: dispatch-seed's --stored-questions
// writes it, through the server's own index of the ask's parts (cmd/dispatch-seed's
// StoreQuestions). Production still serves such questions, and the census's question sizes
// include them; the rewordings after it are writes of the route, which takes them at any length. A
// read with display trees then stores the question's tree, which production holds for each
// question, written with it or by the fill.
func (s askSeedWriter) storeQuestion(ctx context.Context, id, question string) error {
	line, err := json.Marshal(map[string]string{"id": id, "question": question})
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, s.dispatchSeed, "--database-url-file", s.databaseURLFile, "--stored-questions")
	cmd.Stdin = bytes.NewReader(append(line, '\n'))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("store the %d-byte question of ask %s with %s: %w: %s", len(question), id, s.dispatchSeed, err, bytes.TrimSpace(out))
	}
	path := "/api/v1/asks/" + id
	if res := s.api.callRawRequest(ctx, "GET", path, who{}, "", nil, requestHeaders{trees: true}); res.err != nil || res.status != http.StatusOK {
		return fmt.Errorf("GET %s with display trees: status %d: %v", path, res.status, res.err)
	}
	return nil
}

func seedText(n, variation int) string {
	if n == 0 {
		return ""
	}
	const words = "a reviewer reads the dispatch thread and checks the decision in the current version "
	var b strings.Builder
	b.Grow(n)
	b.WriteByte(byte('A' + variation%26))
	if n > 1 {
		// The first two bytes distinguish the rewordings even at short lengths.
		b.WriteByte(byte('a' + variation/26%26))
	}
	paragraphStart := 0
	for b.Len() < n {
		// Long calls carry multiple blocks; Dispatch bounds each block, not the whole comment.
		if b.Len()-paragraphStart >= 8000 && n-b.Len() >= 3 {
			b.WriteString("\n\n")
			paragraphStart = b.Len()
		}
		piece := words[:min(len(words), n-b.Len())]
		if b.Len()+len(piece) == n && strings.HasSuffix(piece, " ") {
			b.WriteString(piece[:len(piece)-1])
			b.WriteByte('x')
			break
		}
		b.WriteString(piece)
	}
	return b.String()
}

func (s askSeedWriter) writeThread(ctx context.Context, key string, t plannedCommentThread) (string, error) {
	path := "/api/v1/issues/" + key + "/comments"
	person := who{person: t.login}
	var root struct {
		ID string `json:"id"`
	}
	if err := s.request(ctx, "POST", path, person, map[string]any{"body": seedText(t.rootBytes, 0)}, &root); err != nil {
		return "", err
	}
	if root.ID == "" {
		return "", fmt.Errorf("%s: comment has no id", path)
	}
	var reply struct {
		CreatedAt string `json:"created_at"`
	}
	for i, n := range t.replyBytes {
		if err := s.request(ctx, "POST", path, who{}, map[string]any{"body": seedText(n, i), "reply_to": root.ID}, &reply); err != nil {
			return "", err
		}
	}
	if t.state == "inbox" {
		if reply.CreatedAt == "" {
			return "", fmt.Errorf("%s: reply has no timestamp", root.ID)
		}
		if err := s.request(ctx, "PUT", "/api/v1/me/threads/"+root.ID+"/read", person, map[string]any{"read_through": reply.CreatedAt}, nil); err != nil {
			return "", err
		}
	}
	return root.ID, nil
}

func (s askSeedWriter) dismissThreads(ctx context.Context, login string, ids []string) error {
	type seenReply struct {
		Version int `json:"version"`
	}
	for batch := range slices.Chunk(ids, seedDismissBatch) {
		rows := make([]string, len(batch))
		seen := make(map[string]seenReply, len(batch))
		for i, id := range batch {
			row := "reply:" + id
			rows[i] = row
			seen[row] = seenReply{Version: 0} // A new thread's mark starts at version zero.
		}
		var result struct {
			Dismissed int `json:"dismissed"`
		}
		if err := s.request(ctx, "POST", "/api/v1/me/inbox/dismiss", who{person: login}, map[string]any{"threads": rows, "seen_replies": seen}, &result); err != nil {
			return err
		}
		if result.Dismissed != len(rows) {
			return fmt.Errorf("dismiss threads for %s: dismissed %d of %d", login, result.Dismissed, len(rows))
		}
	}
	return nil
}

func seedReferenceCheck(ref string, largest bool, counts []seedCount) askSeedCheck {
	return askSeedCheck{Member: ref, Path: "/api/v1/references?to=" + url.QueryEscape(ref), Largest: largest, Counts: counts}
}
