package main

import (
	"context"
	"fmt"
	"log"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/rolemailbox/jsstore"
	"github.com/sjawhar/envoy/topology"
)

type streamDetail struct {
	Name  string `json:"name"`
	State struct {
		Msgs  uint64 `json:"messages"`
		Bytes uint64 `json:"bytes"`
		Last  uint64 `json:"last_seq"`
	} `json:"state"`
	Config struct {
		MaxBytes int64 `json:"max_bytes"`
	} `json:"config"`
	Cluster struct {
		Leader string `json:"leader"`
	} `json:"cluster"`
}

const busyPart = 10

func check(o options) error {
	s, err := o.load()
	if err != nil {
		return err
	}
	conn, err := connect(o.urls[0], "zz-check")
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(60 * time.Second))
	if err != nil {
		return err
	}
	last := map[int]uint64{}
	fmt.Println("| server | stream | messages | bytes | part of the limit | blocks on disk | leader |")
	for i, monitor := range o.monitors {
		var about struct {
			Accounts []struct {
				Streams []streamDetail `json:"stream_detail"`
			} `json:"account_details"`
		}
		if err := get(monitor+"/jsz?accounts=true&streams=true&config=true", &about); err != nil {
			return err
		}
		for _, account := range about.Accounts {
			slices.SortFunc(account.Streams, func(a, b streamDetail) int {
				return strings.Compare(a.Name, b.Name)
			})
			for _, stream := range account.Streams {
				blocks, _ := filepath.Glob(filepath.Join(o.stores[i], "jetstream", "$G", "streams", stream.Name, "msgs", "*.blk"))
				fmt.Printf("| n%d | %s | %d | %d | %.1f%% | %d | %s |\n", i+1, stream.Name, stream.State.Msgs, stream.State.Bytes,
					100*float64(stream.State.Bytes)/float64(stream.Config.MaxBytes), len(blocks), stream.Cluster.Leader)
				for n := range topology.RoleMailStreams {
					if n.Name() == stream.Name {
						last[int(n)] = max(last[int(n)], stream.State.Last)
					}
				}
			}
		}
	}
	for n := range topology.RoleMailStreams {
		if info, err := js.StreamInfo(n.Name()); err != nil || int(info.State.Msgs) < s.PerStream {
			return fmt.Errorf("%s holds fewer than the %d messages of the seed: %+v %v", n.Name(), s.PerStream, info, err)
		}
	}
	store, ctx := jsstore.New(conn), context.Background()
	random := rand.New(rand.NewPCG(1, 2))
	for _, kind := range []string{"quiet", "busy"} {
		roles := byKind(s.Roles, kind)
		var counts, firsts, hundredths []float64
		read := 0
		for range 40 {
			r := roles[random.IntN(len(roles))]
			subjects, err := store.Subjects(ctx, mailbox(r))
			if err != nil {
				return err
			}
			var places []float64
			for _, subject := range subjects {
				if kind == "busy" && random.IntN(busyPart) != 0 {
					continue
				}
				c, err := store.Read(ctx, subject)
				if err != nil {
					return fmt.Errorf("read %s: %w", subject, err)
				}
				read++
				places = append(places, float64(c.Sequence)/float64(last[r.Stream]))
			}
			slices.Sort(places)
			counts = append(counts, float64(len(subjects)))
			firsts = append(firsts, places[0])
			at := len(places) - 1
			if kind == "busy" {
				at = min(at, pageCopies/busyPart)
			}
			hundredths = append(hundredths, places[at])
		}
		fmt.Printf("check: %s roles: 40 reads of one of %d, %d copies read back; copies for each role %.0f to %.0f; the oldest copy that was read lies at %.3f to %.3f of the stream, the last one of the first page near %.3f to %.3f\n",
			kind, len(roles), read, slices.Min(counts), slices.Max(counts), slices.Min(firsts), slices.Max(firsts), slices.Min(hundredths), slices.Max(hundredths))
	}
	log.Print("check: the store holds the seed")
	return nil
}
