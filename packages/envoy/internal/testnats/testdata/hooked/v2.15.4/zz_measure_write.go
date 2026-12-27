// Copyright 2019-2026 The NATS Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// Modified: measureWriteFile is nats-server v2.15.4's writeFileWithOptionalSync and
// writeAtomicallyWithTemp (server/filestore.go), with calls to the forced-order hooks added
// between their steps; measureLastSeqLocked is its lastSeqLocked (server/filestore.go), with a
// call to the hooks added after each block's per-subject load; server.patch routes each
// synchronous write of the server through measureSync.

// The forced-order state writer of nats-server v2.15.4, which server.patch calls in place of the
// server's own, the hooks of its duplicate-id window, which read fields of its own (stream.ddwin,
// v2.10.29 has none and keeps the window in the stream's config), and the last-sequence reads and
// block helpers of internal/lastseqfault, which only that package's rows call.
// packages/envoy/scripts/forced-order.sh adds it to the server package beside the shared
// ../zz_measure.go.
package server

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats-server/v2/server/ats"
)

// measureSyncDelay is a control's forcing (flake rules, section 4): with TESTNATS_SYNC_DELAY set to
// a Go duration, each synchronous write of the server waits that long before it is made, where the
// file it writes lies on a disk. A synchronous write is an fsync of a file or a directory, or a
// write to a file opened with O_SYNC; server.patch sends each of them through measureSync. Unset,
// empty or not a positive duration, nothing waits and nothing is counted.
var measureSyncDelay = func() time.Duration {
	d, err := time.ParseDuration(os.Getenv("TESTNATS_SYNC_DELAY"))
	if err != nil || d <= 0 {
		return 0
	}
	return d
}()

// The file system types that hold a file in memory, as fstatfs reports them: every other type is
// a disk's. The type of the open file decides, never its path.
const (
	measureTmpfsMagic = 0x01021994
	measureRamfsMagic = 0x858458f6
)

var measureSyncs struct {
	once    sync.Once
	mu      sync.Mutex
	delayed map[int64]uint64
	kept    map[int64]uint64
	failed  uint64
}

// measureSync waits measureSyncDelay before the synchronous write the caller makes to f, where
// fstatfs on f names a disk's file system, and counts the write by its file system's type. A file
// whose type fstatfs cannot read is counted apart and does not wait.
func measureSync(f *os.File) *os.File {
	if measureSyncDelay == 0 || f == nil {
		return f
	}
	var st syscall.Statfs_t
	err := errors.ErrUnsupported
	if rc, rerr := f.SyscallConn(); rerr == nil {
		if cerr := rc.Control(func(fd uintptr) { err = syscall.Fstatfs(int(fd), &st) }); cerr != nil {
			err = cerr
		}
	}
	measureSyncs.once.Do(measureSyncReport)
	kind := int64(st.Type)
	onDisk := err == nil && kind != measureTmpfsMagic && kind != measureRamfsMagic
	measureSyncs.mu.Lock()
	switch {
	case err != nil:
		measureSyncs.failed++
	case onDisk:
		measureSyncs.delayed[kind]++
	default:
		measureSyncs.kept[kind]++
	}
	measureSyncs.mu.Unlock()
	if onDisk {
		time.Sleep(measureSyncDelay)
	}
	return f
}

// measureSyncIf is measureSync for a write that is synchronous only when sync is set, as a write
// to a file opened with O_SYNC is.
func measureSyncIf(f *os.File, sync bool) *os.File {
	if !sync {
		return f
	}
	return measureSync(f)
}

// measureSyncReport starts the counts and, with TESTNATS_STREAM_DIR set, writes them once a second,
// when they changed, to a file of this process in that directory, named as testnats names the
// process's stream file, with .sync in place of .log. A count of the last second before the
// process ends is not written.
func measureSyncReport() {
	measureSyncs.delayed = map[int64]uint64{}
	measureSyncs.kept = map[int64]uint64{}
	dir := os.Getenv("TESTNATS_STREAM_DIR")
	if dir == "" {
		return
	}
	name := strings.NewReplacer("/", "_", ":", "_").Replace(os.Getenv("TEST_TARGET"))
	path := filepath.Join(dir, fmt.Sprintf("%s-shard%s-%d.sync", name, os.Getenv("TEST_SHARD_INDEX"), os.Getpid()))
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return
	}
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		last := ""
		for range tick.C {
			measureSyncs.mu.Lock()
			line := fmt.Sprintf("delay %s: delayed %s; not delayed %s; fstatfs failed %d",
				measureSyncDelay, measureSyncCounts(measureSyncs.delayed), measureSyncCounts(measureSyncs.kept), measureSyncs.failed)
			measureSyncs.mu.Unlock()
			if line != last {
				_, _ = fmt.Fprintf(out, "%s %s\n", time.Now().UTC().Format(time.RFC3339Nano), line)
				last = line
			}
		}
	}()
}

