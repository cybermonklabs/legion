package natslayout_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	onceReady = "notifications.agent.once.ready"
	onceLast  = "notifications.agent.once.last"
)

func publishedFamilies(t *testing.T) []string {
	l, err := natslayout.Declared(natslayout.StepSession, natslayout.Inputs{})
	require.NoError(t, err)
	clients, ok := l.Account(natslayout.ClientsAccount)
	require.True(t, ok)
	var families []string
	for _, i := range clients.ServiceImports {
		if i.From == natslayout.GlobalAccount && !strings.HasPrefix(i.Subject, "$") {
			families = append(families, i.Subject)
		}
	}
	require.Contains(t, families, natslayout.SharedWakeCrossing)
	return families
}

func onceConfig(admin, writer string, families []string) string {
	var exports, imports strings.Builder
	for _, family := range families {
		fmt.Fprintf(&exports, "      { service: %q }\n", family)
		fmt.Fprintf(&imports, "      { service: { account: STORES, subject: %q } }\n", family)
	}
	return fmt.Sprintf(`accounts {
  STORES {
    jetstream: enabled
    users: [ { nkey: %q } ]
    exports: [
%s    ]
  }
  CLIENTS {
    users: [ { nkey: %q } ]
    imports: [
%s    ]
  }
}
`, admin, exports.String(), writer, imports.String())
}

type onceReader struct {
	mu    sync.Mutex
	heard map[string]int
}

func (r *onceReader) times(subject, text string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.heard[subject+"|"+text]
}

func TestAMessageOfClientsArrivesOnceBesideTodaysStores(t *testing.T) {
	t.Parallel()
	families := publishedFamilies(t)
	subjects := []string{bus.LegionWakeTopic, "notifications.legion.other"}
	for _, family := range families {
		subject := strings.ReplaceAll(strings.ReplaceAll(family, "*", "x"), ">", "x.y")
		if !slices.Contains(subjects, subject) {
			subjects = append(subjects, subject)
		}
	}
	t.Run("declared", func(t *testing.T) {
		t.Parallel()
		for subject, times := range arrivals(t, families, subjects) {
			require.Equal(t, 1, times, subject)
		}
	})
	t.Run("a-second-crossing-over-the-wake", func(t *testing.T) {
		t.Parallel()
		got := arrivals(t, append(slices.Clone(families), "notifications.legion.>"), subjects)
		for subject, times := range got {
			want := 1
			if strings.Contains(subject, " notifications.legion.") {
				want = 2
			}
			require.Equal(t, want, times, subject)
		}
	})
}

func arrivals(t *testing.T, families, subjects []string) map[string]int {
	adminSeed, adminKey := testnats.User(t)
	writerSeed, writerKey := testnats.User(t)
	cluster := testnats.StartClusterConfigWithSeed(t, 3, onceConfig(adminKey, writerKey, families), adminSeed)
	connect := func(seed string, at int) *nats.Conn {
		conn, err := testnats.AwaitConnectSeed(t, cluster.Servers[at].URL(), seed, nats.IgnoreDiscoveredServers(), nats.DontRandomize())
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		return conn
	}
	js, err := connect(adminSeed, 0).JetStream()
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Replicas: 3})
	require.NoError(t, err)
	readers := make([]*onceReader, len(cluster.Servers))
	for at := range readers {
		reader := &onceReader{heard: map[string]int{}}
		readers[at] = reader
		_, err := connect(adminSeed, at).Subscribe(">", func(m *nats.Msg) {
			reader.mu.Lock()
			defer reader.mu.Unlock()
			reader.heard[m.Subject+"|"+string(m.Data)]++
		})
		require.NoError(t, err)
	}
	heardByAll := func(subject, text string) bool {
		return !slices.ContainsFunc(readers, func(r *onceReader) bool { return r.times(subject, text) == 0 })
	}
	got := map[string]int{}
	for from := range cluster.Servers {
		writer, text := connect(writerSeed, from), fmt.Sprintf("from-%d", from)
		testwait.Eventually(t, "each reader hears the writer on server "+text, func() bool {
			require.NoError(t, writer.Publish(onceReady, []byte(text)))
			require.NoError(t, writer.Flush())
			return heardByAll(onceReady, text)
		})
		for _, subject := range append(slices.Clone(subjects), onceLast) {
			require.NoError(t, writer.Publish(subject, []byte(text)))
		}
		require.NoError(t, writer.Flush())
		testwait.Eventually(t, "each reader hears the last message "+text, func() bool { return heardByAll(onceLast, text) })
		for _, subject := range subjects {
			for at, reader := range readers {
				got[fmt.Sprintf("%s on-%d %s", text, at, subject)] = reader.times(subject, text)
			}
		}
	}
	info, err := js.StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: ">"})
	require.NoError(t, err)
	for _, subject := range subjects {
		if !bus.StreamCaptures(subject) {
			continue
		}
		stored, heard := info.State.Subjects[subject], 0
		for from := range cluster.Servers {
			heard += got[fmt.Sprintf("from-%d on-0 %s", from, subject)]
		}
		require.EqualValues(t, heard, stored, "%s: the log stored it another number of times than a reader heard it", subject)
	}
	return got
}
