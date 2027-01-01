//go:build natslive

package pace

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (p *livePlay) withTheLogApart(t *testing.T) (dirs []string) {
	t.Helper()
	p.cfg.Log = &fanouttest.RigConfig{Word: p.cfg.Word}
	for range 3 {
		dir := filepath.Join(t.TempDir(), "stores")
		member := fanouttest.NewMember(fanouttest.MemberConfig{Server: p.server, Host: testport.LoopbackIP().String(), Word: p.cfg.Word, Dir: dir})
		host := httptest.NewServer(member)
		t.Cleanup(func() {
			host.Close()
			_ = member.Stop()
		})
		p.cfg.Log.Members, dirs = append(p.cfg.Log.Members, strings.TrimPrefix(host.URL, "http://")), append(dirs, dir)
	}
	return dirs
}

func streamsThatHold(t *testing.T, dir string, text []byte) []string {
	t.Helper()
	blocks, err := filepath.Glob(filepath.Join(dir, "start*", "store", "jetstream", "$G", "streams", "*", "msgs", "*.blk"))
	if err != nil {
		t.Fatal(err)
	}
	var streams []string
	for _, block := range blocks {
		data, err := os.ReadFile(block)
		if err != nil {
			t.Fatal(err)
		}
		if stream := filepath.Base(filepath.Dir(filepath.Dir(block))); bytes.Contains(data, text) && !slices.Contains(streams, stream) {
			streams = append(streams, stream)
		}
	}
	return streams
}

func TestTheLogAndTheMailboxesStandOnServersOfTheirOwn(t *testing.T) {
	t.Parallel()
	p := newPlay(t)
	logDirs := p.withTheLogApart(t)
	p.cfg.StoreLimit = 40 << 30
	rec := p.run(t)
	text := bytes.Repeat([]byte("x"), 100)
	for _, set := range []struct {
		ofLog bool
		dirs  []string
		want  string
	}{{true, logDirs, bus.Stream}, {false, p.dirs, native.MailboxStream}} {
		for i, dir := range set.dirs {
			if got := streamsThatHold(t, dir, text); !slices.Equal(got, []string{set.want}) {
				t.Errorf("%s holds the day's message in %v, want in [%s]", fanouttest.ServerName(set.ofLog, i), got, set.want)
			}
		}
	}
	r := rec.Result
	if r.Ended != "" || r.NotPlayed || len(rec.Stored) != 1 || r.LogServers == nil {
		t.Fatalf("the run ended with %q, played nothing: %v, and stored %d copies, want its one on two sets of servers", r.Ended, r.NotPlayed, len(rec.Stored))
	}
	summary, _ := rec.Judge(runProcesses, p.cfg.Out)
	for _, s := range []*Servers{&r.Servers, r.LogServers} {
		if len(s.Versions) != 3 || !s.SyncAlways || len(s.Starts) != 3 || !s.StartsRead || len(s.Use) != 4 || len(s.DiskUse) != 3 || len(s.Members) != 3 {
			t.Errorf("%s: %+v; want the build, the settings, the starts, the use and the disks of each", s.all(), s)
		}
	}
	if l := r.LogServers.Leads; l.Server != "" || l.Play.Has(native.MailboxStream) || l.Play.Streams[bus.Stream].Leader == "" || r.Servers.Leads.Play.Has(bus.Stream) || r.Servers.Leads.Play.NotLed("n2") != "" {
		t.Errorf("who leads the log: %+v, and the rest: %+v; want each on its own servers, and n2 to lead the rest", l.Play, r.Servers.Leads.Play)
	}
	if clocks := r.Servers.Clocks; len(clocks) < 2 || len(clocks[0].Ahead) != 6 {
		t.Errorf("the clocks: %+v, want those of six machines", clocks)
	}
	for _, name := range []string{"nats-n1.log", "nats-log-n1.log", "disks.tsv.gz", "log-disks.tsv.gz"} {
		if _, err := os.Stat(filepath.Join(p.cfg.Out, name)); err != nil {
			t.Error(err)
		}
	}
	for _, want := range []string{"TWO SETS OF SERVERS", "log-n3: ", "the log's servers: ", "who led the log's stream, no server was to lead it:", "each of n1 to n3 may store 40 GiB", "each of log-n1 to log-n3 may store 1024 GiB"} {
		if !strings.Contains(summary, want) {
			t.Errorf("the summary lacks %q:\n%s", want, summary)
		}
	}
}