// measureSyncCounts lists counts by file system type, in hexadecimal, smallest type first.
func measureSyncCounts(counts map[int64]uint64) string {
	kinds := make([]int64, 0, len(counts))
	for kind := range counts {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	parts := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		parts = append(parts, fmt.Sprintf("%#x=%d", kind, counts[kind]))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, " ")
}

// measureWriteFile is v2.15.4's writeFileWithOptionalSync followed by writeAtomicallyWithTemp,
// unchanged except for the measure calls between their steps.
func (o *consumerFileStore) measureWriteFile(name string, data []byte, perm fs.FileMode) error {
	fst := o.fs
	sync := fst.syncAlways.Load() || fst.syncOnFlush.Load()
	tmp := name + ".tmp"
	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if sync {
		flags = flags | os.O_SYNC
	}
	fst.dios.acquire()
	defer fst.dios.release()
	f, err := os.OpenFile(tmp, flags, perm)
	if err != nil {
		measure(o.mev("write.openErr", data, 0, err))
		return err
	}
	if _, err := measureSyncIf(f, sync).Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	measure(o.mev("write.preRename", data, 0, nil))
	if err := os.Rename(tmp, name); err != nil {
		_ = os.Remove(tmp)
		measure(o.mev("write.renameErr", data, 0, err))
		return err
	}
	measure(o.mev("write.renamed", data, 0, nil))
	if sync && canFsyncDirectories {
		if err = syncDir(filepath.Dir(name)); err != nil {
			return err
		}
	}
	return nil
}

// measureDedupeReset reports a stream update whose duplicate window changes, past its re-arm of
// the stream's purge of remembered duplicate ids and before the store of the new window, so a
// purge that runs while the update is here measures the ids' ages against oldWindow, the window
// being replaced. The update re-arms that purge only while the stream remembers an id; the report
// comes either way, and a hold here parks the update, not the purge, which runs during the park.
// It reports nothing when the two windows are the same, since the update touches the purge only
// when they differ.
//
// It takes no lock the point's own caller holds: the update holds the stream's lock here, so the
// stream's name is the update's own (a stream is never renamed), and the server's options lock is
// the only one it takes. It does not wait for the purge the re-arm fires either, so the two
// reports can come in either order; while a hold parks the update here, both come after that
// re-arm and before the store of the new window, and with no hold the purge can run after the
// store instead.
func measureDedupeReset(mset *stream, name string, oldWindow, newWindow time.Duration, point string) {
	if MeasureHook.Load() == nil || oldWindow == newWindow {
		return
	}
	measure(&MeasureEvent{Point: point, Store: mset.srv.getOpts().StoreDir, Stream: name, Window: oldWindow, NewWindow: newWindow})
}

// measureDedupePurged reports a purge of remembered duplicate ids that has done its work, with
// the dedupe lock still held, so the window and the count it reports are the purge's own: the
// window it measured the ids' ages against (that lock is held for the whole purge, so no update
// can have stored another meanwhile) and the ids it kept. It must not take that lock again, and
// it takes no lock a stream update parked at dedupe.reset holds, so the report comes while that
// update waits.
func measureDedupePurged(mset *stream, point string) {
	if MeasureHook.Load() == nil {
		return
	}
	measure(&MeasureEvent{Point: point, Store: mset.srv.getOpts().StoreDir, Stream: mset.getCfgName(),
		Window: mset.ddwin, Remembered: len(mset.ddmap)})
}

// The points of the two reads of a subject's last sequence that server.patch sends through
// measureLastSeqLocked: the expected-last-subject-sequence check of a publish (LoadLastSeq, which
// drops the read's error), and the read of a message get by subject (LoadLastMsg's
// loadLastLocked, which returns it). A test that fails the check's read and not the get's faults
// the write without faulting any read the writer made before it.
const (
	measureLastSeqCheck = "lastseq.check"
	measureLastSeqRead  = "lastseq.read"
)

// measureLastSeqLocked is v2.15.4's lastSeqLocked with one hook added: each block's per-subject
// state it loads is reported at point (measureLastSeqLoad), and a hook that sets the event's Err
// fails that load. Lock should be held.
func (fs *fileStore) measureLastSeqLocked(subj, point string) (*msgBlock, uint64, error) {
	if fs.isClosed() || fs.lmb == nil {
		return nil, 0, ErrStoreClosed
	}

	if len(fs.blks) == 0 {
		return nil, 0, ErrStoreMsgNotFound
	}

	wc := subjectHasWildcard(subj)
	start, stop := fs.filteredBlockRange(subj, wc)
	if stop == 0 {
		return nil, 0, ErrStoreMsgNotFound
	}

	start, stop = stop, start
	for i := start; i >= stop; i-- {
		mb := fs.bim[i]
		if mb == nil {
			continue
		}
		mb.mu.Lock()
		err := mb.ensurePerSubjectInfoLoaded()
		err = measureLastSeqLoad(fs, mb, subj, err, point)
		if err != nil {
			mb.mu.Unlock()
			return nil, 0, err
		}
		mb.lsts = ats.AccessTime()

		var l uint64
		if !wc {
			if ss, ok := mb.fss.Find(stringToBytes(subj)); ok && ss != nil {
				if ss.lastNeedsUpdate {
					if err := mb.recalculateForSubj(subj, ss); err != nil {
						mb.mu.Unlock()
						return nil, 0, err
					}
				}
				l = ss.Last
			}
		}
		if l == 0 {
			var err error
			_, _, l, err = mb.filteredPendingLocked(subj, wc, atomic.LoadUint64(&mb.first.seq))
			if err != nil {
				mb.mu.Unlock()
				return nil, 0, err
			}
		}
		mb.mu.Unlock()
		if l > 0 {
			if i < start {
				go fs.updateLastBlock(subj, wc, i, mb, fs.lmb.index)
			}
			return mb, l, nil
		}
	}
	return nil, 0, nil
}

