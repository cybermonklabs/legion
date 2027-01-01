//go:build natslive && unix

package slice

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (r *rig) lastBlock(member int) string {
	r.t.Helper()
	dir := filepath.Join(r.cluster.Servers[member].StoreDir(), "jetstream", "$G", "streams", bus.Stream, "msgs")
	blocks, err := filepath.Glob(filepath.Join(dir, "*.blk"))
	if err != nil || len(blocks) == 0 {
		r.t.Fatalf("the blocks of the log in %s: %v %v", dir, blocks, err)
	}
	number := func(path string) int {
		n, _ := strconv.Atoi(strings.TrimSuffix(filepath.Base(path), ".blk"))
		return n
	}
	return slices.MaxFunc(blocks, func(a, b string) int { return number(a) - number(b) })
}

// spoil overwrites each record of the block from the message at seq on, its length and its number included.
func spoil(t *testing.T, path string, seq uint64) {
	t.Helper()
	block, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(block, binary.LittleEndian.AppendUint64(nil, seq))
	if at < 4 {
		t.Fatalf("the last block holds no record of message %d", seq)
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteAt(bytes.Repeat([]byte{0xa5}, len(block)-at+4), int64(at-4)); err != nil {
		t.Fatal(err)
	}
}

// cacheEnds is how long the leader has to be left alone before it reads its block from the disk again.
const cacheEnds = 12 * time.Second

func TestADamagedBlockOfTheLeaderGivesNoNumberToTwoMessages(t *testing.T) {
	rig := newRig(t)
	var last uint64
	for i := range 8 {
		last = rig.mail(rig.foreign(), fmt.Sprint("before the damage ", i))
	}
	known := make(map[uint64]time.Time)
	for seq := uint64(1); seq <= last; seq++ {
		known[seq] = rig.storedAt(bus.Stream, seq)
	}
	lead := func() (string, time.Time, uint64) {
		info, err := rig.raw.StreamInfo(bus.Stream, nats.MaxWait(time.Second))
		if err != nil || info.Cluster == nil || info.Cluster.LeaderSince == nil {
			return "", time.Time{}, 0
		}
		return info.Cluster.Leader, *info.Cluster.LeaderSince, info.State.LastSeq
	}
	leader, since, _ := lead()
	spoil(t, rig.lastBlock(rig.cluster.Member(leader)), last-2)
	read := time.Now()
	fallen := testwait.Until(t, "the leader to load its damaged block", func() (uint64, bool) {
		if time.Since(read) > cacheEnds {
			_, _ = rig.raw.GetMsg(bus.Stream, 1, nats.MaxWait(time.Second))
			read = time.Now()
		}
		_, at, now := lead()
		if !at.IsZero() && !at.Equal(since) {
			t.Fatalf("the lead changed before the leader had loaded its damaged block")
		}
		return now, now != 0 && now < last
	})
	sent, refused := 0, 0
	for i := range 6 {
		if name, at, _ := lead(); name == leader && at.Equal(since) {
			sent++
		}
		ack, err := rig.raw.Publish("notifications.agent."+rig.foreign(), fmt.Append(nil, "after the damage ", i), nats.AckWait(time.Second))
		if err != nil {
			refused++
			continue
		}
		stored := testwait.Until(t, "the message that was just stored", func() (time.Time, bool) {
			raw, err := rig.raw.GetMsg(bus.Stream, ack.Sequence, nats.MaxWait(time.Second))
			if err != nil {
				return time.Time{}, false
			}
			return raw.Time, true
		})
		if before, stands := known[ack.Sequence]; stands && !before.Equal(stored) {
			t.Fatalf("number %d was confirmed for a message of %s and then for one of %s", ack.Sequence, before, stored)
		}
		known[ack.Sequence] = stored
	}
	t.Logf("the leader's last number fell from %d to %d under the lead of %s; %d of 6 messages were sent under it and %d refused", last, fallen, since, sent, refused)
	if sent == 0 {
		t.Fatal("no message was sent to the leader that had lost its end, so the run shows nothing")
	}
	name, at, _ := lead()
	for seq, stored := range known {
		raw := testwait.Until(t, "the answer for a number that was confirmed", func() (*nats.RawStreamMsg, bool) {
			raw, err := rig.raw.GetMsg(bus.Stream, seq, nats.MaxWait(time.Second))
			return raw, err == nil || errors.Is(err, nats.ErrMsgNotFound)
		})
		if raw != nil && !raw.Time.Equal(stored) {
			t.Errorf("under the lead of %s since %s number %d names a message of %s, and it was confirmed for one of %s", name, at, seq, raw.Time, stored)
		}
	}
}
