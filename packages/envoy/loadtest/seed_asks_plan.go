package main

import (
	"fmt"
	"io"
	"math/rand/v2"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
)

const (
	askSeedDocs      = 1000
	askSeedRoots     = 8000
	seedReadersFile  = "seed-readers.txt"
	seedLinkBlocks   = 100
	seedDismissBatch = 500
	seedAnswerOption = "Continue"
)

func seedReaderLogin(i int) string { return fmt.Sprintf("person-load-reader-%02d", i) }

type rankedCount struct{ count, rank, members int }

func (r rankedCount) check(pop, field string) seedCount {
	return seedCount{Population: pop, Field: field, Want: r.count, Rank: r.rank, Members: r.members}
}

type plannedAskOwner struct {
	project, key, name string
	asks               []*plannedAsk
	count              rankedCount
}

type plannedAsk struct {
	replies, edits, answers, links rankedCount
	question                       int
	replyBytes, answerBytes        []int
	turn, askedOf                  string
	largest                        bool
}

func (a *plannedAsk) textBytes() int {
	n := a.question*(1+a.edits.count) + sumCounts(a.replyBytes) + sumCounts(a.answerBytes)
	// The current answer is present both on the ask and in the answer history.
	if len(a.answerBytes) > 0 {
		n += a.answerBytes[len(a.answerBytes)-1]
	}
	return n
}

func (a *plannedAsk) writeRequests() int {
	n := 1 + a.edits.count + a.answers.count + a.replies.count
	if a.askedOf != "" {
		n++
	}
	if a.answers.count == 0 && a.turn == "" {
		n++
	}
	// The read that stores the display tree of a question over the create's cap
	// (askSeedWriter.storeQuestion).
	if a.overCap() {
		n++
	}
	return n
}

// overCap says the ask's question is longer than a create takes, so the seed stores it below the
// route (askSeedWriter.storeQuestion).
func (a *plannedAsk) overCap() bool { return a.question > asks.InputUnits }

type plannedCommentThread struct {
	count        rankedCount
	rootBytes    int
	replyBytes   []int
	login, state string
}

type plannedSeedReader struct {
	login                                   string
	inbox, unread, dismissed                rankedCount
	inboxBytes, unreadBytes, dismissedBytes int
	dismissedStart                          int
}

type askPlanStat struct {
	population             string
	members, census, total int
}

type askSeedPlan struct {
	issues, docs []plannedAskOwner
	threads      []plannedCommentThread
	readers      []plannedSeedReader
	ordinaryRefs []rankedCount
	largestRefs  []referenceCensusNode
	asks         []*plannedAsk
	stats        []askPlanStat
	requests     int
}

func sumCounts(ns []int) int {
	var sum int
	for _, n := range ns {
		sum += n
	}
	return sum
}

