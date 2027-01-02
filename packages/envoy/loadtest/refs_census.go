package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/bits"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/time/rate"
)

var refsCensusKinds = [...]string{
	"artifact", "ask", "ask_block", "block", "comment", "comment_block", "component", "constraint", "interaction", "issue",
	"lens", "lens_block", "lens_kind", "message", "message_block", "result", "risk",
}

type refsCensusDraw struct {
	kind      string
	live      uint64
	addresses []string
	quota     int
	remainder uint64
}

type refsCensusCandidate struct {
	address string
	bound   int
}

type refsCensusReader struct {
	Kind         string   `json:"kind"`
	Person       string   `json:"person,omitempty"`
	Service      string   `json:"service,omitempty"`
	Session      string   `json:"session,omitempty"`
	Project      string   `json:"project,omitempty"`
	ProjectScope string   `json:"project_scope,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	Cut          string   `json:"cut,omitempty"`
}

type refsCensusReport struct {
	Reader        refsCensusReader          `json:"reader"`
	Complete      bool                      `json:"complete"`
	Reads         map[string]map[string]int `json:"reads"`
	WithNoneShare float64                   `json:"with_none_share"`
}

type refsCensusClient struct {
	base    *url.URL
	token   string
	http    *http.Client
	limiter *rate.Limiter
}

const refsCensusSynopsis = "ordinary --draws FILE [--n 2000] --dispatch URL --token-file FILE --out FILE [--rate 2]\n" +
	"       loadgen refs-census largest --candidates FILE --dispatch URL --token-file FILE --out FILE [--rate 2]"

const refsCensusHelp = `ordinary samples the inbound-reference counts of --n nodes. Each line of --draws is
"<kind><TAB><live row count><TAB><dispatch:// address>", with the kind's total repeated on each of its
lines, in the order of the MD5 of the database row's id, for every kind with live rows. Each kind
gets its share of --n; a 400 or 404 takes the kind's next draw. --out holds the sample count, the
count with no edges, percentiles and the maximum; <out>.report.json the reader and the attempts by
kind and status.

largest finds the twenty nodes with the most inbound references. --candidates starts with
"# unlisted_upper_bound<TAB><bound>", then holds "<upper bound><TAB><dispatch:// address>" lines, whose
bounds apply to the route's full inbound edge counts. It reads in descending bound order until the
twentieth total proves the rest smaller, and fails where the bounds do not prove it. --out holds the
twenty; <out>.addresses.json their addresses.

Both make one request at a time and retry a 5xx or a transport failure up to three times; one that
still fails leaves the census incomplete. Never commit the inputs or <out>.*.json: they hold
addresses or the reader's identity.`

func runRefsCensus(args []string) (err error) {
	var mode string
	if len(args) > 0 && (args[0] == "ordinary" || args[0] == "largest") {
		mode, args = args[0], args[1:]
	}
	fs := newCommandFlagSet("refs-census", flag.ContinueOnError)
	base := fs.String("dispatch", "", "Dispatch base URL")
	tokenFile := fs.String("token-file", "", "file holding the Dispatch bearer")
	out := fs.String("out", "", "output JSON file")
	perSecond := fs.Float64("rate", 2, "maximum requests per second, including retries")
	var input string
	var n int
	if mode != "largest" {
		fs.StringVar(&input, "draws", "", "ordinary: ordered draws TSV")
		fs.IntVar(&n, "n", 2000, "ordinary: number of targets that must answer 200")
	}
	if mode != "ordinary" {
		fs.StringVar(&input, "candidates", "", "largest: candidate bounds TSV")
	}
	var removed removedFlag
	removed.register(fs, "token", "-token-file")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if mode == "" || fs.NArg() != 0 || *base == "" || *tokenFile == "" || *out == "" || input == "" {
		return errors.New("usage: loadgen refs-census " + refsCensusSynopsis)
	}
	if *perSecond <= 0 || !finite(*perSecond) || (mode == "ordinary" && n <= 0) {
		return errors.New("--rate and --n must be positive")
	}
	endpoint, err := url.Parse(*base)
	if err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" {
		return errors.New("--dispatch must be an HTTP(S) base URL without credentials, query or fragment")
	}
	var token string
	if err := readCredentials(credentialFile{"-token", "-token-file", *tokenFile, &token}); err != nil {
		return err
	}
	defer func() { err = redactToken(err, token) }()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client := refsCensusClient{
		base: endpoint, token: token, limiter: rate.NewLimiter(rate.Limit(*perSecond), 1),
		http: noRedirectClient(30 * time.Second),
	}
	defer client.http.CloseIdleConnections()
	switch mode {
	case "ordinary":
		draws, err := readRefsCensusDraws(input, n)
		if err != nil {
			return err
		}
		dist, report, readErr := client.ordinary(ctx, draws, n)
		if err := writeRefsCensusJSON(*out+".report.json", report); err != nil {
			return errors.Join(readErr, err)
		}
		if readErr != nil {
			return readErr
		}
		return writeRefsCensusJSON(*out, dist)
	default:
		candidates, unlisted, err := readRefsCensusCandidates(input)
		if err != nil {
			return err
		}
		nodes, addresses, err := client.largest(ctx, candidates, unlisted)
		if err != nil {
			return err
		}
		if err := writeRefsCensusJSON(*out+".addresses.json", addresses); err != nil {
			return err
		}
		return writeRefsCensusJSON(*out, nodes)
	}
}

