package fanouttest

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// OldCachedShare is the most of a stream's old bytes on one server that its machine's file cache can hold
// when a load on filled stores starts.
const OldCachedShare = 0.01

// blockFile is one file of the messages of a stream or of a Raft log. Old is how many of its first bytes are
// older than the newest ones that stay in memory, and First the number of its first message, where asked for.
type blockFile struct {
	Number    int    `json:"number"`
	First     uint64 `json:"first,omitempty"`
	Bytes     int64  `json:"bytes"`
	Old       int64  `json:"old"`
	Cached    int64  `json:"cached"`
	OldCached int64  `json:"old_cached"`
}

type streamFiles struct {
	Blocks []blockFile `json:"blocks"`
	Raft   []blockFile `json:"raft"`
}

// blocksIn lists the block files of a store's directory, the oldest first.
func blocksIn(dir string, newest int64) ([]blockFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var blocks []blockFile
	for _, entry := range entries {
		name, isBlock := strings.CutSuffix(entry.Name(), ".blk")
		if !isBlock {
			continue
		}
		number, err := strconv.Atoi(name)
		if err != nil {
			return nil, fmt.Errorf("the block file %s of %s has no number", entry.Name(), dir)
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, blockFile{Number: number, Bytes: info.Size()})
	}
	slices.SortFunc(blocks, func(a, b blockFile) int { return a.Number - b.Number })
	page := int64(os.Getpagesize())
	for i, newer := len(blocks)-1, int64(0); i >= 0; i-- {
		newer += blocks[i].Bytes
		if blocks[i].Old = max(0, min(blocks[i].Bytes, newer-newest)); blocks[i].Old < blocks[i].Bytes {
			blocks[i].Old -= blocks[i].Old % page
		}
	}
	return blocks, nil
}

// firstNumber reads the number of a block file's first message, which stands behind the four bytes of the
// record's length.
func firstNumber(file *os.File) (uint64, error) {
	var head [12]byte
	if _, err := file.ReadAt(head[:], 0); err != nil {
		return 0, fmt.Errorf("read the first record of %s: %w", file.Name(), err)
	}
	const deleted = 1<<63 | 1<<62
	number := binary.LittleEndian.Uint64(head[4:])
	if number&deleted != 0 {
		return 0, fmt.Errorf("the first record of %s is of a deleted message", file.Name())
	}
	return number, nil
}

