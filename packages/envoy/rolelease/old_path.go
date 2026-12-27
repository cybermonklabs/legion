package rolelease

// RebuiltClosed is the value of the closing key dropped.rebuilt.closed: the generation that the held
// command advanced to after a recovery of the lease bucket. While the key stands, the old path is closed.
type RebuiltClosed struct {
	Generation uint64
}

type rebuiltClosedWire struct {
	Generation *uint64 `json:"generation,omitzero"`
}

// EncodeRebuiltClosed encodes the value of the closing key. It refuses a record that
// DecodeRebuiltClosed would refuse.
func EncodeRebuiltClosed(record RebuiltClosed) ([]byte, error) {
	data, err := encodeCanonical(rebuiltClosedWire{Generation: &record.Generation})
	if err != nil {
		return nil, err
	}
	if _, err := DecodeRebuiltClosed(RebuiltClosedKey, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeRebuiltClosed strictly decodes the value of the closing key.
func DecodeRebuiltClosed(key string, data []byte) (RebuiltClosed, error) {
	if _, err := keyOf(KindRebuiltClosed, key); err != nil {
		return RebuiltClosed{}, err
	}
	var wire rebuiltClosedWire
	if err := decodeStrict(KindRebuiltClosed, key, data, &wire); err != nil {
		return RebuiltClosed{}, err
	}
	c := recordCheck{kind: KindRebuiltClosed, key: key}
	record := RebuiltClosed{Generation: c.generation("generation", wire.Generation)}
	if c.err != nil {
		return RebuiltClosed{}, c.err
	}
	return record, nil
}

// OldPathRead is what an old-path writer reads before each write that can change a holder, and the
// listener before each turn: the closing key, then the key stamp, both from the leader and over one
// connection. A writer whose connection closed in between reads both again.
type OldPathRead struct {
	Closing LeaseRead
	Stamp   LeaseRead
}

// OldPath is what the two keys say of the old path. Generation is the one that the stamp names, 0 where
// no generation has begun or the stamp could not be read, which leaves the path closed.
type OldPath struct {
	Closed     bool
	Generation uint64
}

// DecideOldPath decides whether the old path is closed. It is while the closing key stands, whatever its
// value, and while the stamp moves to a generation above 1. It is open only on proof: an unconfirmed
// absence, a value that does not decode, and a stamp read that states an older position than the read of
// the closing key leave it closed, and so does a delete marker of the stamp, which shows that a generation
// had begun.
func DecideOldPath(read OldPathRead) OldPath {
	closing, stamp := read.Closing, read.Stamp
	_, stands, err := closing.held(RebuiltClosedKey)
	path := OldPath{Closed: stands || err != nil}
	value, begun, err := stamp.held(StampKey)
	position := stamp.UpTo
	if stamp.Found {
		position = stamp.Entry.UpTo
	}
	switch {
	case err != nil, position != 0 && position < closing.reflects(), !begun && stamp.Found:
		return OldPath{Closed: true}
	case !begun:
		return path
	}
	at, err := DecodeStamp(StampKey, value)
	if err != nil {
		return OldPath{Closed: true}
	}
	path.Generation = at.Generation
	path.Closed = path.Closed || at.State == GenerationMoving && at.Generation > 1
	return path
}

// DecideOpening is the step of a start that opens the old path again, from leader reads of the
// generation object, the stamp and the closing key, in that order. Only a serving object whose stamp the
// bucket holds permits it: then a key of its generation or an earlier one is purged by the sequence that
// was read, and the step is done, true, once the leader shows the key gone. A key of a later generation
// belongs to a recovery that has not ended.
func DecideOpening(object GenerationCopy, stamp KeyRead, closing LeaseRead) (*Purge, bool, error) {
	key, stands, err := closing.held(RebuiltClosedKey)
	if err != nil {
		return nil, false, err
	}
	serves := object.Body.State == GenerationServing
	if value, ok := stamp.valueUnder(StampKey); ok {
		at, err := DecodeStamp(StampKey, value)
		if err != nil {
			return nil, false, err
		}
		serves = serves && sameStamp(object, at)
	} else {
		serves = false
	}
	if !stands {
		return nil, serves, nil
	}
	closed, err := DecodeRebuiltClosed(closing.Key, key)
	if err != nil {
		return nil, false, err
	}
	if !serves || object.Body.Generation < closed.Generation {
		return nil, false, nil
	}
	return &Purge{
		Bucket: LeaseBucket, Key: closing.Key, Through: closing.Entry.Revision, Kind: WriteOldPathOpening, Class: ClassOf(WriteOldPathOpening),
	}, false, nil
}
