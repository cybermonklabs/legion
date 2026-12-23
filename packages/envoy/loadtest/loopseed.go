package main

import (
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const loopSource = "proposals-64796913-byid.tsv"

//go:embed proposals-64796913-byid.tsv
var loopSourceTSV string

const loopHeader = "proposal\tids\tlive_ids\tmet\trejected\tparked\twithdrawn\tother\t" +
	"thread_bytes\treply_lines\tdoc_bytes\tlive_in_driver"

const (
	loopRows        = 891
	loopIDs         = 334_536
	loopLiveIDs     = 7_653
	loopReplyLines  = 130_066
	loopThreadBytes = 564_113_205
	loopDocBytes    = 282_508_175
	loopDriverRows  = 536
	loopEmptyDocs   = 5
)

const (
	loopMiB         = 1 << 20
	loopMarginCap   = loopMiB
	loopMarkdownCap = loopMiB
	loopElementCap  = 65_536
	loopBodyCap     = 32_000
)

const (
	loopEarlierMargin  = loopMarginCap * 95 / 100
	loopLastMargin     = loopMarginCap * 70 / 100
	loopMarkdownBudget = loopMarkdownCap * 95 / 100
	loopSpareQuotes    = 64
	loopQuoteBudget    = loopMarkdownBudget / 2
	loopMaxQuoteRows   = 16_384
	loopMaxParts       = 999
)

const loopBlockBytes = 2

const loopTextParagraphBytes = 512

const (
	loopReviewPageCount = 6_057
	loopPageMedian      = 9_137
	loopPageMean        = 9_954
	loopReviewPageBytes = loopReviewPageCount * loopPageMean
)

const (
	loopStreamBodies = iota + 1
	loopStreamStatuses
	loopStreamPages
)

func loopStream(purpose, index uint64) uint64 { return purpose<<32 | index }

var loopStatusNames = [...]string{"live", "met", "rejected", "parked", "withdrawn", "other"}

const loopStatusLive = 0

type loopRow struct {
	Name         string
	IDs          int
	LiveIDs      int
	Met          int
	Rejected     int
	Parked       int
	Withdrawn    int
	Other        int
	ThreadBytes  int64
	ReplyLines   int
	DocBytes     int64
	LiveInDriver bool
}

func (r loopRow) comments() int { return r.IDs + r.ReplyLines }

func readLoopRows(source, text string) ([]loopRow, error) {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) == 0 || lines[0] != loopHeader {
		head := ""
		if len(lines) > 0 {
			head = lines[0]
		}
		return nil, fmt.Errorf("%s: header is %q, want %q", source, head, loopHeader)
	}
	rows := make([]loopRow, 0, len(lines)-1)
	for n, line := range lines[1:] {
		f := strings.Split(line, "\t")
		if len(f) != 12 {
			return nil, fmt.Errorf("%s line %d: %d columns, want 12", source, n+2, len(f))
		}
		if f[0] == "" {
			return nil, fmt.Errorf("%s line %d: the proposal name is empty", source, n+2)
		}
		var nums [10]int64
		for i, name := range []string{"ids", "live_ids", "met", "rejected", "parked", "withdrawn",
			"other", "thread_bytes", "reply_lines", "doc_bytes"} {
			bits := 32
			if i == 7 || i == 9 {
				bits = 64
			}
			v, err := strconv.ParseInt(f[i+1], 10, bits)
			if err != nil || v < 0 {
				return nil, fmt.Errorf("%s line %d: %s is %q, want a number from 0 to %d",
					source, n+2, name, f[i+1], int64(1)<<(bits-1)-1)
			}
			nums[i] = v
		}
		if f[11] != "yes" && f[11] != "no" {
			return nil, fmt.Errorf("%s line %d: live_in_driver is %q, want yes or no", source, n+2, f[11])
		}
		rows = append(rows, loopRow{
			Name: f[0], IDs: int(nums[0]), LiveIDs: int(nums[1]), Met: int(nums[2]),
			Rejected: int(nums[3]), Parked: int(nums[4]), Withdrawn: int(nums[5]),
			Other: int(nums[6]), ThreadBytes: nums[7], ReplyLines: int(nums[8]),
			DocBytes: nums[9], LiveInDriver: f[11] == "yes",
		})
	}
	if err := checkLoopTotals(source, rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func checkLoopTotals(source string, rows []loopRow) error {
	var ids, live, replies, drivers, empty int
	var thread, doc int64
	for _, r := range rows {
		ids += r.IDs
		live += r.LiveIDs
		replies += r.ReplyLines
		thread += r.ThreadBytes
		doc += r.DocBytes
		if r.LiveInDriver {
			drivers++
		}
		if r.DocBytes == 0 {
			empty++
		}
	}
	for _, c := range []struct {
		name string
		got  int64
		want int64
	}{
		{"rows", int64(len(rows)), loopRows},
		{"ids", int64(ids), loopIDs},
		{"live_ids", int64(live), loopLiveIDs},
		{"reply_lines", int64(replies), loopReplyLines},
		{"thread_bytes", thread, loopThreadBytes},
		{"doc_bytes", doc, loopDocBytes},
		{"live_in_driver rows", int64(drivers), loopDriverRows},
		{"empty doc_bytes rows", int64(empty), loopEmptyDocs},
	} {
		if c.got != c.want {
			return fmt.Errorf("%s: %s totals %d, want %d", source, c.name, c.got, c.want)
		}
	}
	return nil
}

type loopPlan struct {
	Source        string            `json:"source"`
	SourceSHA256  string            `json:"source_sha256"`
	Seed          uint64            `json:"seed"`
	Proposals     []loopProposal    `json:"proposals"`
	ReviewPages   []loopReviewPage  `json:"review_pages"`
	ReviewIndexes []loopReviewIndex `json:"review_indexes"`
	Rehearsal     int               `json:"rehearsal,omitempty"`
	Totals        loopTotals        `json:"totals"`
}

type loopProposal struct {
	Index        int        `json:"index"`
	Name         string     `json:"name"`
	LiveInDriver bool       `json:"live_in_driver"`
	IDs          int        `json:"ids"`
	LiveIDs      int        `json:"live_ids"`
	Met          int        `json:"met"`
	Rejected     int        `json:"rejected"`
	Parked       int        `json:"parked"`
	Withdrawn    int        `json:"withdrawn"`
	Other        int        `json:"other"`
	ReplyLines   int        `json:"reply_lines"`
	ThreadBytes  int64      `json:"thread_bytes"`
	TextBytes    int64      `json:"text_bytes"`
	GeneratedDoc bool       `json:"generated_doc"`
	Parts        []loopPart `json:"parts"`
}

type loopPart struct {
	Index         int   `json:"index"`
	FirstThread   int   `json:"first_thread"`
	Threads       int   `json:"threads"`
	Replies       int   `json:"replies"`
	ThreadBytes   int64 `json:"thread_bytes"`
	MarkdownBytes int64 `json:"markdown_bytes"`
	Elements      int   `json:"elements"`
	QuoteRows     int   `json:"quote_rows"`
	SpareQuotes   int   `json:"spare_quotes"`
	TextBytes     int64 `json:"text_bytes"`
}

type loopReviewPage struct {
	Proposal int   `json:"proposal"`
	Index    int   `json:"index"`
	Bytes    int64 `json:"bytes"`
}

type loopReviewIndex struct {
	Proposal int   `json:"proposal"`
	Pages    int   `json:"pages"`
	Bytes    int64 `json:"bytes"`
}

type loopTotals struct {
	Issues                int     `json:"issues"`
	Parts                 int     `json:"parts"`
	Threads               int     `json:"threads"`
	Replies               int     `json:"replies"`
	CommentRows           int     `json:"comment_rows"`
	ThreadBytes           int64   `json:"thread_bytes"`
	DocumentBytes         int64   `json:"document_bytes"`
	ReviewPages           int     `json:"review_pages"`
	ReviewIndexes         int     `json:"review_indexes"`
	ReviewPageBytes       int64   `json:"review_page_bytes"`
	ReviewPageMedianBytes int64   `json:"review_page_median_bytes"`
	ReviewPageMeanBytes   float64 `json:"review_page_mean_bytes"`
}

type loopThread struct {
	Proposal int
	Index    int
	Part     int
	Quote    string
	Status   string
	Open     bool
	Bodies   []int64
}

// Bytes is what the thread holds in its part's margin: its record, root and replies.
func (t loopThread) Bytes() int64 {
	var n int64
	for _, b := range t.Bodies {
		n += b
	}
	return n
}

func loopSourceSum() string {
	sum := sha256.Sum256([]byte(loopSourceTSV))
	return hex.EncodeToString(sum[:])
}

func loopQuoteRow(proposal, thread int) string {
	return fmt.Sprintf("REQ-%04d-%06d is this requirement's line, and the quote its thread anchors on.",
		proposal, thread)
}

func loopSpareRow(proposal, spare int) string {
	return fmt.Sprintf("REQ-%04d-spare-%02d is a free line for a requirement written during the run.",
		proposal, spare)
}

func loopSpareBytes(proposal int) int {
	n := 0
	for s := range loopSpareQuotes {
		n += len(loopSpareRow(proposal, s)) + loopBlockBytes
	}
	return n
}

func loopPartTitle(name string, part int) string {
	return fmt.Sprintf("# %s, part %03d", name, part+1)
}

func loopGeneratedDoc(proposal int, name string) string {
	return fmt.Sprintf("Proposal %04d (%s) carried no text of its own; this line stands in for it.",
		proposal, name)
}

const loopFiller = "the verified linux spec loop carried this proposal's text here. "

func loopTextParagraph(proposal, part, index, n int) string {
	return loopFillText(fmt.Sprintf("P%04d-%03d-%06d ", proposal, part, index), n)
}

func loopParagraphs(text int64) int {
	return int((text + loopTextParagraphBytes - 1) / loopTextParagraphBytes)
}

func loopTextShare(text int64, i, k int, generated bool) int64 {
	if generated {
		if i == 0 {
			return text
		}
		return 0
	}
	return int64(i+1)*text/int64(k) - int64(i)*text/int64(k)
}

func loopReplies(j, ids, replies int) int {
	return (j+1)*replies/ids - j*replies/ids
}

func loopThreadOffset(j, ids, replies int) int {
	return j + j*replies/ids
}

const (
	loopBodySigma  = 0.55
	loopWeightUnit = 4_000
	loopWeightMin  = loopWeightUnit / 4
	loopWeightMax  = loopWeightUnit * 4
)

func loopBodySizes(seed uint64, index int, r loopRow) []int64 {
	sizes := make([]int64, r.comments())
	rng := rand.New(rand.NewPCG(seed, loopStream(loopStreamBodies, uint64(index))))
	var weights int64
	for i := range sizes {
		w := int64(math.Round(loopWeightUnit * math.Exp(loopBodySigma*rng.NormFloat64())))
		sizes[i] = min(max(w, loopWeightMin), loopWeightMax)
		weights += sizes[i]
	}
	var cum, prev int64
	for i, w := range sizes {
		cum += w
		at := r.ThreadBytes * cum / weights
		sizes[i] = at - prev
		prev = at
	}
	return sizes
}

func loopStatuses(seed uint64, index int, r loopRow) []uint8 {
	out := make([]uint8, 0, r.IDs)
	for status, n := range [...]int{r.LiveIDs, r.Met, r.Rejected, r.Parked, r.Withdrawn, r.Other} {
		for range n {
			out = append(out, uint8(status))
		}
	}
	for len(out) < r.IDs {
		out = append(out, uint8(len(loopStatusNames)-1))
	}
	out = out[:r.IDs]
	rng := rand.New(rand.NewPCG(seed, loopStream(loopStreamStatuses, uint64(index))))
	rng.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

type loopPacked struct {
	part  loopPart
	quote int
}

func (pk loopPacked) with(j, quoteBytes int, row loopRow, totals []int64) loopPacked {
	pk.part.Threads++
	pk.part.QuoteRows++
	pk.part.Replies += loopReplies(j, row.IDs, row.ReplyLines)
	pk.part.ThreadBytes += totals[j]
	pk.quote += quoteBytes
	return pk
}

func (pk loopPacked) fits(spare int, margin int64) bool {
	return pk.part.ThreadBytes <= margin &&
		pk.quote+spare <= loopQuoteBudget &&
		pk.part.QuoteRows+loopSpareQuotes <= loopMaxQuoteRows
}

func loopPackParts(index int, row loopRow, totals []int64) []loopPacked {
	spare := loopSpareBytes(index)
	packed := []loopPacked{{}}
	for j := range row.IDs {
		q := len(loopQuoteRow(index, j)) + loopBlockBytes
		p := &packed[len(packed)-1]
		next := p.with(j, q, row, totals)
		if p.part.Threads > 0 && !next.fits(spare, loopEarlierMargin) {
			packed = append(packed, loopPacked{part: loopPart{FirstThread: j}})
			p = &packed[len(packed)-1]
			next = p.with(j, q, row, totals)
		}
		*p = next
	}
	return packed
}

func loopSplitLast(index int, row loopRow, totals []int64, packed []loopPacked) []loopPacked {
	spare := loopSpareBytes(index)
	at := len(packed) - 1
	last := packed[at]
	if last.fits(spare, loopLastMargin) {
		return packed
	}
	var tail loopPacked
	first := last.part.FirstThread + last.part.Threads
	for j := first - 1; j > last.part.FirstThread; j-- {
		next := tail.with(j, len(loopQuoteRow(index, j))+loopBlockBytes, row, totals)
		if !next.fits(spare, loopLastMargin) {
			break
		}
		tail = next
		first = j
	}
	if tail.part.Threads == 0 {
		return packed
	}
	tail.part.FirstThread = first
	packed[at].part.Threads -= tail.part.Threads
	packed[at].part.Replies -= tail.part.Replies
	packed[at].part.ThreadBytes -= tail.part.ThreadBytes
	packed[at].part.QuoteRows -= tail.part.QuoteRows
	packed[at].quote -= tail.quote
	return append(packed, tail)
}

func planLoopProposal(seed uint64, index int, row loopRow) (loopProposal, error) {
	sizes := loopBodySizes(seed, index, row)
	totals := make([]int64, row.IDs)
	for j := range totals {
		off := loopThreadOffset(j, row.IDs, row.ReplyLines)
		for _, b := range sizes[off : off+1+loopReplies(j, row.IDs, row.ReplyLines)] {
			totals[j] += b
		}
	}
	packed := loopSplitLast(index, row, totals, loopPackParts(index, row, totals))

	text, generated := row.DocBytes, row.DocBytes == 0
	if generated {
		text = int64(len(loopGeneratedDoc(index, row.Name)))
	}
	over := len(loopPartTitle(row.Name, 0)) + loopBlockBytes + loopSpareBytes(index)
	quote := 0
	for _, pk := range packed {
		quote = max(quote, pk.quote)
	}
	over += quote
	room := int64(loopMarkdownBudget-over) * loopTextParagraphBytes / (loopTextParagraphBytes + loopBlockBytes)
	if !generated && room > 0 {
		for len(packed) < int((text+room-1)/room) {
			packed = append(packed, loopPacked{part: loopPart{FirstThread: row.IDs}})
		}
	}
	if len(packed) > loopMaxParts {
		return loopProposal{}, fmt.Errorf("proposal %d (%s) needs %d parts, more than the %d a part number names",
			index, row.Name, len(packed), loopMaxParts)
	}

	p := loopProposal{
		Index: index, Name: row.Name, LiveInDriver: row.LiveInDriver, IDs: row.IDs,
		LiveIDs: row.LiveIDs, Met: row.Met, Rejected: row.Rejected, Parked: row.Parked,
		Withdrawn: row.Withdrawn, Other: row.Other, ReplyLines: row.ReplyLines,
		ThreadBytes: row.ThreadBytes, TextBytes: text, GeneratedDoc: generated,
		Parts: make([]loopPart, len(packed)),
	}
	for i := range packed {
		part := packed[i].part
		part.Index = i
		part.TextBytes = loopTextShare(text, i, len(packed), generated)
		if i == len(packed)-1 {
			part.SpareQuotes = loopSpareQuotes
		}
		paragraphs := loopParagraphs(part.TextBytes)
		part.Elements = 1 + part.QuoteRows + part.SpareQuotes + paragraphs
		part.MarkdownBytes = int64(len(loopPartTitle(row.Name, i))+loopBlockBytes) +
			int64(packed[i].quote) + part.TextBytes + int64(paragraphs*loopBlockBytes)
		if part.SpareQuotes > 0 {
			part.MarkdownBytes += int64(loopSpareBytes(index))
		}
		margin := int64(loopEarlierMargin)
		if i == len(packed)-1 {
			margin = loopLastMargin
		}
		switch {
		case part.ThreadBytes > margin:
			return loopProposal{}, fmt.Errorf("proposal %d (%s) part %d: its threads hold %d bytes, past the %d of its margin budget",
				index, row.Name, i, part.ThreadBytes, margin)
		case part.MarkdownBytes > loopMarkdownBudget:
			return loopProposal{}, fmt.Errorf("proposal %d (%s) part %d: its markdown is %d bytes, past the %d of its budget",
				index, row.Name, i, part.MarkdownBytes, loopMarkdownBudget)
		case part.Elements > loopElementCap:
			return loopProposal{}, fmt.Errorf("proposal %d (%s) part %d: its markdown is %d elements, past the %d one document holds",
				index, row.Name, i, part.Elements, loopElementCap)
		}
		p.Parts[i] = part
	}
	return p, nil
}

func (p *loopPlan) partThreads(proposal, part int) []loopThread {
	pr := p.Proposals[proposal]
	pt := pr.Parts[part]
	row := loopPlanRow(&pr)
	sizes := loopBodySizes(p.Seed, proposal, row)
	statuses := loopStatuses(p.Seed, proposal, row)
	out := make([]loopThread, 0, pt.Threads)
	for j := pt.FirstThread; j < pt.FirstThread+pt.Threads; j++ {
		off := loopThreadOffset(j, pr.IDs, pr.ReplyLines)
		end := off + 1 + loopReplies(j, pr.IDs, pr.ReplyLines)
		out = append(out, loopThread{
			Proposal: proposal,
			Index:    j,
			Part:     part,
			Quote:    loopQuoteRow(proposal, j),
			Status:   loopStatusNames[statuses[j]],
			Open:     statuses[j] == loopStatusLive,
			Bodies:   sizes[off:end:end],
		})
	}
	return out
}

func (p *loopPlan) partDocument(proposal, part int) string {
	pr := p.Proposals[proposal]
	pt := pr.Parts[part]
	var b strings.Builder
	b.Grow(int(pt.MarkdownBytes))
	b.WriteString(loopPartTitle(pr.Name, part))
	b.WriteString("\n\n")
	if pr.GeneratedDoc && pt.TextBytes > 0 {
		b.WriteString(loopGeneratedDoc(proposal, pr.Name))
		b.WriteString("\n\n")
	} else {
		for i, left := 0, pt.TextBytes; left > 0; i++ {
			n := min(left, loopTextParagraphBytes)
			b.WriteString(loopTextParagraph(proposal, part, i, int(n)))
			b.WriteString("\n\n")
			left -= n
		}
	}
	for j := pt.FirstThread; j < pt.FirstThread+pt.Threads; j++ {
		b.WriteString(loopQuoteRow(proposal, j))
		b.WriteString("\n\n")
	}
	for s := range pt.SpareQuotes {
		b.WriteString(loopSpareRow(proposal, s))
		b.WriteString("\n\n")
	}
	return b.String()
}

func loopShare(total int, weights []int) ([]int, error) {
	if total < len(weights) {
		return nil, fmt.Errorf("%d to share over %d weights leaves one of them none", total, len(weights))
	}
	var sum int64
	for _, w := range weights {
		sum += int64(w)
	}
	if sum <= 0 {
		return nil, fmt.Errorf("the %d weights to share %d over add up to %d", len(weights), total, sum)
	}
	out := make([]int, len(weights))
	fracs := make([]float64, len(weights))
	got := 0
	for i, w := range weights {
		q := float64(total) * float64(w) / float64(sum)
		fracs[i] = q - math.Floor(q)
		out[i] = max(int(math.Floor(q)), 1)
		got += out[i]
	}
	order := make([]int, len(weights))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(fracs[b], fracs[a]) })
	for i := 0; got < total; i = (i + 1) % len(order) {
		out[order[i]]++
		got++
	}
	for i := len(order) - 1; got > total; i = (i - 1 + len(order)) % len(order) {
		if j := order[i]; out[j] > 1 {
			out[j]--
			got--
		}
	}
	return out, nil
}

func loopNormalQuantiles(n int) []float64 {
	z := make([]float64, n)
	for i := range z {
		z[i] = math.Sqrt2 * math.Erfinv(2*(float64(i)+0.5)/float64(n)-1)
	}
	return z
}

func loopPageSigma(z []float64, ratio float64) float64 {
	mean := func(sigma float64) float64 {
		var sum float64
		for _, v := range z {
			sum += math.Exp(sigma * v)
		}
		return sum / float64(len(z))
	}
	lo, hi := 0.0, 4.0
	for range 64 {
		mid := (lo + hi) / 2
		if mean(mid) < ratio {
			lo = mid
		} else {
			hi = mid
		}
	}
	return (lo + hi) / 2
}

func loopPageSizes(seed uint64, pages int) []int64 {
	z := loopNormalQuantiles(pages)
	sigma := loopPageSigma(z, float64(loopPageMean)/float64(loopPageMedian))
	weights := make([]float64, pages)
	var sum float64
	for i, v := range z {
		weights[i] = math.Exp(sigma * v)
		sum += weights[i]
	}
	rng := rand.New(rand.NewPCG(seed, loopStream(loopStreamPages, 0)))
	rng.Shuffle(len(weights), func(i, j int) { weights[i], weights[j] = weights[j], weights[i] })
	sizes := make([]int64, pages)
	var cum float64
	var prev int64
	for i, w := range weights {
		cum += w
		at := int64(float64(loopReviewPageBytes) * cum / sum)
		sizes[i] = at - prev
		prev = at
	}
	sizes[pages-1] += loopReviewPageBytes - prev
	return sizes
}

func loopReviewIndexLine(proposal, page int) string {
	return fmt.Sprintf("- review page %03d of proposal %04d is in this review.", page, proposal)
}

func loopReviewIndexTitle(proposal int) string {
	return fmt.Sprintf("# review index of proposal %04d", proposal)
}

func loopReviewIndexBytes(proposal, pages int) int64 {
	n := int64(len(loopReviewIndexTitle(proposal)) + loopBlockBytes)
	for page := range pages {
		n += int64(len(loopReviewIndexLine(proposal, page)) + loopBlockBytes)
	}
	return n
}

func planLoopSeed(seed uint64, rows []loopRow) (*loopPlan, error) {
	if err := checkLoopTotals(loopSource, rows); err != nil {
		return nil, err
	}
	p := &loopPlan{Source: loopSource, SourceSHA256: loopSourceSum(), Seed: seed}
	p.Proposals = make([]loopProposal, len(rows))
	var live []int
	var ids []int
	for i, row := range rows {
		pr, err := planLoopProposal(seed, i, row)
		if err != nil {
			return nil, err
		}
		p.Proposals[i] = pr
		if row.LiveInDriver {
			live = append(live, i)
			ids = append(ids, row.IDs)
		}
	}
	pages, err := loopShare(loopReviewPageCount, ids)
	if err != nil {
		return nil, err
	}
	sizes := loopPageSizes(seed, loopReviewPageCount)
	p.ReviewPages = make([]loopReviewPage, 0, loopReviewPageCount)
	p.ReviewIndexes = make([]loopReviewIndex, 0, len(live))
	at := 0
	for k, proposal := range live {
		for page := range pages[k] {
			p.ReviewPages = append(p.ReviewPages, loopReviewPage{
				Proposal: proposal, Index: page, Bytes: sizes[at],
			})
			at++
		}
		p.ReviewIndexes = append(p.ReviewIndexes, loopReviewIndex{
			Proposal: proposal, Pages: pages[k], Bytes: loopReviewIndexBytes(proposal, pages[k]),
		})
	}
	p.Totals = loopPlanTotals(p)
	return p, nil
}

func loopPlanTotals(p *loopPlan) loopTotals {
	t := loopTotals{
		Issues:                len(p.Proposals),
		ReviewPages:           len(p.ReviewPages),
		ReviewIndexes:         len(p.ReviewIndexes),
		ReviewPageMedianBytes: loopMedian(p.ReviewPages),
	}
	for _, pr := range p.Proposals {
		t.Threads += pr.IDs
		t.Replies += pr.ReplyLines
		t.Parts += len(pr.Parts)
		for _, part := range pr.Parts {
			t.ThreadBytes += part.ThreadBytes
			t.DocumentBytes += part.MarkdownBytes
		}
	}
	t.CommentRows = t.Threads + t.Replies
	for _, page := range p.ReviewPages {
		t.ReviewPageBytes += page.Bytes
		t.DocumentBytes += page.Bytes
	}
	for _, idx := range p.ReviewIndexes {
		t.DocumentBytes += idx.Bytes
	}
	if len(p.ReviewPages) > 0 {
		t.ReviewPageMeanBytes = float64(t.ReviewPageBytes) / float64(len(p.ReviewPages))
	}
	return t
}

func loopMedian(pages []loopReviewPage) int64 {
	if len(pages) == 0 {
		return 0
	}
	sizes := make([]int64, len(pages))
	for i, page := range pages {
		sizes[i] = page.Bytes
	}
	slices.Sort(sizes)
	return sizes[(len(sizes)-1)/2]
}

func loopRehearsal(p *loopPlan, n int) *loopPlan {
	if n <= 0 || n >= len(p.Proposals) {
		return p
	}
	cut := &loopPlan{
		Source:       p.Source,
		SourceSHA256: p.SourceSHA256,
		Seed:         p.Seed,
		Proposals:    p.Proposals[:n],
		Rehearsal:    n,
	}
	for _, page := range p.ReviewPages {
		if page.Proposal < n {
			cut.ReviewPages = append(cut.ReviewPages, page)
		}
	}
	for _, idx := range p.ReviewIndexes {
		if idx.Proposal < n {
			cut.ReviewIndexes = append(cut.ReviewIndexes, idx)
		}
	}
	cut.Totals = loopPlanTotals(cut)
	return cut
}

func runLoopSeedPlan(args []string) error {
	fs := newCommandFlagSet("loop-seed-plan", "[flags]", "Plans the Verified Linux spec loop's seed without a stack. Writes loopseed.plan.json with\nproposals, documents and threads. The default path is under $LOADTEST_ROOT.")
	seed := fs.Uint64("seed", 1, "the seed of every size the plan draws")
	out := fs.String("out", "", "the plan's path (default $LOADTEST_ROOT/loopseed.plan.json)")
	rehearsal := fs.Int("rehearsal", 0, "plan the first n proposals alone, for a rehearsal on a stack too small for the whole seed (0: the whole seed)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}

	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *rehearsal < 0 {
		return fmt.Errorf("-rehearsal %d is not a count of proposals", *rehearsal)
	}
	if *out == "" {
		*out = filepath.Join(loadtestRoot(), "loopseed.plan.json")
	}
	rows, err := readLoopRows(loopSource, loopSourceTSV)
	if err != nil {
		return err
	}
	plan, err := planLoopSeed(*seed, rows)
	if err != nil {
		return err
	}
	plan = loopRehearsal(plan, *rehearsal)
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return err
	}
	lg := newLogger("loop-seed-plan")
	writeJSONFile(*out, plan, 0o644, lg)
	rehearsalNote := ""
	if plan.Rehearsal > 0 {
		rehearsalNote = fmt.Sprintf(" (a rehearsal of %d of %d proposals)", plan.Rehearsal, len(rows))
	}
	lg.Printf("%d issues, %d parts, %d comment rows of %d bytes, %d review pages of %d bytes%s: %s",
		plan.Totals.Issues, plan.Totals.Parts, plan.Totals.CommentRows, plan.Totals.ThreadBytes,
		plan.Totals.ReviewPages, plan.Totals.ReviewPageBytes, rehearsalNote, *out)
	return nil
}