// measureLastSeqLoad reports the load of mb's per-subject state that a read of subject's last
// sequence made, with the load's error, and answers the error the event carries once the hook
// returns: the load's own, or the one a hook put in its place. Its caller holds the store's read
// lock and mb's lock, so a hook here reads nothing of the store. With no hook it answers err as
// it is.
func measureLastSeqLoad(fs *fileStore, mb *msgBlock, subject string, err error, point string) error {
	if MeasureHook.Load() == nil {
		return err
	}
	ev := &MeasureEvent{Point: point, Store: fs.fcfg.StoreDir, Stream: fs.cfg.Name, Subject: subject, Path: mb.mfn,
		Seq: uint64(mb.index), Err: err}
	if fs.srv != nil {
		ev.Server = fs.srv.Name()
	}
	measure(ev)
	return ev.Err
}

// MeasureBlockFault makes the block of stream, in account, that holds subject's newest message one
// a read must open from disk, and calls onFile with the block's file between the two: a test makes
// the file unreadable there. A block still taking writes is sealed first, as a full block is, so
// the next write goes to a new block and only reads open this one; a block with writes not yet
// synced is synced before onFile, so the store's periodic sync has no reason to open the file.
// Then the block's open file, its cached messages and its per-subject state are dropped, as an
// idle block's are when its cache expires. It answers the block's file.
func (s *Server) MeasureBlockFault(account, stream, subject string, onFile func(path string) error) (string, error) {
	fs, err := measureFileStore(s, account, stream)
	if err != nil {
		return "", err
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	info, ok := fs.psim.Find(stringToBytes(subject))
	if !ok {
		return "", fmt.Errorf("stream %s holds no message on %s: %w", stream, subject, ErrStoreMsgNotFound)
	}
	mb := fs.bim[info.lblk]
	if mb == nil {
		return "", fmt.Errorf("stream %s holds no block %d, which its index names for %s", stream, info.lblk, subject)
	}
	if mb == fs.lmb {
		if _, err := fs.newMsgBlockForWrite(); err != nil {
			return "", fmt.Errorf("seal block %d of stream %s: %w", mb.index, stream, err)
		}
	}
	mb.mu.Lock()
	defer mb.mu.Unlock()
	if mb.needSync {
		if err := mb.syncFile(); err != nil {
			return "", fmt.Errorf("sync block %d of stream %s: %w", mb.index, stream, err)
		}
		mb.needSync = false
	}
	if err := onFile(mb.mfn); err != nil {
		return "", err
	}
	mb.closeFDsLockedNoCheck()
	mb.clearCacheAndOffset()
	mb.fss = nil
	if mb.ctmr != nil {
		mb.ctmr.Stop()
		mb.ctmr = nil
	}
	return mb.mfn, nil
}

// MeasureStored is one message a server's own store holds.
type MeasureStored struct {
	Seq     uint64
	Subject string
	Header  []byte
	Data    []byte
}

// MeasureSubject is every message on subject that s's own copy of stream, in account, holds, oldest
// first: what this server stores, whichever server leads the stream. A read error ends the list and
// is answered with what was read before it.
func (s *Server) MeasureSubject(account, stream, subject string) ([]MeasureStored, error) {
	fs, err := measureFileStore(s, account, stream)
	if err != nil {
		return nil, err
	}
	var stored []MeasureStored
	var smv StoreMsg
	for start := uint64(0); ; {
		sm, seq, err := fs.LoadNextMsg(subject, false, start, &smv)
		if errors.Is(err, ErrStoreEOF) {
			return stored, nil
		}
		if err != nil {
			return stored, err
		}
		stored = append(stored, MeasureStored{Seq: seq, Subject: sm.subj, Header: slices.Clone(sm.hdr), Data: slices.Clone(sm.msg)})
		start = seq + 1
	}
}

// measureFileStore is the file store of s's own copy of stream in account.
func measureFileStore(s *Server, account, stream string) (*fileStore, error) {
	acc, err := s.LookupAccount(account)
	if err != nil {
		return nil, err
	}
	mset, err := acc.lookupStream(stream)
	if err != nil {
		return nil, err
	}
	mset.mu.RLock()
	store := mset.store
	mset.mu.RUnlock()
	fs, ok := store.(*fileStore)
	if !ok {
		return nil, fmt.Errorf("stream %s is not stored in files", stream)
	}
	return fs, nil
}
