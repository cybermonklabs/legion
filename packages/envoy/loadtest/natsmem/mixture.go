package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// mixtureSchema is the only input form the two-window run reads (-mixture).
const mixtureSchema = "natsmem-mixture/v1"

// MixtureInput is a natsmem-mixture/v1 table: synthetic source forms with captured subject
// weights, never a raw captured subject, ID, key or body. The rig reads every field the contract
// names and refuses any other, so a table that grows a field it does not know is not run under
// rules written before the field existed. Sums is kept as the table wrote it: the run recomputes
// every count it uses from Members. Provenance is the table author's diagnostic object, which the
// rig echoes in its result (MixtureResult.Input) and reads nothing in.
type MixtureInput struct {
	Schema               string          `json:"schema"`
	Status               string          `json:"status"`
	Boundaries           []string        `json:"boundaries"`
	Capture              MixtureCapture  `json:"capture"`
	Heads                MixtureHeads    `json:"heads"`
	PayloadBytes         int             `json:"payload_bytes"`
	PayloadSource        string          `json:"payload_source"`
	WindowInterpretation string          `json:"window_interpretation"`
	Members              []MixtureMember `json:"members"`
	Sums                 json.RawMessage `json:"sums"`
	Provenance           json.RawMessage `json:"provenance,omitempty"`
}

// MixtureCapture is the capture the table's weights come from. Initial is the conservative
// live-count input, Union the sum of the subject counts that weight the members, and Drift the
// messages between the two, reported apart from both.
type MixtureCapture struct {
	TarSHA256 string `json:"tar_sha256"`
	Initial   int    `json:"initial"`
	Union     int    `json:"union"`
	Drift     int    `json:"drift"`
	Subjects  int    `json:"subjects"`
}

// MixtureHeads are the capture build and the rig's base, the two heads each constructor is cited at.
type MixtureHeads struct {
	Capture string `json:"capture"`
	RigBase string `json:"rig_base"`
}

// MixtureMember is one class's source form at one window: Count messages, each built by Packet,
// whose subject and Nats-Msg-Id must come out exactly SubjectBytes and IDBytes long.
type MixtureMember struct {
	ID           string        `json:"id"`
	Class        string        `json:"class"`
	Family       string        `json:"family"`
	Label        string        `json:"label"`
	Constructor  string        `json:"constructor"`
	Formula      string        `json:"formula"`
	Count        int           `json:"count"`
	Window       string        `json:"window"`
	SubjectBytes int           `json:"subject_bytes"`
	IDBytes      int           `json:"id_bytes"`
	Packet       MixturePacket `json:"packet"`
	HeaderBound  bool          `json:"header_bound"`
	Notes        string        `json:"notes"`
}

// MixturePacket is how a member's packets are built (SourcePacketBuilder).
type MixturePacket struct {
	Envelope        string           `json:"envelope"`
	SubjectTemplate []MixtureSegment `json:"subject_template"`
	KeyTemplate     []MixtureSegment `json:"key_template"`
	SuffixTemplate  []MixtureSegment `json:"suffix_template"`
	IDForm          string           `json:"id_form"`
	KeepFor         string           `json:"keep_for"`
	BodyBytesTarget *int             `json:"body_bytes_target"`
}

// MixtureSegment is a literal, or a synthetic token of a fixed width. The one nonce token of an
// ID-bearing member is the counter that makes each of its IDs unique; every other token renders
// counter 1, so it is the same in each packet of the member.
type MixtureSegment struct {
	Kind  string `json:"kind"`
	Value string `json:"value,omitempty"`
	Type  string `json:"type,omitempty"`
	Bytes int    `json:"bytes,omitempty"`
	Nonce bool   `json:"nonce,omitempty"`
}

// readMixture reads and checks the table at path, and returns it with the SHA-256 of its bytes.
func readMixture(path string) (MixtureInput, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return MixtureInput{}, "", fmt.Errorf("read the mixture: %w", err)
	}
	digest := sha256.Sum256(data)
	input, err := parseMixture(data)
	return input, hex.EncodeToString(digest[:]), err
}