func scanRefsCensusTSV(path string, row func(int, string) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	for line := 1; scanner.Scan(); line++ {
		if err := row(line, scanner.Text()); err != nil {
			return fmt.Errorf("%s:%d: %w", path, line, err)
		}
	}
	return scanner.Err()
}

func refsCensusAddress(s string) bool {
	address, ok := strings.CutPrefix(s, "dispatch://")
	return ok && address != "" && !strings.ContainsAny(address, "\t\r\n")
}

func readRefsCensusDraws(path string, n int) ([]refsCensusDraw, error) {
	draws := make([]refsCensusDraw, len(refsCensusKinds))
	seen := make(map[string]struct{})
	err := scanRefsCensusTSV(path, func(_ int, row string) error {
		kind, rest, _ := strings.Cut(row, "\t")
		count, address, _ := strings.Cut(rest, "\t")
		index, ok := slices.BinarySearch(refsCensusKinds[:], kind)
		if !ok {
			return fmt.Errorf("%q is not a census draw kind", kind)
		}
		live, err := strconv.ParseUint(count, 10, 64)
		if err != nil || live == 0 || !refsCensusAddress(address) {
			return errors.New("expected kind, positive live row count and dispatch:// address")
		}
		draw := &draws[index]
		if draw.live != 0 && draw.live != live {
			return fmt.Errorf("live row count changed for %s", kind)
		}
		if _, duplicate := seen[address]; duplicate {
			return errors.New("duplicate draw address")
		}
		seen[address] = struct{}{}
		draw.kind, draw.live = kind, live
		draw.addresses = append(draw.addresses, address)
		return nil
	})
	if err != nil {
		return nil, err
	}
	draws = slices.DeleteFunc(draws, func(d refsCensusDraw) bool { return d.live == 0 })
	if len(draws) == 0 {
		return nil, fmt.Errorf("%s: no draws", path)
	}
	var liveRows uint64
	for _, d := range draws {
		var overflow uint64
		liveRows, overflow = bits.Add64(liveRows, d.live, 0)
		if overflow != 0 {
			return nil, errors.New("total live row count overflows uint64")
		}
	}
	remaining := n
	for i := range draws {
		d := &draws[i]
		hi, lo := bits.Mul64(d.live, uint64(n))
		quota, remainder := bits.Div64(hi, lo, liveRows)
		d.quota, d.remainder = int(quota), remainder
		remaining -= d.quota
	}
	slices.SortStableFunc(draws, func(a, b refsCensusDraw) int { return cmp.Compare(b.remainder, a.remainder) })
	for i := range remaining {
		draws[i].quota++
	}
	return draws, nil
}

