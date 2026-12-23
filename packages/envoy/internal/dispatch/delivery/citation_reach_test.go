package delivery

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/citebody"
)

// TestEveryCitationIsDecidedWithinItsReachAsOverTheWholeBody is the differential of
// citationReach. citedIssues hands each path's decision the body from citationReach bytes
// before the path; before, it handed the whole body up to the path's end. Over a generated corpus
// (reachCorpus) the row holds, for every issue path the finder answers:
//
//   - authorityBefore finds the same authority over the reach as over the whole body, and over a
//     reach one byte shorter it finds another for some path of the corpus, so citationReach is the
//     least reach that keeps it;
//   - citesGitHubIssue answers the same over the reach as over the whole body;
//
// and, for every body, that citedIssues answers what the whole-body reading answers (the citations
// the paths' whole-body decisions credit, and the bare references), and reads exactly: one pass for
// each finder, the reach before each path (or the body before it, where the path stands nearer the
// start) and the path, the owner, repository and number of each path it credits, and the number of
// each bare reference.
//
// Every body is read, and in subtests of the corpus group that run beside each other: the bodies
// in shards of consecutive bodies (reachShards), and the 1 MiB body's paths in shards of
// consecutive paths (reachPathShard), beside one subtest that reads its bare references and has
// citedIssues read it whole. Once the group has ended, the 1 MiB body's whole-body reading is the
// citations its path shards credited and its bare references, and the counts the last check reads
// are summed over every shard. The corpus, the 1 MiB body's paths and citedIssues' reading of it are
// built once per test process (reachCorpusBodies, citationBigBodyPaths, citationBigBodyReading).
func TestEveryCitationIsDecidedWithinItsReachAsOverTheWholeBody(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	var counts reachCounts
	var failures atomic.Int32
	bodies := reachCorpusBodies()
	big := slices.Index(bodies, citationBigBody())
	if big < 0 {
		t.Fatal("the corpus holds no 1 MiB body")
	}
	bigPaths := citationBigBodyPaths()
	pathShards := (len(bigPaths) + reachPathShard - 1) / reachPathShard
	bigParts := make([]reachPart, pathShards)
	var bigBare []wholeBodyCitation
	var bigBareReads citebody.Reads
	t.Run("corpus", func(t *testing.T) {
		failFor := func(t *testing.T) func(format string, args ...any) {
			return func(format string, args ...any) {
				t.Helper()
				t.Errorf(format, args...)
				if failures.Add(1) >= 20 {
					t.Fatalf("stopped after %d differences", 20)
				}
			}
		}
		for _, shard := range reachShards(bodies) {
			if shard.first == big {
				continue
			}
			t.Run(fmt.Sprintf("bodies %d to %d", shard.first, shard.last), func(t *testing.T) {
				t.Parallel()
				for i := shard.first; i <= shard.last; i++ {
					checkReachOfBody(i, repo, bodies[i], &counts, failFor(t))
				}
			})
		}
		for k := range pathShards {
			first, last := k*reachPathShard, min((k+1)*reachPathShard, len(bigPaths))-1
			t.Run(fmt.Sprintf("the 1 MiB body's paths %d to %d", first, last), func(t *testing.T) {
				t.Parallel()
				bigParts[k] = checkReachOfPaths(big, bodies[big], bigPaths[first:last+1], &counts, failFor(t))
			})
		}
		t.Run("the 1 MiB body's bare references and citedIssues' reading", func(t *testing.T) {
			t.Parallel()
			bigBare, bigBareReads = bareOverTheWholeBody(repo, bodies[big])
			citationBigBodyReading()
		})
	})
	counts.bodies.Add(1)
	wantReads := citebody.Reads{Passes: 2}
	var credited []wholeBodyCitation
	for _, part := range append(bigParts, reachPart{reads: bigBareReads}) {
		addReads(&wantReads, part.reads)
		credited = append(credited, part.credited...)
	}
	reading := citationBigBodyReading()
	if want := wholeBodyURLs(append(credited, bigBare...)); !slices.Equal(reading.urls, want) {
		t.Errorf("body %d (%d bytes) cites %v within the reach and %v over the whole body: %.300q", big, len(bodies[big]), reading.urls, want, bodies[big])
	}
	if reading.reads != wantReads {
		t.Errorf("body %d: citedIssues read %+v, want %+v: the reach before each path or the body before it where that is shorter, the path, and each credited citation's parts", big, reading.reads, wantReads)
	}
	bodiesRead, paths, cut, shorterDiffers, creditedPaths, refused := counts.bodies.Load(), counts.paths.Load(), counts.cut.Load(), counts.shorterDiffers.Load(), counts.credited.Load(), counts.refused.Load()
	t.Logf("%d bodies, %d paths: %d decided over a reach that cut the body, %d of those found another authority over a reach one byte shorter; %d credited, %d refused", bodiesRead, paths, cut, shorterDiffers, creditedPaths, refused)
	if bodiesRead != int64(len(bodies)) {
		t.Errorf("the shards read %d of the corpus's %d bodies", bodiesRead, len(bodies))
	}
	if cut == 0 || shorterDiffers == 0 || creditedPaths == 0 || refused == 0 {
		t.Errorf("the corpus has %d paths the reach cuts the body before, %d whose authority a reach one byte shorter changes, %d credited and %d refused, want some of each: without them the row compares nothing at the reach's edge", cut, shorterDiffers, creditedPaths, refused)
	}
}