// parseMixture decodes one natsmem-mixture/v1 object, refusing unknown fields and trailing data,
// and checks it (MixtureInput.validate).
func parseMixture(data []byte) (MixtureInput, error) {
	var input MixtureInput
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return MixtureInput{}, fmt.Errorf("decode the mixture: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return MixtureInput{}, fmt.Errorf("the mixture holds more than one JSON value")
	}
	if err := input.validate(); err != nil {
		return MixtureInput{}, err
	}
	return input, nil
}

// validate refuses a table the run cannot execute exactly: another schema, an incomplete status or
// any open boundary, a duplicate member id, a count or width below 1, a member whose templates
// cannot render, and a member whose nonce cannot number every packet the run gives it at its
// width. The widths of the built packets are checked again when each is built (checkPacketWidths).
func (input MixtureInput) validate() error {
	switch {
	case input.Schema != mixtureSchema:
		return fmt.Errorf("the mixture's schema is %q, not %q", input.Schema, mixtureSchema)
	case input.Status != "complete":
		return fmt.Errorf("the mixture's status is %q, not complete", input.Status)
	case len(input.Boundaries) != 0:
		return fmt.Errorf("the mixture names %d unresolved boundaries: %s", len(input.Boundaries), strings.Join(input.Boundaries, "; "))
	case input.PayloadBytes < 1 || input.PayloadSource == "":
		return fmt.Errorf("the mixture's payload_bytes %d is below 1 or names no source", input.PayloadBytes)
	case input.WindowInterpretation == "":
		return fmt.Errorf("the mixture states no window_interpretation")
	case input.Capture.Initial < 1 || input.Capture.Union < 1 || input.Capture.Subjects < 1 || input.Capture.Drift < 0 || input.Capture.Drift != input.Capture.Initial-input.Capture.Union:
		return fmt.Errorf("the mixture's capture counts disagree: %+v", input.Capture)
	case !hexOfLength(input.Capture.TarSHA256, 64) || !hexOfLength(input.Heads.Capture, 40) || !hexOfLength(input.Heads.RigBase, 40):
		return fmt.Errorf("the mixture needs the capture's SHA-256 and both heads as full hex")
	case len(input.Provenance) != 0 && !jsonObject(input.Provenance):
		return fmt.Errorf("the mixture's provenance is not a JSON object")
	}
	windows := map[string]int{"longest": 0, "mixture": 0}
	ids := map[string]bool{}
	total, controls := 0, 0
	for _, member := range input.Members {
		if member.ID == "" || ids[member.ID] {
			return fmt.Errorf("the mixture's member id %q is empty or names two members", member.ID)
		}
		ids[member.ID] = true
		if err := member.validate(); err != nil {
			return err
		}
		if _, ok := windows[member.Window]; !ok {
			return fmt.Errorf("member %s names the window %q, neither longest nor mixture", member.ID, member.Window)
		}
		if member.Count > int(^uint(0)>>1)-total {
			return fmt.Errorf("member %s overflows the run's message count", member.ID)
		}
		total += member.Count
		windows[member.Window] += member.Count
		if member.HeaderBound {
			controls++
		}
	}
	if windows["longest"] == 0 || windows["longest"] != windows["mixture"] {
		return fmt.Errorf("both windows must carry the same complete message count: longest holds %d messages and mixture %d", windows["longest"], windows["mixture"])
	}
	if controls > (int(^uint(0)>>1)-total)/2 {
		return fmt.Errorf("the boundary-control ordinal range overflows")
	}
	// Every packet of the run, the two of each boundary control among them, takes an ordinal of
	// its own (rig.mixture), so the highest is the one each nonce must still render at its width.
	last := uint64(total + 2*controls)
	casWindows := map[string]string{}
	for _, member := range input.Members {
		for _, template := range member.Packet.templates() {
			for _, segment := range template {
				if segment.Nonce {
					if _, err := segment.render(last, false); err != nil {
						return fmt.Errorf("member %s cannot number its packets at its width: %w", member.ID, err)
					}
				}
			}
		}
		// A member the source builder cannot produce exactly stops the table here with its own
		// reason rather than at its first publish.
		msg, err := (SourcePacketBuilder{}).Build(member, 1, false, input.PayloadBytes)
		if err != nil {
			return fmt.Errorf("member %s cannot be generated exactly: %w", member.ID, err)
		}
		// A CAS chain expects its subject's previous write to be the rig's own and still stored.
		// A message of another member on that lane, or a window-2 write after the window-1
		// record could have expired, would make the expectation the rig tracks wrong.
		if casRecordOf(member) == noCASRecord {
			if casLane(msg.Subject) {
				return fmt.Errorf("member %s writes %s on a CAS record lane without its CAS writer", member.ID, msg.Subject)
			}
			continue
		}
		if window, seen := casWindows[msg.Subject]; seen && window != member.Window {
			return fmt.Errorf("member %s writes a CAS record subject that window %s writes too: give each window distinct subjects", member.ID, window)
		}
		casWindows[msg.Subject] = member.Window
	}
	return nil
}

