package rolestore_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

type readerScene struct {
	*groupScene
	conn   *nats.Conn
	reader *rolestore.GroupReader
}

func newReaderScene(t *testing.T, r *rig, records ...roles.Group) *readerScene {
	t.Helper()
	s := &readerScene{groupScene: newGroupScene(t, r)}
	for _, record := range records {
		s.writesBoth(record)
	}
	s.connects()
	s.reader = rolestore.NewGroupReader(func() *nats.Conn { return s.conn })
	return s
}

func (s *readerScene) connects() {
	s.Helper()
	s.conn = s.clientAs(s.T, s.cluster.URL(), s.rig.reader)
}

func (s *readerScene) finds(when string, want roles.Group) {
	s.Helper()
	before, stored := time.Now(), s.written()
	for _, key := range bothGroups {
		got, err := s.reader.ReadGroup(testwait.Context(s.T), key)
		if err != nil || !got.Equal(want) {
			s.Errorf("%s: %s is %+v (%v), want %+v", when, key, got.Group, err, want)
		}
		if got.AskedAt.Before(before) || got.AskedAt.After(time.Now()) {
			s.Errorf("%s: %s was asked for at %s, want a moment after %s", when, key, got.AskedAt, before)
		}
	}
	if after := s.written(); after != stored {
		s.Errorf("%s: the read wrote: the streams went from %v to %v", when, stored, after)
	}
}

func (s *readerScene) written() (last [2]uint64) {
	s.Helper()
	for i, stream := range []string{groupsStream, copyStream} {
		info, err := s.js.StreamInfo(stream)
		switch {
		case err == nil:
			last[i] = info.State.LastSeq
		case !errors.Is(err, nats.ErrStreamNotFound):
			s.Fatal(err)
		}
	}
	return last
}

func (s *readerScene) findsNothing(when string) {
	s.Helper()
	for _, key := range bothGroups {
		if got, err := s.reader.ReadGroup(testwait.Context(s.T), key); err == nil || got.Side != roles.GroupMoving {
			s.Errorf("%s: %s is %+v (%v), want an error and the side %s", when, key, got.Group, err, roles.GroupMoving)
		}
	}
}

func TestAReaderOfTheGroupsFollowsWhatTheServiceFollows(t *testing.T) {
	r := start(t)
	moving := roles.Group{Side: roles.GroupMoving}

	for _, bucket := range bothBuckets {
		stream := "KV_" + bucket
		t.Run("without a good record in "+bucket, func(t *testing.T) {
			s := newReaderScene(t, r, onListener(1), onService(2))
			s.finds("at first", onService(2))
			for _, key := range bothGroups {
				s.removesNewest(bucket, key)
			}
			s.finds("with the older record there", onService(2))
			for _, key := range bothGroups {
				for range rolestore.KeptValues {
					s.spoil(s.T, stream, key, "an error")
				}
			}
			s.finds("with a spoiled one there", onService(2))
			rolestoretest.Delete(t, r.conn, stream)
			s.finds("without the store", onService(2))
			rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[stream])
			s.finds("with an empty store", onService(2))
		})
	}

	for numbered, number := range map[string]uint64{"with a number": 2, "without a number": 0} {
		t.Run("on the next connection, records "+numbered, func(t *testing.T) {
			s := newReaderScene(t, r, onListener(number/2), onService(number))
			s.finds("at first", onService(number))
			s.conn.Close()
			s.findsNothing("on a closed connection")
			s.connects()
			s.finds("on the next one", onService(number))
			for _, bucket := range bothBuckets {
				for _, key := range bothGroups {
					s.removesNewest(bucket, key)
				}
			}
			s.connects()
			s.finds("with older records alone", moving)
			s.conn = nil
			s.findsNothing("without a connection")
		})
	}

	t.Run("with a spoiled value over each record", func(t *testing.T) {
		s := newReaderScene(t, r, onService(1))
		for _, bucket := range bothBuckets {
			for _, key := range bothGroups {
				s.spoil(s.T, "KV_"+bucket, key, "an error")
			}
		}
		s.finds("then", onService(1))
	})

	t.Run("where nobody may serve", func(t *testing.T) {
		s := newReaderScene(t, r)
		s.finds("before the first record", moving)
		for _, key := range bothGroups {
			s.writes(firstBucket, key, onListener(1))
			s.writes(copyBucket, key, onService(1))
		}
		s.finds("with two that contradict each other", moving)
	})

	t.Run("while a store is made again", func(t *testing.T) {
		s := newReaderScene(t, r, onService(1))
		s.finds("at first", onService(1))
		rolestoretest.Delete(t, r.conn, groupsStream)
		config := rolestoretest.Configs()[groupsStream]
		config.Metadata = map[string]string{topology.RoleGroupKeysMetadataKey: topology.RoleGroupKeysUnwritten}
		rolestoretest.Make(t, r.cluster, r.conn, config)
		for _, key := range bothGroups {
			s.writes(firstBucket, key, onListener(2))
		}
		s.finds("while somebody installs the first one", onService(1))
		rolestoretest.Delete(t, r.conn, copyStream)
		s.findsNothing("and without the second one")
		r.lose(t, groupsStream)
		rolestoretest.Make(t, r.cluster, r.conn, rolestoretest.Configs()[copyStream])
		s.writesBoth(onListener(2))
		s.finds("once both are there again", onListener(2))
	})
}