func eachBlock(dir string, newest int64, do func(file *os.File, b *blockFile) error) ([]blockFile, error) {
	blocks, err := blocksIn(dir, newest)
	if err != nil {
		return nil, err
	}
	kept := blocks[:0]
	for _, b := range blocks {
		file, err := os.Open(filepath.Join(dir, fmt.Sprintf("%d.blk", b.Number)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := errors.Join(do(file, &b), file.Close()); err != nil {
			return nil, err
		}
		kept = append(kept, b)
	}
	return kept, nil
}

func (m *Member) streamDirs(group map[string]string) (streams, logs map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	streams, logs = map[string]string{}, map[string]string{}
	for stream, raft := range group {
		streams[stream] = filepath.Join(m.dir, "store", "jetstream", "$G", "streams", stream, "msgs")
		logs[stream] = filepath.Join(m.dir, "store", "jetstream", systemAccount, "_js_", raft, "msgs")
	}
	return streams, logs
}

// files reads the block files of each stream, with the number of each one's first message or with how much
// of it is in the machine's file cache. The first reads a page of each file, so it puts that into the cache.
func (m *Member) files(ask memberAsk) (map[string]streamFiles, error) {
	streams, logs := m.streamDirs(ask.Groups)
	cached := func(file *os.File, b *blockFile) (err error) {
		b.Cached, b.OldCached, err = cachedBytes(file, b.Bytes, b.Old)
		return err
	}
	first := func(file *os.File, b *blockFile) (err error) {
		b.First, err = firstNumber(file)
		return err
	}
	out := map[string]streamFiles{}
	for stream, dir := range streams {
		var of streamFiles
		var err error
		if ask.Firsts {
			of.Blocks, err = eachBlock(dir, ask.Newest, first)
		} else {
			var raftErr error
			of.Blocks, err = eachBlock(dir, ask.Newest, cached)
			of.Raft, raftErr = eachBlock(logs[stream], ask.Newest, cached)
			err = errors.Join(err, raftErr)
		}
		if err != nil {
			return nil, fmt.Errorf("the store of %s: %w", stream, err)
		}
		out[stream] = of
	}
	return out, nil
}

// drop writes each stream's block files out, and drops all but the newest bytes of it from the machine's
// file cache.
func (m *Member) drop(ask memberAsk) error {
	streams, _ := m.streamDirs(ask.Groups)
	for stream, dir := range streams {
		if _, err := eachBlock(dir, ask.Newest, func(file *os.File, b *blockFile) error {
			if b.Old == 0 {
				return nil
			}
			return dropCached(file, b.Old)
		}); err != nil {
			return fmt.Errorf("the store of %s: %w", stream, err)
		}
	}
	return nil
}

// StreamCache is how much of one stream's files on one server is in its machine's file cache, in bytes. Old
// is all but the newest bytes that a filling leaves there, and Regions its parts of ENVOY_MAILBOXES.
type StreamCache struct {
	Stream          string               `json:"stream"`
	Blocks          int                  `json:"blocks"`
	Bytes           int64                `json:"bytes"`
	LargestBlock    int64                `json:"largest_block"`
	Old             int64                `json:"old"`
	OldCached       int64                `json:"old_cached"`
	OldBlocks       int                  `json:"old_blocks"`
	OldBlocksCached int                  `json:"old_blocks_cached"`
	NewCached       int64                `json:"new_cached"`
	Regions         map[FillPlace]Cached `json:"regions,omitempty"`
	RaftBlocks      int                  `json:"raft_blocks"`
	Raft            Cached               `json:"raft"`
}

// Cached is how many bytes of some files are in the file cache.
type Cached struct {
	Bytes  int64 `json:"bytes"`
	Cached int64 `json:"cached"`
}

// Share is the share of the stream's old bytes that is in the cache.
func (s StreamCache) Share() float64 {
	if s.Old == 0 {
		return 0
	}
	return float64(s.OldCached) / float64(s.Old)
}

// CacheReading is what each server's machine holds of the rig's streams in its file cache, and how long the
// reading took from At on.
type CacheReading struct {
	At      time.Time       `json:"at"`
	Seconds float64         `json:"seconds"`
	Servers [][]StreamCache `json:"servers"`
}

// OverShare names each stream of which one server's machine holds more than OldCachedShare of the old bytes
// in its file cache, or nothing.
func (c CacheReading) OverShare() string {
	var over []string
	for i, streams := range c.Servers {
		for _, s := range streams {
			if s.Share() > OldCachedShare {
				over = append(over, fmt.Sprintf("the machine of %s holds %.2f%% of the old bytes of %s in its file cache", memberName(i), 100*s.Share(), s.Stream))
			}
		}
	}
	return strings.Join(over, "; ")
}

// filesWithin is how long a member may take to go over all block files of its server.
const filesWithin = 5 * time.Minute

// ownStream is one of the rig's streams as one server has it: the name of its Raft log, and the last number
// that this server holds.
type ownStream struct {
	Group string `json:"stream_raft_group"`
	State struct {
		LastSeq uint64 `json:"last_seq"`
	} `json:"state"`
}

func (r *Rig) ownStreams(ctx context.Context) ([]map[string]ownStream, error) {
	client := &http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	servers := make([]map[string]ownStream, len(r.Monitors))
	for i, monitor := range r.Monitors {
		var has struct {
			Accounts []struct {
				Streams []struct {
					Name string `json:"name"`
					ownStream
				} `json:"stream_detail"`
			} `json:"account_details"`
		}
		if err := readJSON(ctx, client, monitor+"/jsz?acc=$G&accounts=true&streams=true&raft=true", &has); err != nil {
			return nil, fmt.Errorf("read the rig's streams on each server: %w", err)
		}
		servers[i] = map[string]ownStream{}
		for _, account := range has.Accounts {
			for _, stream := range account.Streams {
				if slices.Contains(rigStreams, stream.Name) {
					servers[i][stream.Name] = stream.ownStream
				}
			}
		}
		if len(servers[i]) != len(rigStreams) {
			return nil, fmt.Errorf("%s names %d of the rig's %d streams", memberName(i), len(servers[i]), len(rigStreams))
		}
	}
	return servers, nil
}

// heldWithin is far above the time by which the last of three servers stores what the other two have.
const heldWithin = time.Minute

// awaitHeld returns once each server holds each stream up to its number in last. A write is answered once two
// of the three have it.
func (r *Rig) awaitHeld(ctx context.Context, last map[string]uint64) error {
	ctx, stop := context.WithTimeout(ctx, heldWithin)
	defer stop()
	for {
		servers, err := r.ownStreams(ctx)
		if err != nil {
			return err
		}
		behind := ""
		for i, streams := range servers {
			for stream, want := range last {
				if has := streams[stream].State.LastSeq; has < want {
					behind = fmt.Sprintf("%s holds %s up to %d, not %d", memberName(i), stream, has, want)
				}
			}
		}
		if behind == "" {
			return nil
		}
		select {
		case <-time.After(50 * time.Millisecond):
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", behind, ctx.Err())
		}
	}
}

func (r *Rig) askFiles(ctx context.Context, what string, ask memberAsk, into func(i int) any) error {
	servers, err := r.ownStreams(ctx)
	if err != nil {
		return err
	}
	ask.For = filesWithin
	return r.askEachOf(ctx, what, func(i int) memberAsk {
		ask := ask
		ask.Groups = map[string]string{}
		for stream, own := range servers[i] {
			ask.Groups[stream] = own.Group
		}
		return ask
	}, into)
}

// firstNumbers are the numbers of the first messages of the stream's block files on each server.
func (r *Rig) firstNumbers(ctx context.Context, stream string) ([][]uint64, error) {
	files := make([]map[string]streamFiles, len(r.hosts))
	if err := r.askFiles(ctx, askFiles, memberAsk{Firsts: true}, func(i int) any { return &files[i] }); err != nil {
		return nil, err
	}
	firsts := make([][]uint64, len(files))
	for i, of := range files {
		for _, b := range of[stream].Blocks {
			firsts[i] = append(firsts[i], b.First)
		}
	}
	return firsts, nil
}

// DropCache drops all but the newest bytes of each stream from the file caches of all servers' machines at
// once.
func (r *Rig) DropCache(ctx context.Context, newest int64) error {
	return r.askFiles(ctx, askDrop, memberAsk{Newest: newest}, nil)
}

// ReadCache reads what the servers' machines hold of the streams in their file caches. filled, where there is
// one, says which part of ENVOY_MAILBOXES each block belongs to.
func (r *Rig) ReadCache(ctx context.Context, newest int64, filled *Filled) (CacheReading, error) {
	reading := CacheReading{At: time.Now(), Servers: make([][]StreamCache, len(r.hosts))}
	files := make([]map[string]streamFiles, len(r.hosts))
	if err := r.askFiles(ctx, askFiles, memberAsk{Newest: newest}, func(i int) any { return &files[i] }); err != nil {
		return reading, err
	}
	for i, of := range files {
		for _, stream := range rigStreams {
			s := StreamCache{Stream: stream, Blocks: len(of[stream].Blocks), RaftBlocks: len(of[stream].Raft)}
			for at, b := range of[stream].Blocks {
				s.Bytes, s.LargestBlock = s.Bytes+b.Bytes, max(s.LargestBlock, b.Bytes)
				s.Old, s.OldCached, s.NewCached = s.Old+b.Old, s.OldCached+b.OldCached, s.NewCached+b.Cached-b.OldCached
				if b.Old > 0 {
					s.OldBlocks++
				}
				if b.OldCached > 0 {
					s.OldBlocksCached++
				}
				if place := filled.placeOf(stream, i, at); place != "" {
					if s.Regions == nil {
						s.Regions = map[FillPlace]Cached{}
					}
					region := s.Regions[place]
					s.Regions[place] = Cached{region.Bytes + b.Bytes, region.Cached + b.Cached}
				}
			}
			for _, b := range of[stream].Raft {
				s.Raft.Bytes, s.Raft.Cached = s.Raft.Bytes+b.Bytes, s.Raft.Cached+b.Cached
			}
			reading.Servers[i] = append(reading.Servers[i], s)
		}
	}
	reading.Seconds = time.Since(reading.At).Seconds()
	return reading, nil
}

// MailboxBlocks is how large each block file of ENVOY_MAILBOXES is on one server, the oldest first, and how
// much of it is in the file cache of the server's machine.
type MailboxBlocks struct {
	At     time.Time `json:"at"`
	Server string    `json:"server"`
	Bytes  []int64   `json:"bytes,omitempty"`
	Cached []int64   `json:"cached,omitempty"`
}

// ReadMailboxBlocks reads the block files of ENVOY_MAILBOXES on server.
func (r *Rig) ReadMailboxBlocks(ctx context.Context, server string) (*MailboxBlocks, error) {
	files := make([]map[string]streamFiles, len(r.hosts))
	blocks := &MailboxBlocks{At: time.Now(), Server: server}
	if err := r.askFiles(ctx, askFiles, memberAsk{}, func(i int) any { return &files[i] }); err != nil {
		return nil, err
	}
	for i, of := range files {
		if memberName(i) != server {
			continue
		}
		for _, b := range of[native.MailboxStream].Blocks {
			blocks.Bytes, blocks.Cached = append(blocks.Bytes, b.Bytes), append(blocks.Cached, b.Cached)
		}
	}
	return blocks, nil
}