func makeAskSeedPlan(c asksCensus, sf seedFile) (askSeedPlan, error) {
	var p askSeedPlan
	if len(sf.Issues) == 0 || len(sf.Projects) == 0 {
		return p, fmt.Errorf("seed-asks needs seeded issues and projects")
	}
	rng := rand.New(rand.NewPCG(7291, 650))
	ranks := func(pop string, n int) ([]int, error) {
		d := c.Populations[pop]
		if pop == "references" {
			d = c.References.Ordinary
		}
		out, err := censusRanks(d, n)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", pop, err)
		}
		p.stats = append(p.stats, askPlanStat{pop, n, d.Members, sumCounts(out)})
		return out, nil
	}
	assign := func(pop string, n int, shuffle bool) ([]rankedCount, error) {
		values, err := ranks(pop, n)
		if err != nil {
			return nil, err
		}
		out := make([]rankedCount, n)
		for i, count := range values {
			out[i] = rankedCount{count, i + 1, n}
		}
		if shuffle && n > 1 {
			rng.Shuffle(n-1, func(i, j int) { out[i], out[j] = out[j], out[i] })
		}
		return out, nil
	}
	issueAsks, err := assign("issue_asks", len(sf.Issues), true)
	if err != nil {
		return p, err
	}
	docAsks, err := assign("document_asks", min(askSeedDocs, c.Populations["document_asks"].Members), true)
	if err != nil {
		return p, err
	}
	addOwner := func(project, key, name string, count rankedCount) plannedAskOwner {
		owner := plannedAskOwner{project: project, key: key, name: name, count: count, asks: make([]*plannedAsk, count.count)}
		for i := range owner.asks {
			a := new(plannedAsk)
			owner.asks[i] = a
			p.asks = append(p.asks, a)
		}
		return owner
	}
	for i, issue := range sf.Issues {
		p.issues = append(p.issues, addOwner(issue.Project, issue.Key, "", issueAsks[i]))
	}
	for i, count := range docAsks {
		p.docs = append(p.docs, addOwner(sf.Projects[i%len(sf.Projects)], "", fmt.Sprintf("ask-seed-document-%04d", i), count))
	}
	if len(p.asks) == 0 {
		return p, fmt.Errorf("issue_asks and document_asks produce no asks")
	}
	p.asks[len(p.asks)-1].largest = true
	for _, row := range []struct {
		pop string
		set func(*plannedAsk, rankedCount)
	}{
		{"ask_replies", func(a *plannedAsk, r rankedCount) { a.replies = r }},
		{"ask_rewordings", func(a *plannedAsk, r rankedCount) { a.edits = r }},
		{"ask_answers", func(a *plannedAsk, r rankedCount) { a.answers = r }},
		{"ask_inbound_links", func(a *plannedAsk, r rankedCount) { a.links = r }},
	} {
		counts, err := assign(row.pop, len(p.asks), true)
		if err != nil {
			return p, err
		}
		for i, count := range counts {
			row.set(p.asks[i], count)
		}
	}
	readers := c.Populations["reader_threads_inbox"].Members
	if c.Open.People > readers || (c.Open.People == 0) != (c.Open.Total == 0) || c.Open.People > c.Open.Total {
		return p, fmt.Errorf("open_asks: cannot assign %d asks to %d people from %d readers", c.Open.Total, c.Open.People, readers)
	}
	candidates := rng.Perm(len(p.asks))
	agent, human := c.Open.Agent, c.Open.Human
	for _, index := range candidates {
		a := p.asks[index]
		if a.answers.count != 0 || a.replies.count == 0 || agent == 0 {
			continue
		}
		a.turn = "agent"
		agent--
	}
	for _, index := range candidates {
		a := p.asks[index]
		if a.answers.count != 0 || a.turn != "" || human == 0 {
			continue
		}
		a.turn = "human"
		human--
	}
	if agent+human != 0 {
		return p, fmt.Errorf("open_asks: not enough eligible asks to seed %d on the human's turn and %d on the agent's turn", c.Open.Human, c.Open.Agent)
	}
	var openIndex int
	for _, a := range p.asks {
		if a.turn != "" {
			a.askedOf = seedReaderLogin(readers - c.Open.People + openIndex%c.Open.People)
			openIndex++
		}
	}
	p.requests += c.Open.People // register the readers
	p.stats = append(p.stats, askPlanStat{"open_asks_waiting_on_human", c.Open.Total, c.Open.Human, c.Open.Human},
		askPlanStat{"open_asks_waiting_on_agent", c.Open.Total, c.Open.Agent, c.Open.Agent})
	p.stats = append(p.stats, askPlanStat{"open_asks", len(p.asks), c.Open.Total, c.Open.Total})
	questionBytes, err := ranks("ask_question_bytes", len(p.asks))
	if err != nil {
		return p, err
	}
	// The seed stores a question over the create's cap below the route, as data written before
	// the cap, and no write ever took a question and its option past the event body's bound.
	if largest := slices.Max(questionBytes); largest+len(seedAnswerOption) > contracts.DispatchEventBodyMax {
		return p, fmt.Errorf("ask_question_bytes: a %d-byte question and its option exceed the %d units Dispatch ever took for an ask's wording", largest, contracts.DispatchEventBodyMax)
	}
	rng.Shuffle(len(questionBytes), func(i, j int) { questionBytes[i], questionBytes[j] = questionBytes[j], questionBytes[i] })
	answerTotal, replyTotal, linkTotal := 0, 0, 0
	for i, a := range p.asks {
		a.question = questionBytes[i]
		answerTotal += a.answers.count
		replyTotal += a.replies.count
		linkTotal += a.links.count
	}
	answerText, err := ranks("answer_text_bytes", answerTotal)
	if err != nil {
		return p, err
	}
	answerWire, err := ranks("answer_bytes", answerTotal)
	if err != nil {
		return p, err
	}
	askReplyText, err := ranks("ask_reply_body_bytes", replyTotal)
	if err != nil {
		return p, err
	}
	// One-byte minima are necessary for legacy empty bodies that the write API no longer accepts.
	for i, n := range askReplyText {
		askReplyText[i] = max(1, n)
	}
	// Length and thread-size ranks are independent. Feeding the upper tail to every reply of
	// the largest thread would create a much bigger answer than production's.
	rng.Shuffle(len(askReplyText), func(i, j int) { askReplyText[i], askReplyText[j] = askReplyText[j], askReplyText[i] })
	for _, a := range p.asks {
		a.replyBytes, askReplyText = askReplyText[:a.replies.count], askReplyText[a.replies.count:]
		a.answerBytes, answerText = answerText[:a.answers.count], answerText[a.answers.count:]
		for i := range a.answerBytes {
			a.answerBytes[i] = max(a.answerBytes[i], answerWire[i]-107)
		}
		answerWire = answerWire[a.answers.count:]
	}
	largest := p.asks[len(p.asks)-1]
	if len(largest.replyBytes) > 0 {
		largest.replyBytes[0] += max(0, c.Largest.Ask-largest.textBytes())
	} else {
		padSeedQuestion(largest, c.Largest.Ask-largest.textBytes())
	}
	if seeded := largest.textBytes(); seeded < c.Largest.Ask {
		return p, fmt.Errorf("largest ask needs %d text bytes, can seed %d", c.Largest.Ask, seeded)
	}
	var issueBytes, inboxBytes int
	largestIssue := p.issues[len(p.issues)-1]
	for _, a := range largestIssue.asks {
		issueBytes += a.textBytes()
	}
	for _, a := range largestIssue.asks {
		issueBytes += padSeedQuestion(a, c.Largest.Issue-issueBytes)
	}
	if issueBytes < c.Largest.Issue {
		return p, fmt.Errorf("largest issue ask list needs %d text bytes, can seed %d", c.Largest.Issue, issueBytes)
	}
	for _, a := range p.asks {
		if a.turn != "" {
			inboxBytes += a.textBytes()
		}
	}
	for _, a := range p.asks {
		if a.turn != "" {
			inboxBytes += padSeedQuestion(a, c.Largest.Inbox-inboxBytes)
		}
	}
	if inboxBytes < c.Largest.Inbox {
		return p, fmt.Errorf("largest Inbox needs %d text bytes, can seed %d", c.Largest.Inbox, inboxBytes)
	}
	for _, a := range p.asks {
		p.requests += a.writeRequests()
	}
	p.requests += len(p.docs) + blockRequests(linkTotal)

	threadCounts, err := assign("thread_replies", min(askSeedRoots, c.Populations["thread_replies"].Members), false)
	if err != nil {
		return p, err
	}
	threadPosts := len(threadCounts)
	for _, r := range threadCounts {
		threadPosts += r.count
	}
	threadText, err := ranks("thread_body_bytes", threadPosts)
	if err != nil {
		return p, err
	}
	// comment_body_bytes describes all comment posts, including ask replies. Its rank plan is
	// recorded alongside the two disjoint body populations used to choose the actual lengths.
	if _, err := ranks("comment_body_bytes", threadPosts+replyTotal); err != nil {
		return p, err
	}
	for i, n := range threadText {
		threadText[i] = max(1, n)
	}
	rng.Shuffle(len(threadText), func(i, j int) { threadText[i], threadText[j] = threadText[j], threadText[i] })
	p.threads = make([]plannedCommentThread, len(threadCounts))
	var firstPositive int
	for i, r := range threadCounts {
		if r.count == 0 {
			firstPositive = i + 1
		}
		p.threads[i] = plannedCommentThread{count: r, rootBytes: threadText[0], replyBytes: threadText[1 : 1+r.count]}
		threadText = threadText[1+r.count:]
	}
	thread := &p.threads[len(p.threads)-1]
	thread.rootBytes += max(0, c.Largest.Comment-thread.rootBytes-sumCounts(thread.replyBytes))
	p.requests += threadPosts
	inbox, err := assign("reader_threads_inbox", readers, false)
	if err != nil {
		return p, err
	}
	unread, err := assign("reader_threads_unread", readers, false)
	if err != nil {
		return p, err
	}
	dismissed, err := assign("reader_threads_dismissed", readers, false)
	if err != nil {
		return p, err
	}
	nextInbox, nextDismissed := firstPositive, 0
	for i := range readers {
		r := plannedSeedReader{login: seedReaderLogin(i), inbox: inbox[i], unread: unread[i], dismissed: dismissed[i], dismissedStart: nextDismissed}
		if r.unread.count > r.inbox.count || nextInbox+r.inbox.count >= len(p.threads) || nextDismissed+r.dismissed.count > firstPositive {
			return p, fmt.Errorf("%s: not enough threads to place Inbox, unread and dismissed counts", r.login)
		}
		for j := range r.inbox.count {
			t := &p.threads[nextInbox]
			nextInbox++
			t.login, t.state = r.login, "inbox"
			if j < r.unread.count {
				t.state = "unread"
			} else {
				p.requests++
			}
			bytes := seedReplyExcerptBytes(t.rootBytes) + seedReplyExcerptBytes(t.replyBytes[len(t.replyBytes)-1])
			r.inboxBytes += bytes
			if t.state == "unread" {
				r.unreadBytes += bytes
			}
		}
		for range r.dismissed.count {
			t := &p.threads[nextDismissed]
			nextDismissed++
			t.login, t.state = r.login, "dismissed"
			r.dismissedBytes += seedReplyExcerptBytes(t.rootBytes)
		}
		p.requests += (r.dismissed.count + seedDismissBatch - 1) / seedDismissBatch
		p.readers = append(p.readers, r)
	}
	if c.References != nil {
		p.ordinaryRefs, err = assign("references", min(c.References.Ordinary.Members, 2000), false)
		if err != nil {
			return p, err
		}
		p.largestRefs = c.References.Largest
		p.requests += len(p.ordinaryRefs)
		for _, r := range p.ordinaryRefs {
			p.requests += blockRequests(r.count)
		}
		for i, r := range p.largestRefs {
			n, err := referenceRequests(r)
			if err != nil {
				return p, fmt.Errorf("references.largest[%d]: %w", i, err)
			}
			p.requests += n
		}
	}
	return p, nil
}