func readRefsCensusCandidates(path string) ([]refsCensusCandidate, int, error) {
	unlisted := -1
	var candidates []refsCensusCandidate
	seen := make(map[string]struct{})
	err := scanRefsCensusTSV(path, func(line int, row string) error {
		first, rest, _ := strings.Cut(row, "\t")
		if line == 1 {
			bound, err := strconv.Atoi(rest)
			if first != "# unlisted_upper_bound" || err != nil || bound < 0 {
				return errors.New("expected # unlisted_upper_bound and a nonnegative bound")
			}
			unlisted = bound
			return nil
		}
		bound, err := strconv.Atoi(first)
		if err != nil || bound < 0 || !refsCensusAddress(rest) {
			return errors.New("expected nonnegative upper bound and dispatch:// address")
		}
		if _, duplicate := seen[rest]; duplicate {
			return errors.New("duplicate candidate address")
		}
		seen[rest] = struct{}{}
		candidates = append(candidates, refsCensusCandidate{address: rest, bound: bound})
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	if unlisted < 0 {
		return nil, 0, fmt.Errorf("%s: missing unlisted upper bound", path)
	}
	slices.SortStableFunc(candidates, func(a, b refsCensusCandidate) int { return cmp.Compare(b.bound, a.bound) })
	return candidates, unlisted, nil
}

type refsCensusEdge struct {
	Node struct{ Kind string } `json:"node"`
}

func (c *refsCensusClient) get(ctx context.Context, path, query string, dst any) (int, error) {
	u := c.base.JoinPath(path)
	u.RawQuery = query
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if err := c.limiter.Wait(ctx); err != nil {
		return 0, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.CopyN(io.Discard, resp.Body, 4096)
		return resp.StatusCode, nil
	}
	if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
		var syntax *json.SyntaxError
		var shape *json.UnmarshalTypeError
		if errors.As(err, &syntax) || errors.As(err, &shape) {
			return resp.StatusCode, errors.New("invalid JSON from Dispatch")
		}
		return 0, err
	}
	return resp.StatusCode, nil
}

type refsCensusPage struct {
	Items []struct {
		Links []refsCensusEdge `json:"links"`
	} `json:"items"`
	Next json.RawMessage `json:"next"`
}

func (c *refsCensusClient) edges(ctx context.Context, address string, statuses map[string]int) ([]refsCensusEdge, int, error) {
	edges := []refsCensusEdge{}
	query := url.Values{"to": {address}, "limit": {strconv.Itoa(listPageRows)}}.Encode()
	for {
		page, status, err := c.edgePage(ctx, query, statuses)
		if err != nil {
			return nil, status, fmt.Errorf("%s: %w", address, err)
		}
		if status != http.StatusOK {
			return nil, status, nil
		}
		if page.Items == nil || page.Next == nil {
			return nil, status, fmt.Errorf("%s: the answer has no items and next", address)
		}
		for _, item := range page.Items {
			edges = append(edges, item.Links...)
		}
		var next string
		if err := json.Unmarshal(page.Next, &next); err != nil {
			return nil, status, fmt.Errorf("%s: read next: %w", address, err)
		}
		if next == "" {
			return edges, status, nil
		}
		_, query, _ = strings.Cut(next, "?")
	}
}

func (c *refsCensusClient) edgePage(ctx context.Context, query string, statuses map[string]int) (refsCensusPage, int, error) {
	for attempt := 1; ; attempt++ {
		var page refsCensusPage
		status, err := c.get(ctx, "/api/v2/references", query, &page)
		label := "transport"
		if status != 0 {
			label = strconv.Itoa(status)
		}
		if statuses != nil {
			statuses[label]++
		}
		switch {
		case status == 0 || status >= 500 && status < 600:
			if attempt < 4 && ctx.Err() == nil {
				continue
			}
			return page, status, fmt.Errorf("%s after %d attempt(s)", label, attempt)
		case err != nil:
			return page, status, err
		case status != http.StatusOK && status != http.StatusBadRequest && status != http.StatusNotFound:
			return page, status, fmt.Errorf("HTTP %d", status)
		}
		return page, status, nil
	}
}

func (c *refsCensusClient) ordinary(ctx context.Context, draws []refsCensusDraw, n int) (censusDistribution, refsCensusReport, error) {
	report := refsCensusReport{Reads: make(map[string]map[string]int, len(draws))}
	status, err := c.get(ctx, "/api/v2/me", "", &report.Reader)
	if err != nil {
		return censusDistribution{}, report, fmt.Errorf("ordinary references census incomplete: read the caller: %w", err)
	}
	if status != http.StatusOK || report.Reader.Kind == "" {
		return censusDistribution{}, report, fmt.Errorf("ordinary references census incomplete: no reader identity from /api/v2/me (HTTP %d)", status)
	}
	var available int
	for _, d := range draws {
		available += len(d.addresses)
	}
	counts := make([]int, 0, min(n, available))
	for _, draw := range draws {
		if draw.quota == 0 {
			continue
		}
		statuses := make(map[string]int)
		report.Reads[draw.kind] = statuses
		finished := 0
		for _, address := range draw.addresses {
			edges, status, err := c.edges(ctx, address, statuses)
			if err != nil {
				return censusDistribution{}, report, fmt.Errorf("ordinary references census incomplete: %s: %w", draw.kind, err)
			}
			if status != http.StatusOK {
				continue
			}
			counts = append(counts, len(edges))
			if finished++; finished == draw.quota {
				break
			}
		}
		if finished < draw.quota {
			return censusDistribution{}, report, fmt.Errorf("ordinary references census incomplete: %s draws exhausted at %d of %d targets with HTTP 200", draw.kind, finished, draw.quota)
		}
	}
	slices.Sort(counts)
	dist := censusDistributionOf(counts)
	report.Complete = true
	report.WithNoneShare = float64(dist.WithNone) / float64(dist.Members)
	return dist, report, nil
}

func (c *refsCensusClient) largest(ctx context.Context, candidates []refsCensusCandidate, unlisted int) ([]referenceCensusNode, []string, error) {
	type ranked struct {
		address string
		total   int
		node    referenceCensusNode
	}
	top := make([]ranked, 0, largestReferenceCount)
	for _, candidate := range candidates {
		if len(top) == largestReferenceCount && top[len(top)-1].total >= candidate.bound {
			break
		}
		edges, status, err := c.edges(ctx, candidate.address, nil)
		if err != nil {
			return nil, nil, fmt.Errorf("largest references census incomplete: %w", err)
		}
		if status == http.StatusBadRequest {
			return nil, nil, fmt.Errorf("largest references census incomplete: %s: HTTP 400", candidate.address)
		}
		total := len(edges)
		if total > candidate.bound {
			return nil, nil, fmt.Errorf("largest references census incomplete: %s has %d edges, above its upper bound %d", candidate.address, total, candidate.bound)
		}
		full := len(top) == largestReferenceCount
		if total == 0 || (full && total <= top[len(top)-1].total) {
			continue
		}
		byKind := make(map[string]int)
		for _, edge := range edges {
			if edge.Node.Kind == "" {
				return nil, nil, fmt.Errorf("largest references census incomplete: %s: reference edge has no far-end kind", candidate.address)
			}
			byKind[edge.Node.Kind]++
		}
		entry := ranked{address: candidate.address, total: total, node: referenceCensusNode{Edges: make([]referenceKindCount, 0, len(byKind))}}
		for _, kind := range slices.Sorted(maps.Keys(byKind)) {
			entry.node.Edges = append(entry.node.Edges, referenceKindCount{Kind: kind, Count: byKind[kind]})
		}
		if full {
			top[len(top)-1] = entry
		} else {
			top = append(top, entry)
		}
		slices.SortStableFunc(top, func(a, b ranked) int { return cmp.Compare(b.total, a.total) })
	}
	if len(top) < largestReferenceCount {
		return nil, nil, fmt.Errorf("largest references census incomplete: verified %d nodes with edges, need %d", len(top), largestReferenceCount)
	}
	if twentieth := top[len(top)-1].total; twentieth < unlisted {
		return nil, nil, fmt.Errorf("largest references census incomplete: twentieth total %d is below the unlisted upper bound %d", twentieth, unlisted)
	}
	nodes := make([]referenceCensusNode, len(top))
	addresses := make([]string, len(top))
	for i, entry := range top {
		nodes[i], addresses[i] = entry.node, entry.address
	}
	return nodes, addresses, nil
}

func writeRefsCensusJSON(path string, value any) error {
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(body, '\n'), 0o600)
}
