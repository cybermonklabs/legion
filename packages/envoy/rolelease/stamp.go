package rolelease

import (
	"regexp"
	"strings"
)

// MaxStampTokenBytes is the most bytes of a generation object token that a stamp holds.
const MaxStampTokenBytes = 64

var stampTokenPattern = regexp.MustCompile(`^[0-9A-Za-z._-]{1,64}$`)

// Stamp is the value of the key stamp, which the generation object's stamp field repeats:
// moving:<generation>:<token> while a move runs, and serving:<generation>:<token>:<nonce> once it
// ends. Token is the generation object's token that the move read; Nonce is the 128-bit random
// value, 32 lowercase hex characters, that each attempt to end a move draws.
type Stamp struct {
	State      GenerationState
	Generation uint64
	Token      string
	Nonce      string
}

// MovingStamp is the stamp moving:<generation>:<token>.
func MovingStamp(generation uint64, token string) Stamp {
	return Stamp{State: GenerationMoving, Generation: generation, Token: token}
}

// ServingStamp is the stamp serving:<generation>:<token>:<nonce>.
func ServingStamp(generation uint64, token, nonce string) Stamp {
	return Stamp{State: GenerationServing, Generation: generation, Token: token, Nonce: nonce}
}

// String returns the stamp's text, the form that the generation object's stamp field holds.
func (s Stamp) String() string {
	text := string(s.State) + ":" + generationToken(s.Generation) + ":" + s.Token
	if s.State == GenerationServing {
		text += ":" + s.Nonce
	}
	return text
}

// ParseStamp reads a stamp's text strictly, refusing every other form with a *DecodeError of
// KindStamp.
func ParseStamp(text string) (Stamp, error) {
	parts := strings.Split(text, ":")
	if len(parts) < 3 {
		return Stamp{}, malformed(KindStamp, StampKey, "%q is not <state>:<generation>:<token>", text)
	}
	generation, err := parseGenerationToken(KindStamp, StampKey, parts[1])
	if err != nil {
		return Stamp{}, err
	}
	s := Stamp{State: GenerationState(parts[0]), Generation: generation, Token: parts[2]}
	switch {
	case s.State == GenerationMoving && len(parts) == 3:
	case s.State == GenerationServing && len(parts) == 4:
		s.Nonce = parts[3]
	default:
		return Stamp{}, malformed(KindStamp, StampKey, "%q is neither moving:<generation>:<token> nor serving:<generation>:<token>:<nonce>", text)
	}
	if err := s.check(); err != nil {
		return Stamp{}, err
	}
	return s, nil
}

func (s Stamp) check() error {
	if s.Generation == 0 || s.Generation > MaxCounter {
		return malformed(KindStamp, StampKey, "generation %d is not from 1 to 2^53-1", s.Generation)
	}
	if !stampTokenPattern.MatchString(s.Token) {
		return malformed(KindStamp, StampKey, "the token %q is not 1 to %d letters, digits, '.', '_' or '-'", s.Token, MaxStampTokenBytes)
	}
	switch s.State {
	case GenerationMoving:
		if s.Nonce != "" {
			return malformed(KindStamp, StampKey, "a moving stamp holds a nonce")
		}
	case GenerationServing:
		if !isNonce(s.Nonce) {
			return malformed(KindStamp, StampKey, "the nonce %q is not 32 lowercase hex characters", s.Nonce)
		}
	default:
		return malformed(KindStamp, StampKey, "the state %q is neither moving nor serving", s.State)
	}
	return nil
}

// EncodeStamp encodes a stamp as the JSON string of its text.
func EncodeStamp(s Stamp) ([]byte, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	value, err := encodeCanonical(s.String())
	if err != nil {
		return nil, malformed(KindStamp, StampKey, "%w", err)
	}
	return value, nil
}

// DecodeStamp strictly decodes the value of the key stamp.
func DecodeStamp(key string, value []byte) (Stamp, error) {
	if key != StampKey {
		return Stamp{}, malformed(KindStamp, key, "the key is not %q", StampKey)
	}
	var text string
	if err := decodeRecord(KindStamp, key, value, &text); err != nil {
		return Stamp{}, err
	}
	return ParseStamp(text)
}

// Probe is the value of the key probe, the empty JSON object: the start uses only the acknowledged
// sequence of its put.
type Probe struct{}

// DecodeProbe strictly decodes the value of the key probe, refusing any member and any value that
// is not the empty JSON object.
func DecodeProbe(key string, value []byte) (Probe, error) {
	if key != ProbeKey {
		return Probe{}, malformed(KindProbe, key, "the key is not %q", ProbeKey)
	}
	var p Probe
	if err := decodeStrict(KindProbe, key, value, &p); err != nil {
		return Probe{}, err
	}
	return p, nil
}

// Complete is the value of complete.<generation>: a move's copy into Generation ended, and it
// copied from From, the highest earlier complete generation, or 0.
type Complete struct {
	Generation uint64 `json:"generation"`
	From       uint64 `json:"from"`
}

func (c Complete) check(key string) error {
	if c.Generation == 0 || c.Generation > MaxCounter {
		return malformed(KindComplete, key, "generation %d is not from 1 to 2^53-1", c.Generation)
	}
	if c.From >= c.Generation {
		return malformed(KindComplete, key, "from %d is not below generation %d", c.From, c.Generation)
	}
	return nil
}

// EncodeComplete encodes the value of complete.<generation>.
func EncodeComplete(c Complete) ([]byte, error) {
	key, err := CompleteKey(c.Generation)
	if err != nil {
		return nil, malformed(KindComplete, "", "the value names no complete key: %w", err)
	}
	if err := c.check(key); err != nil {
		return nil, err
	}
	value, err := encodeCanonical(c)
	if err != nil {
		return nil, malformed(KindComplete, key, "%w", err)
	}
	return value, nil
}

// DecodeComplete strictly decodes the value of complete.<generation>, whose generation must be
// its key's.
func DecodeComplete(key string, value []byte) (Complete, error) {
	info, err := ParseKey(key)
	if err != nil {
		return Complete{}, err
	}
	if info.Kind != KindComplete {
		return Complete{}, malformed(KindComplete, key, "the key is a %s key, not a complete key", info.Kind)
	}
	var c Complete
	if err := decodeRecord(KindComplete, key, value, &c); err != nil {
		return Complete{}, err
	}
	if c.Generation != info.Generation {
		return Complete{}, malformed(KindComplete, key, "the value names generation %d", c.Generation)
	}
	if err := c.check(key); err != nil {
		return Complete{}, err
	}
	return c, nil
}