type reachCounts struct {
	bodies, paths, cut, shorterDiffers, credited, refused atomic.Int64
}

type reachShard struct{ first, last int }

const reachShardBytes = 32 << 10

const reachPathShard = 4096

func reachShards(bodies []string) []reachShard {
	var shards []reachShard
	first, size := 0, 0
	for i, body := range bodies {
		if i > first && size+len(body) > reachShardBytes {
			shards = append(shards, reachShard{first, i - 1})
			first, size = i, 0
		}
		size += len(body)
	}
	return append(shards, reachShard{first, len(bodies) - 1})
}

type reachPart struct {
	reads    citebody.Reads
	credited []wholeBodyCitation
}

func checkReachOfBody(i int, repo, body string, counts *reachCounts, fail func(format string, args ...any)) {
	counts.bodies.Add(1)
	var reads citebody.Reads
	got := citedIssues(repo, citebody.New(body, &reads))
	part := checkReachOfPaths(i, body, githubIssuePath.FindAllStringSubmatchIndex(body, -1), counts, fail)
	bare, bareReads := bareOverTheWholeBody(repo, body)
	if want := wholeBodyURLs(append(part.credited, bare...)); !slices.Equal(got, want) {
		fail("body %d (%d bytes) cites %v within the reach and %v over the whole body: %.300q", i, len(body), got, want, body)
	}
	wantReads := citebody.Reads{Passes: 2}
	addReads(&wantReads, part.reads)
	addReads(&wantReads, bareReads)
	if reads != wantReads {
		fail("body %d: citedIssues read %+v, want %+v: the reach before each path or the body before it where that is shorter, the path, and each credited citation's parts", i, reads, wantReads)
	}
}

func checkReachOfPaths(i int, body string, matches [][]int, counts *reachCounts, fail func(format string, args ...any)) reachPart {
	var part reachPart
	for _, match := range matches {
		counts.paths.Add(1)
		pathAt, end := match[0], match[1]
		from := max(0, pathAt-citationReach)
		addSpan(&part.reads, end-from)
		whole := authorityBefore(body[:end], pathAt)
		if within := offsetAuthority(authorityBefore(body[from:end], pathAt-from), from); within != whole {
			fail("body %d, the path at %d: authorityBefore finds %d within the reach and %d over the whole body: %.300q", i, pathAt, within, whole, body[from:end])
		}
		if from > 0 {
			counts.cut.Add(1)
			if offsetAuthority(authorityBefore(body[from+1:end], pathAt-from-1), from+1) != whole {
				counts.shorterDiffers.Add(1)
			}
		}
		citation, cites := creditedOverTheWholeBody(body, match)
		if within := citesGitHubIssue(body[from:end], pathAt-from); within != cites {
			fail("body %d, the path at %d: citesGitHubIssue answers %t within the reach and %t over the whole body: %.300q", i, pathAt, within, cites, body[from:end])
		}
		if cites {
			counts.credited.Add(1)
			addSpan(&part.reads, match[3]-match[2])
			addSpan(&part.reads, match[5]-match[4])
			addSpan(&part.reads, match[7]-match[6])
			part.credited = append(part.credited, citation)
		} else {
			counts.refused.Add(1)
		}
	}
	return part
}

var citationBigBody = sync.OnceValue(func() string {
	return strings.Repeat("/a/b/issues/1", 1<<20/13) + ",github.com/acme/widgets/issues/7"
})

var citationBigBodyPaths = sync.OnceValue(func() [][]int {
	return githubIssuePath.FindAllStringSubmatchIndex(citationBigBody(), -1)
})

type citationReading struct {
	urls  []string
	reads citebody.Reads
}

var citationBigBodyReading = sync.OnceValue(func() citationReading {
	var reads citebody.Reads
	urls := citedIssues("acme/widgets", citebody.New(citationBigBody(), &reads))
	return citationReading{urls: urls, reads: reads}
})

var reachCorpusBodies = sync.OnceValue(reachCorpus)

func offsetAuthority(at, from int) int {
	if at < 0 {
		return at
	}
	return at + from
}

type wholeBodyCitation struct {
	at  int
	url string
}

