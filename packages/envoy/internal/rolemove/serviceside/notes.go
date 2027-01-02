package serviceside

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/internal/roles"
)

const notesKeep = 3

var (
	noteStores = [2]string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket}
	noteKeys   = [2]string{bus.RoleGroupSmall, bus.RoleGroupRest}
)

// Notes are the two stores of the groups' records.
type Notes struct {
	request atleader.Request

	mu   sync.Mutex
	seen [2][2]uint64
}

var _ rolemove.Notes = (*Notes)(nil)

// NewNotes are the groups' records on the servers that stores is connected to. The caller closes the connection.
func NewNotes(ctx context.Context, stores *nats.Conn) (*Notes, error) {
	if err := stores.FlushWithContext(ctx); err != nil {
		return nil, fmt.Errorf("serviceside: %w", err)
	}
	return &Notes{request: atleader.On(stores)}, nil
}

// Read asks both stores at once. A leader that shows less than an earlier answer is a former one, and is asked again.
func (n *Notes) Read(ctx context.Context) rolemove.NotesRead {
	var read [2][2]rolemove.NoteRead
	var asks sync.WaitGroup
	for store := range noteStores {
		asks.Go(func() { read[store] = n.readStore(ctx, store) })
	}
	asks.Wait()
	return rolemove.NotesRead{
		Small: [2]rolemove.NoteRead{read[0][0], read[1][0]},
		Rest:  [2]rolemove.NoteRead{read[0][1], read[1][1]},
	}
}

func (n *Notes) readStore(ctx context.Context, store int) (read [2]rolemove.NoteRead) {
	prefix := "$KV." + noteStores[store] + "."
	values := newShelf(atleader.Stream{Request: n.request, Name: "KV_" + noteStores[store]}, prefix, notesKeep)
	listed, lost, err := values.catchUp(ctx, func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return values.last >= slices.Max(n.seen[store][:])
	})
	for i, key := range noteKeys {
		switch {
		case err != nil:
			read[i] = rolemove.NoteRead{State: rolemove.ReadUnknown, Answer: roles.GroupAnswer{Said: roles.GroupUnread}, Cause: err.Error()}
			if atleader.NoStream(err) {
				read[i].State = rolemove.ReadMissing
			}
			continue
		case slices.Contains(lost, prefix+key):
			read[i] = rolemove.NoteRead{
				State: rolemove.ReadUnknown, Answer: roles.GroupAnswer{Said: roles.GroupUnread},
				Cause: fmt.Sprintf("the leader of %s lists %s and cannot read it", values.from.Name, key),
			}
			continue
		}
		read[i] = noteOf(key, values.held[prefix+key])
		read[i].At = listed.Now
		n.saw(store, i, read[i].Revision)
	}
	return read
}

func (n *Notes) saw(store, group int, revision uint64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.seen[store][group] = max(n.seen[store][group], revision)
}

// noteOf judges the values of a record as the role service does (rolestore): the newest good one counts, and a record that
// was deleted is a spoiled one.
func noteOf(key string, values []atleader.Found) rolemove.NoteRead {
	read := rolemove.NoteRead{State: rolemove.ReadFound}
	if len(values) == 0 {
		return read
	}
	read.Revision = values[len(values)-1].Seq
	read.Answer.Said = roles.GroupSpoiled
	read.Cause = "none of the values is a record of a group"
	decided := false
	for _, f := range slices.Backward(values) {
		group, err := roles.DecodeGroup(key, f.Data)
		if err == nil && group.Number > read.Answer.Read.Number {
			read.Answer.Read = group
		}
		if decided {
			continue
		}
		switch {
		case deletion(f):
			decided, read.Cause = true, "the record was deleted"
		case errors.Is(err, roles.ErrNewerGroup):
			decided, read.Cause = true, err.Error()
			read.Answer.Said = roles.GroupNewer
		case err == nil:
			decided, read.Cause = true, ""
			read.Answer.Said, read.Answer.Group = roles.GroupGood, group
		}
	}
	if read.Answer.Said == roles.GroupGood && read.Answer.Group.Number < read.Answer.Read.Number {
		read.Answer.Said = roles.GroupOlder
	}
	return read
}

// Write writes one store once, over the value that write names.
func (n *Notes) Write(ctx context.Context, write rolemove.NoteWrite) rolemove.WriteResult {
	group := slices.Index(noteKeys[:], write.Group)
	if group < 0 || write.Store < 0 || write.Store >= len(noteStores) {
		return atleader.Refused(fmt.Sprintf("there is no record %q in a store %d", write.Group, write.Store))
	}
	value, err := roles.EncodeGroup(write.Group, write.Record)
	if err != nil {
		return atleader.Refused(err.Error())
	}
	subject := "$KV." + noteStores[write.Store] + "." + write.Group
	result := n.request.Write(ctx, atleader.Conditioned(&nats.Msg{Subject: subject, Data: value}, bus.LastOn{Subject: subject, Sequence: write.Revision}))
	if result.State == rolemove.WriteDone {
		n.saw(write.Store, group, result.Revision)
	}
	return result
}
