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
// call to the hooks added after each block's per-subject load. The comment before it holds that
// lastSeqLocked unchanged.

// The forced-order state writer of nats-server v2.15.4, which server.patch calls in place of the
// server's own, the hooks of its duplicate-id window, which read fields of its own (stream.ddwin,
// v2.10.29 has none and keeps the window in the stream's config), and the last-sequence reads and
// block helpers of internal/lastseqfault, which only that package's rows call.
// packages/envoy/scripts/forced-order.sh adds it to the server package beside the shared
// ../zz_measure.go.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats-server/v2/server/ats"
)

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
	if _, err := f.Write(data); err != nil {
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

// lastSeqLocked as nats-server v2.15.4 declares it (server/filestore.go), unchanged:
// forced-order.sh applies this set only to a module whose own lastSeqLocked is the same, byte for
// byte, so a cut that changes the function the hooks below copy is refused until its pull request
// ports them.
/*lastSeqLocked
func (fs *fileStore) lastSeqLocked(subj string) (*msgBlock, uint64, error) {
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

	// Walk blocks backwards.
	start, stop = stop, start
	for i := start; i >= stop; i-- {
		mb := fs.bim[i]
		if mb == nil {
			continue
		}
		mb.mu.Lock()
		if err := mb.ensurePerSubjectInfoLoaded(); err != nil {
			mb.mu.Unlock()
			return nil, 0, err
		}
		// Mark fss activity.
		mb.lsts = ats.AccessTime()

		var l uint64
		// Optimize if subject is not a wildcard.
		if !wc {
			if ss, ok := mb.fss.Find(stringToBytes(subj)); ok && ss != nil {
				// Check if we need to recalculate. We only care about the last sequence.
				if ss.lastNeedsUpdate {
					// mb is already loaded into the cache so should be fast-ish.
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
			// The last match is below lblk, since lblk isn't moved down when messages are removed.
			// We may only hold the read lock, so update in a go routine to acquire the write lock.
			if i < start {
				go fs.updateLastBlock(subj, wc, i, mb, fs.lmb.index)
			}
			return mb, l, nil
		}
	}
	return nil, 0, nil
}
lastSeqLocked*/

// measureLastSeqLocked is v2.15.4's lastSeqLocked with one hook added: each block's per-subject
// state it loads is reported at point (measureLastSeqLoad), with client, the name of the client
// whose message get made the read, "" for the check and for a read no client's get made, and a
// hook that sets the event's Err fails that load. Lock should be held.
func (fs *fileStore) measureLastSeqLocked(subj, point, client string) (*msgBlock, uint64, error) {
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
		err = measureLastSeqLoad(fs, mb, subj, client, err, point)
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
// sequence made, with the load's error and the client whose message get made the read, and
// answers the error the event carries once the hook returns: the load's own, or the one a hook put
// in its place. Its caller holds the store's read lock and mb's lock, so a hook here reads nothing
// of the store. With no hook it answers err as it is.
func measureLastSeqLoad(fs *fileStore, mb *msgBlock, subject, client string, err error, point string) error {
	if MeasureHook.Load() == nil {
		return err
	}
	ev := &MeasureEvent{Point: point, Store: fs.fcfg.StoreDir, Stream: fs.cfg.Name, Subject: subject, Path: mb.mfn,
		Seq: uint64(mb.index), Err: err, Client: client}
	if fs.srv != nil {
		ev.Server = fs.srv.Name()
	}
	measure(ev)
	return ev.Err
}

// measureLoadLastMsg is store's LoadLastMsg for a message get by subject, which server.patch calls
// in place of it at the get of the JetStream API (jsMsgGetRequest) and at the direct get
// (getDirectRequest): a file store's read of the subject's last sequence then reports, at
// lastseq.read, the name of the client whose get it serves.
func measureLoadLastMsg(store StreamStore, subject string, smv *StoreMsg, client string) (*StoreMsg, error) {
	if fs, ok := store.(*fileStore); ok {
		return fs.measureLoadLastMsg(subject, smv, client)
	}
	return store.LoadLastMsg(subject, smv)
}

// measureRequestClient is the name of the client whose direct get c delivered: the name the
// request's Nats-Request-Info header carries where it has one, and otherwise c's own where c is a
// client of this server; a get that a route, a gateway or a leafnode delivered without that header
// names no client, "".
func measureRequestClient(c *client, hdr []byte) string {
	if MeasureHook.Load() == nil {
		return ""
	}
	if raw := sliceHeader(ClientInfoHdr, hdr); len(raw) > 0 {
		var ci ClientInfo
		if json.Unmarshal(raw, &ci) == nil && ci.Name != "" {
			return ci.Name
		}
	}
	if c.kind == CLIENT {
		return c.opts.Name
	}
	return ""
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