// jsonObject reports whether raw is one JSON object.
func jsonObject(raw json.RawMessage) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && object != nil
}

// validate checks one member's own fields: its label and citation, its envelope and ID form, its
// keep and body target, and that its templates render with exactly one nonce when it bears an ID.
func (member MixtureMember) validate() error {
	p := member.Packet
	switch {
	case member.Class == "" || member.Family == "" || member.Formula == "" || !strings.Contains(member.Constructor, "::"):
		return fmt.Errorf("member %s lacks its class, family, formula or path::symbol constructor", member.ID)
	case member.Label != "observation" && member.Label != "model" && member.Label != "source_bound":
		return fmt.Errorf("member %s has the label %q", member.ID, member.Label)
	case member.Count < 1 || member.SubjectBytes < 1:
		return fmt.Errorf("member %s has a count of %d or subject_bytes of %d, below 1", member.ID, member.Count, member.SubjectBytes)
	case p.Envelope != "message" && p.Envelope != "slack" && p.Envelope != "raw_record":
		return fmt.Errorf("member %s has the envelope %q", member.ID, p.Envelope)
	case p.BodyBytesTarget != nil && *p.BodyBytesTarget < 1:
		return fmt.Errorf("member %s has a body_bytes_target below 1", member.ID)
	}
	switch p.IDForm {
	case "forward", "kept", "role_forward", "literal_template", "key_template":
		if member.IDBytes < 1 {
			return fmt.Errorf("member %s bears an ID (%s) of %d bytes", member.ID, p.IDForm, member.IDBytes)
		}
	case "none":
		if member.IDBytes != 0 || p.Envelope != "raw_record" {
			return fmt.Errorf("member %s: id_form none needs a raw_record and id_bytes 0", member.ID)
		}
	default:
		return fmt.Errorf("member %s has the id_form %q", member.ID, p.IDForm)
	}
	if p.KeepFor != "" {
		if _, ok := keepDuration(p.KeepFor); !ok {
			return fmt.Errorf("member %s has the keep_for %q, which the listener does not take", member.ID, p.KeepFor)
		}
	}
	nonces := 0
	for _, template := range p.templates() {
		for _, segment := range template {
			if _, err := segment.render(1, false); err != nil {
				return fmt.Errorf("member %s: %w", member.ID, err)
			}
			if segment.Nonce {
				nonces++
			}
		}
	}
	expectedNonces := 1
	if p.IDForm == "none" {
		expectedNonces = 0
	}
	if nonces != expectedNonces {
		return fmt.Errorf("member %s has %d nonce tokens, require %d", member.ID, nonces, expectedNonces)
	}
	if member.HeaderBound {
		// The control lengthens the nonce upstream token alone by one byte (render), so that
		// token must be the member's key's, the complete ID is one byte longer, the subject (whose
		// team, channel and thread tokens may be upstream tokens too) is unchanged, and the
		// packet must be the real Slack constructor's.
		upstream := false
		for _, segment := range p.KeyTemplate {
			upstream = upstream || segment.Nonce && segment.Type == "upstream"
		}
		if p.Envelope != "slack" || p.IDForm != "forward" || !upstream {
			return fmt.Errorf("member %s: a header-bound member is a slack forward whose key's nonce is an upstream token", member.ID)
		}
	}
	return nil
}

