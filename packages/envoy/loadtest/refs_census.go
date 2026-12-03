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

// These are the registry kinds the route can address, in alphabetical order. The inventory
// test checks this list against refs.VisibilityKinds and the reference grammar.
var refsCensusKinds = [...]string{
	"artifact", "ask", "ask_block", "block", "comment", "comment_block", "component", "issue", "message", "message_block",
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
	Login        string   `json:"login,omitempty"`
	Owner        string   `json:"owner,omitempty"`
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

const refsCensusUsage = "usage: loadgen refs-census ordinary --draws FILE [--n 2000] --dispatch URL --token-file FILE --out FILE [--rate 2]\n" +
	"       loadgen refs-census largest --candidates FILE --dispatch URL --token-file FILE --out FILE [--rate 2]\n"

func runRefsCensus(args []string) (err error) {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(os.Stderr, refsCensusUsage)
		return nil
	}
	if len(args) == 0 || (args[0] != "ordinary" && args[0] != "largest") {
		return errors.New(strings.TrimSpace(refsCensusUsage))
	}
	mode := args[0]
	fs := flag.NewFlagSet("refs-census "+mode, flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), refsCensusUsage) }
	base := fs.String("dispatch", "", "Dispatch base URL")
	tokenFile := fs.String("token-file", "", "file holding the Dispatch bearer")
	out := fs.String("out", "", "output JSON file")
	perSecond := fs.Float64("rate", 2, "maximum requests per second, including retries")
	var input string
	var n int
	if mode == "ordinary" {
		fs.StringVar(&input, "draws", "", "ordered draws TSV")
		fs.IntVar(&n, "n", 2000, "number of targets that must answer 200")
	} else {
		fs.StringVar(&input, "candidates", "", "candidate bounds TSV")
	}
	var removed removedFlag
	removed.register(fs, "token", "-token-file")
	if err := parseArgs(fs, args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 || *base == "" || *tokenFile == "" || *out == "" || input == "" {
		return errors.New(strings.TrimSpace(refsCensusUsage))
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
	defer func() {
		if err != nil && strings.Contains(err.Error(), token) {
			err = errors.New(strings.ReplaceAll(err.Error(), token, "[redacted]"))
		}
	}()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client := refsCensusClient{
		base: endpoint, token: token, limiter: rate.NewLimiter(rate.Limit(*perSecond), 1),
		http: &http.Client{
			Timeout: 30 * time.Second,
			// Never forward the census credential to a URL supplied by a redirect.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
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
	defer file.Close()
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
	// Start with the floor of each kind's share. Give the unassigned slots to the kinds
	// with the largest fractional remainders, breaking ties by kind, so the quotas sum to n.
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

// The response carries the edge's relation (edges[].kind) and its far end (edges[].node).
// Decode only the far-end kind; the census keeps no node identities, texts or excerpts.
type refsCensusEdge struct {
	Node struct{ Kind string } `json:"node"`
}

// get returns status zero for a request or body transport failure. Redirects and other
// non-200 responses are never decoded or included in diagnostics.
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
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Allow reuse for small API refusals without reading an unbounded error body.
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

// edges makes at most four attempts at a target. The loops call it serially, so one
// request at a time is in flight, including retries and the identity read.
func (c *refsCensusClient) edges(ctx context.Context, address string, statuses map[string]int) ([]refsCensusEdge, int, error) {
	query := url.Values{"to": {address}}.Encode()
	for attempt := 1; ; attempt++ {
		var answer struct {
			Edges []refsCensusEdge `json:"edges"`
		}
		status, err := c.get(ctx, "/api/v1/references", query, &answer)
		label := "transport"
		if status != 0 {
			label = strconv.Itoa(status)
		}
		if statuses != nil {
			statuses[label]++
		}
		if status == 0 || status >= 500 && status < 600 {
			if attempt < 4 && ctx.Err() == nil {
				continue
			}
			return nil, status, fmt.Errorf("%s: %s after %d attempt(s)", address, label, attempt)
		}
		if err != nil {
			return nil, status, fmt.Errorf("%s: %w", address, err)
		}
		switch status {
		case http.StatusBadRequest, http.StatusNotFound:
			return nil, status, nil
		case http.StatusOK:
			if answer.Edges == nil {
				return nil, status, fmt.Errorf("%s: Dispatch answered without an edges array", address)
			}
			return answer.Edges, status, nil
		default:
			return nil, status, fmt.Errorf("%s: HTTP %d", address, status)
		}
	}
}

func (c *refsCensusClient) ordinary(ctx context.Context, draws []refsCensusDraw, n int) (censusDistribution, refsCensusReport, error) {
	report := refsCensusReport{Reads: make(map[string]map[string]int, len(draws))}
	status, err := c.get(ctx, "/api/v1/whoami", "", &report.Reader)
	if err != nil {
		return censusDistribution{}, report, fmt.Errorf("ordinary references census incomplete: read whoami: %w", err)
	}
	if status != http.StatusOK || report.Reader.Kind == "" {
		return censusDistribution{}, report, fmt.Errorf("ordinary references census incomplete: no reader identity from whoami (HTTP %d)", status)
	}
	var available int
	for _, d := range draws {
		available += len(d.addresses)
	}
	counts := make([]int, 0, min(n, available))
	var without int
	for _, draw := range draws {
		if draw.quota == 0 {
			continue
		}
		statuses := make(map[string]int)
		report.Reads[draw.kind] = statuses
		for _, address := range draw.addresses {
			edges, status, err := c.edges(ctx, address, statuses)
			if err != nil {
				return censusDistribution{}, report, fmt.Errorf("ordinary references census incomplete: %s: %w", draw.kind, err)
			}
			if status != http.StatusOK {
				continue
			}
			counts = append(counts, len(edges))
			if len(edges) == 0 {
				without++
			}
			if statuses["200"] == draw.quota {
				break
			}
		}
		if got := statuses["200"]; got < draw.quota {
			return censusDistribution{}, report, fmt.Errorf("ordinary references census incomplete: %s draws exhausted at %d of %d targets with HTTP 200", draw.kind, got, draw.quota)
		}
	}
	slices.Sort(counts)
	at := func(pct int) int { return counts[rankAt(pct, n)-1] }
	report.Complete = true
	report.WithNoneShare = float64(without) / float64(n)
	return censusDistribution{
		Members: n, WithNone: without, P10: at(10), P25: at(25), P50: at(50),
		P75: at(75), P90: at(90), P99: at(99), Max: counts[n-1],
	}, report, nil
}

func (c *refsCensusClient) largest(ctx context.Context, candidates []refsCensusCandidate, unlisted int) ([]referenceCensusNode, []string, error) {
	type ranked struct {
		address string
		total   int
		node    referenceCensusNode
	}
	top := make([]ranked, 0, largestReferenceCount)
	for _, candidate := range candidates {
		if len(top) == largestReferenceCount && top[len(top)-1].total >= max(candidate.bound, unlisted) {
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
			continue // the seed census expects twenty nodes with positive totals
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
		// Keep the first verified node on a tie. The bounds certify totals, not tie order.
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
