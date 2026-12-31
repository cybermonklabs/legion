package rolestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/roles"
)

// GroupRead is what both stores say of a group. AskedAt is a moment before the first of them was asked. The Side is
// roles.GroupMoving where no record counts (roles.JoinGroup), also beside an error, so that nobody serves the group.
type GroupRead struct {
	roles.Group
	AskedAt time.Time
}

// GroupReader reads which side serves a group, for a program that writes no record, such as a listener. It gives
// the answer that the role service follows, and leaves a spoiled record where it lies. A process makes one and keeps
// it over every change of its connection, since the reader remembers the newest records that it has read.
type GroupReader struct {
	conn func() *nats.Conn
	seen *Seen

	mu     sync.Mutex
	on     *nats.Conn
	groups groups
}

// NewGroupReader reads on the connection that conn gives at each read. The login needs the rights to ask STREAM.INFO
// and STREAM.MSG.GET of the streams of bus.RoleGroupsBucket and bus.RoleGroupsCopyBucket.
func NewGroupReader(conn func() *nats.Conn) *GroupReader {
	return &GroupReader{conn: conn, seen: NewSeen(time.Now)}
}

// ReadGroup asks the leaders of both stores for the record under bus.RoleGroupSmall or bus.RoleGroupRest. One store
// is enough for an answer. The error says why neither store gave a record that counts, where one can hold it.
func (r *GroupReader) ReadGroup(ctx context.Context, key string) (GroupRead, error) {
	answer := GroupRead{Group: roles.Group{Side: roles.GroupMoving}, AskedAt: time.Now()}
	conn := r.conn()
	if conn == nil {
		return answer, fmt.Errorf("read %s: %w", key, nats.ErrInvalidConnection)
	}
	read, joined := r.groupsOn(conn).both(ctx, []string{key})
	if joined[key].Unread {
		return answer, fmt.Errorf("read %s: %w", key, errors.Join(read[0].records[key].why, read[1].records[key].why))
	}
	if joined[key].Group.Side != "" {
		answer.Group = joined[key].Group
	}
	return answer, nil
}

func (r *GroupReader) groupsOn(conn *nats.Conn) groups {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.on != conn {
		r.on, r.groups = conn, looksAt(conn, r.seen, unfit)
	}
	return r.groups
}

func looksAt(conn *nats.Conn, seen *Seen, unfit func(bucket string, config jetstream.StreamConfig) error) groups {
	g := groups{seen: seen}
	for i, name := range groupBuckets {
		g.stores[i] = &groupStore{name: name, unfit: unfit, open: func(ctx context.Context) (*Bucket, error) {
			bucket, err := openBucket(ctx, conn, name, nil, slog.New(slog.DiscardHandler))
			if err == nil {
				bucket.looks, bucket.ask = true, seen.groups[i].Ask
			}
			return bucket, err
		}}
	}
	return g
}