// GET /me/replies shows a capped first line, not the stored body. Our text is ASCII and
// contains no reference that could cause the server to cut the excerpt earlier.
func seedReplyExcerptBytes(bodyBytes int) int { return min(bodyBytes, 160) }

func padSeedQuestion(a *plannedAsk, deficit int) int {
	if deficit <= 0 {
		return 0
	}
	copies := a.edits.count + 1
	pad := min((deficit+copies-1)/copies, contracts.DispatchEventBodyMax-len(seedAnswerOption)-a.question)
	if pad <= 0 {
		return 0
	}
	a.question += pad
	return copies * pad
}

func blockRequests(edges int) int { return (edges + seedLinkBlocks - 1) / seedLinkBlocks }

func (p askSeedPlan) print(w io.Writer) error {
	for _, stat := range p.stats {
		if _, err := fmt.Fprintf(w, "%s: %d seeded members, %d census members, %d total\n", stat.population, stat.members, stat.census, stat.total); err != nil {
			return err
		}
	}
	if len(p.largestRefs) == 0 {
		if _, err := io.WriteString(w, "references: unmeasured; requests below exclude references\n"); err != nil {
			return err
		}
	} else {
		var edges int
		for _, node := range p.largestRefs {
			edges += node.total()
		}
		if _, err := fmt.Fprintf(w, "largest references: %d members, %d total\n", len(p.largestRefs), edges); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "seed-asks: %d planned Dispatch requests\n", p.requests)
	return err
}

func previewAskSeed() seedFile {
	var sf seedFile
	for _, p := range seedProjects {
		sf.Projects = append(sf.Projects, p.key)
		for i := range p.issues {
			sf.Issues = append(sf.Issues, seedIssue{Project: p.key, Key: fmt.Sprintf("%s-%d", p.key, i+1)})
		}
	}
	sortIssues(sf.Issues)
	return sf
}

func (p askSeedPlan) checkReaderOrder() []string {
	return slices.Collect(func(yield func(string) bool) {
		for _, reader := range p.readers {
			if !yield(reader.login) {
				return
			}
		}
	})
}
