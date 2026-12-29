package route

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	messageIDTag = "envoy-message-id-v1"
	markerIDTag  = "envoy-marker-id-v1"
)

func messageID(m Message, eventID string) (string, native.PublicationDigest, error) {
	var msgID string
	if ids := m.Header[native.HeaderNatsMsgID]; len(ids) > 0 {
		msgID = ids[0]
	}
	sender := native.StatedSender(m.Data)
	publication, _ := native.SourcePublicationID(msgID, m.LogID, m.Seq)
	digest, err := native.ComputePublicationDigest(sender, publication, m.Subject)
	if err != nil {
		return "", digest, err
	}
	if sender != "" && publication.Kind == native.PublicationIDKindMsgID {
		return digest.String(), digest, nil
	}
	w := newIDWriter(messageIDTag)
	w.text(m.Subject)
	if eventID != "" {
		w.text(eventID)
	} else {
		w.seq(uint64(m.StoredAt))
		stored := sha256.Sum256(m.Data)
		w.raw(stored[:])
	}
	return w.sum(), digest, nil
}

func gapID(session string, gap native.FanoutGap, logID string, change uint64) string {
	w := newIDWriter(markerIDTag)
	w.text(KindGap)
	w.text(session)
	w.text(gap.Reason)
	w.seq(gap.Since)
	w.text(logID)
	w.seq(change)
	if gap.LastLostLogSeq != 0 {
		w.seq(gap.LastLostLogSeq)
	}
	return w.sum()
}

func projectRemovedID(session, project, writeID string) string {
	w := newIDWriter(markerIDTag)
	w.text(KindProjectRemoved)
	w.text(session)
	w.text(project)
	w.text(writeID)
	return w.sum()
}

type idWriter struct{ hash hash.Hash }

func newIDWriter(tag string) idWriter {
	w := idWriter{hash: sha256.New()}
	w.text(tag)
	return w
}

func (w idWriter) text(s string) {
	w.seq(uint64(len(s)))
	w.hash.Write([]byte(s))
}

func (w idWriter) raw(b []byte) {
	w.seq(uint64(len(b)))
	w.hash.Write(b)
}

func (w idWriter) seq(n uint64) {
	var encoded [8]byte
	binary.BigEndian.PutUint64(encoded[:], n)
	w.hash.Write(encoded[:])
}

func (w idWriter) sum() string {
	var out [sha256.Size]byte
	return hex.EncodeToString(w.hash.Sum(out[:0]))
}