func creditedOverTheWholeBody(body string, match []int) (wholeBodyCitation, bool) {
	if !citesGitHubIssue(body[:match[1]], match[0]) {
		return wholeBodyCitation{}, false
	}
	return wholeBodyCitation{match[0], "https://github.com/" + body[match[2]:match[3]] + "/" + body[match[4]:match[5]] + "/issues/" + body[match[6]:match[7]]}, true
}

func bareOverTheWholeBody(repo, body string) ([]wholeBodyCitation, citebody.Reads) {
	var citations []wholeBodyCitation
	var reads citebody.Reads
	for _, match := range githubBareReference.FindAllStringSubmatchIndex(body, -1) {
		citations = append(citations, wholeBodyCitation{match[2], "https://github.com/" + repo + "/issues/" + body[match[2]:match[3]]})
		addSpan(&reads, match[3]-match[2])
	}
	return citations, reads
}

func wholeBodyURLs(citations []wholeBodyCitation) []string {
	slices.SortStableFunc(citations, func(a, b wholeBodyCitation) int { return cmp.Compare(a.at, b.at) })
	urls := []string{}
	for _, c := range citations {
		urls = appendUniqueByScan(urls, c.url)
	}
	return urls
}

func addSpan(reads *citebody.Reads, n int) {
	reads.Spans++
	reads.Handed += n
	reads.Longest = max(reads.Longest, n)
}

func addReads(reads *citebody.Reads, part citebody.Reads) {
	reads.Spans += part.Spans
	reads.Handed += part.Handed
	reads.Longest = max(reads.Longest, part.Longest)
}

func reachCorpus() []string {
	const path = "/acme/widgets/issues/7"
	var bodies []string
	for _, before := range []string{"", "a", " ", ",", "@", "é"} {
		for _, run := range []int{1, 10, 11, 252, 253, 254, 300} {
			host := strings.Repeat("a", max(0, run-10)) + "github.com"[max(0, 10-run):]
			for _, digits := range []int{-1, 0, 1, 252, 253, 254, 300} {
				port := ""
				if digits >= 0 {
					port = ":" + strings.Repeat("4", digits)
				}
				citation := before + host + port + path
				bodies = append(bodies, citation, strings.Repeat("~", 600)+citation, strings.Repeat("a", 600)+citation)
			}
		}
	}
	one := "github.com/acme/widgets/issues/7"
	bodies = append(bodies,
		citationBigBody(),
		strings.Repeat("a", 65536)+" "+strings.TrimSuffix(strings.Repeat(one+" ", 200), " "),
		strings.Repeat("a", 65536)+","+strings.TrimSuffix(strings.Repeat(one+",", 200), ","),
		strings.Repeat("a", 65533)+" https://github.com/acme/widgets/issues/7",
		strings.Repeat("a", 65533)+"github.com/acme/widgets/issues/7",
		"See https://github.com:"+strings.Repeat("4", 300)+"/acme/widgets/issues/7 here.",
	)
	for _, row := range citationCorpus {
		bodies = append(bodies, row.body)
	}
	alphabets := []string{"a", "1", "-", ".", "~", " ", "é", "中", "😀", "a b", "x,"}
	lengths := []int{0, 1, 5, 252, 253, 254, 505, 506, 507, 508, 700}
	separators := []string{"", " ", ",", "\n", "\t", "(", "<", "[", "é", "—", "\u00a0", "@", ":", "/", "#", "%"}
	schemes := []string{"", "https://", "http://", "HTTPS://", "//", "git+ssh://"}
	userinfos := []string{"", "", "", "user@", "a:b@"}
	hosts := []string{
		"github.com", "github.com", "GitHub.COM", "www.github.com", "evilgithub.com", "github.com.evil.test",
		"gıthub.com", "github.com.", "xn--github.com", "127.0.0.1",
		strings.Repeat("a", 242) + "github.com", strings.Repeat("a", 243) + "github.com",
	}
	ports := []string{"", "", ":443", ":", ":" + strings.Repeat("9", 252), ":" + strings.Repeat("9", 253), ":" + strings.Repeat("9", 254)}
	paths := []string{
		"/acme/widgets/issues/7", "/a/b/issues/12345", "/o.r-g/re_po/issues/9", "/acme/widgets/issues/07",
		"/acme/widgets/issues/7x", "/acme/widgets/issues/7#c", "/acme/widgets/issues/7?q=1", "/acme/widgets/pull/7",
	}
	bares := []string{"", "", " #12", " (#4567)", "#89"}
	draw := rand.New(rand.NewPCG(4904, 2026))
	pick := func(from []string) string { return from[draw.IntN(len(from))] }
	for range 2000 {
		var body strings.Builder
		for range 1 + draw.IntN(5) {
			body.WriteString(strings.Repeat(pick(alphabets), lengths[draw.IntN(len(lengths))]))
			body.WriteString(pick(separators) + pick(schemes) + pick(userinfos) + pick(hosts) + pick(ports) + pick(paths) + pick(bares))
		}
		bodies = append(bodies, body.String())
	}
	return bodies
}