// templates returns the three slices without copying their segment arrays.
func (p MixturePacket) templates() [3][]MixtureSegment {
	return [3][]MixtureSegment{p.SubjectTemplate, p.KeyTemplate, p.SuffixTemplate}
}

// renderTemplate renders segments for the packet numbered ordinal, the upstream token one byte
// longer where longer.
func renderTemplate(segments []MixtureSegment, ordinal uint64, longer bool) (string, error) {
	var out strings.Builder
	for _, segment := range segments {
		value, err := segment.render(ordinal, longer)
		if err != nil {
			return "", err
		}
		out.WriteString(value)
	}
	return out.String(), nil
}

// render preserves a token's exact source width. UUIDs keep their separators/version/variant;
// hex-like tokens use a zero-padded counter. Positive decimal/sequence tokens start at
// 10^(width-1), stay canonical and refuse overflow of their int64/uint64 source type.
func (s MixtureSegment) render(ordinal uint64, longer bool) (string, error) {
	switch s.Kind {
	case "literal":
		if s.Type != "" || s.Bytes != 0 || s.Nonce {
			return "", fmt.Errorf("a literal segment carries token fields")
		}
		return s.Value, nil
	case "token":
	default:
		return "", fmt.Errorf("a segment of kind %q", s.Kind)
	}
	if s.Bytes < 1 || s.Value != "" {
		return "", fmt.Errorf("a %s token of %d bytes with a value", s.Type, s.Bytes)
	}
	n := uint64(1)
	if s.Nonce {
		n = ordinal
	}
	width := s.Bytes
	if longer && s.Nonce && s.Type == "upstream" {
		width++
	}
	switch s.Type {
	case "uuid":
		if width != 36 || n >= 1<<48 {
			return "", fmt.Errorf("a UUID token is 36 bytes and numbers below 2^48, not %d bytes numbering %d", width, n)
		}
		return fmt.Sprintf("00000000-0000-4000-8000-%012x", n), nil
	case "hex", "role", "session", "upstream":
		value := strconv.FormatUint(n, 16)
		if len(value) > width {
			return "", fmt.Errorf("counter %d needs %d hex bytes, more than the %s token's %d", n, len(value), s.Type, width)
		}
		return strings.Repeat("0", width-len(value)) + value, nil
	case "decimal", "sequence":
		if width > 20 || s.Type == "decimal" && width > 19 || n == 0 {
			return "", fmt.Errorf("%s token width %d or ordinal %d is outside its source integer type", s.Type, width, n)
		}
		base := uint64(1)
		for i := 1; i < width; i++ {
			base *= 10
		}
		if n-1 > ^uint64(0)-base {
			return "", fmt.Errorf("sequence counter overflows uint64")
		}
		number := base + n - 1
		value := strconv.FormatUint(number, 10)
		if len(value) != width || s.Type == "decimal" && number > ^uint64(0)>>1 {
			return "", fmt.Errorf("counter %d cannot fit a positive %d-byte %s in its source integer type", n, width, s.Type)
		}
		return value, nil
	}
	return "", fmt.Errorf("a token of type %q", s.Type)
}

// hexOfLength reports whether value is width hex digits.
func hexOfLength(value string, width int) bool {
	if len(value) != width {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
