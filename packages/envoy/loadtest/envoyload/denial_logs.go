package envoyload

// denial_logs.go reads the NATS servers' own error logs into server denial records: the D of the
// API cut relations (COUNTERS.md, "One response, one cut") and the denial evidence of H9. A denied
// publish, a denied API request among them, has no JetStream JSON reply (internal/bus/stored.go,
// requestConfirmed), so no subscriber observes it. nats-server v2.15.3 sends the client its protocol
// refusal and writes one line with the connection's own identity (server/client.go:
// pubPermissionViolation, replySubjectViolation, subPermissionViolation, format and Errorf, with
// the identity processConnect gives the connection):
//
//	[29] 2026/12/09 23:45:42.971419 [ERR] 127.0.0.1:59524 - cid:62 - "capture-denied" - "ENVOY/user:capture-denied" - Publish Violation - Subject "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
//
// Each server writes one log file (nats-server -l), which it opens for appending, so a restarted
// server goes on writing the same file after a new start banner. The collector reads that file as
// ordered parts, each with its offset and SHA-256 (OutputPart); CollectServerDenials puts the parts
// back together, and a denial is the line at one byte offset of one server's file, in the
// server-process generation whose start banner comes before it. A connection id is one process's
// counter, so the same cid names other connections after a restart and on another server; reading
// the same span twice reads each of its lines once; two identical lines at two offsets are two
// refusals. AttributeDenials gives each denial its program generation by its NATS user: each
// generation of each measured program has a user of its own (auth.go), so a connection that lived
// too short for any /connz read is still its own.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ErrDenialEvidenceIncomplete is wrapped by every error that leaves the denial comparison
// incomplete: a server with no log part, a part missing, changed or collected twice with other
// bytes, an offset gap, a log that does not open with its server's start or does not reach its end,
// a denial line that does not read, a denial whose NATS user no program generation holds, and a
// protocol refusal the logs have no line for. Such evidence is never counted as it stands.
var ErrDenialEvidenceIncomplete = errors.New("the server denial evidence is incomplete")

func incompleteDenials(format string, args ...any) error {
	return fmt.Errorf("envoyload: %s: %w", fmt.Sprintf(format, args...), ErrDenialEvidenceIncomplete)
}

// ServerLogPart is one span of a server's log file as the collector read it. Server is the
// server's identity, the server_name its start banner gives (nats-0); OutputPart is the part's
// manifest entry: its index among the server's parts from 0, the file offset of its first byte, its
// length, the object it is stored as and the SHA-256 the collector recorded when it read it. Data
// is the part's bytes. EOF marks the part the collector's terminal read ended at the file's end,
// after the server's process exited and flushed it.
type ServerLogPart struct {
	Server string
	OutputPart
	Data []byte
	EOF  bool
}

// ServerGeneration is one nats-server process a server's log holds: its ordinal in the file, from
// 0; the offset of its "Starting nats-server" line; the pid its lines carry; and the Name and ID of
// its start banner, ID being the server id of this process, which INFO's server_id and /connz's
// server_id give its clients.
type ServerGeneration struct {
	Server     string
	Generation int
	Offset     int64
	PID        int
	Name       string
	ID         string
}

// DenialKind is what a server denied: a publish to a subject, a publish with a reply subject, or a
// subscription.
type DenialKind string

const (
	DenialPublish   DenialKind = "publish"
	DenialReply     DenialKind = "reply"
	DenialSubscribe DenialKind = "subscribe"
)

// DenialKey names one denial: the byte offset of its line in a server's log file, in the server
// process generation that wrote it. It is the only key collection deduplicates by.
type DenialKey struct {
	Server     string
	Generation int
	Offset     int64
}

// ServerDenial is one denial line of a server's log, with its provenance: ServerID is its
// generation's server id and Part the index of the log part holding the line's first byte. At is
// the line's own time, read as UTC (the harness's servers run in UTC containers; the spike's
// lines fall inside their connections' /connz start and stop). Address, ConnID and Client are the
// connection as the server labels it (Client is v<version>:<lang>:<name> for a client library,
// the name alone for a client that sends neither, as spike/raw-request.py), and Name the name in
// that label. Account, UserKind and User are its authentication (UserKind user, nkey, jwt or
// token). Subject is the denied subject; Queue and SID are a denied subscription's. Line is the raw
// line without its newline.
type ServerDenial struct {
	DenialKey
	ServerID string
	Part     int
	At       time.Time
	Address  string
	ConnID   uint64
	Client   string
	Name     string
	Account  string
	UserKind string
	User     string
	Kind     DenialKind
	Subject  string
	Queue    string
	SID      string
	Line     string
}

// ServerDenials are the generations and denials of the collected logs, by server name and then
// by offset.
type ServerDenials struct {
	Generations []ServerGeneration
	Denials     []ServerDenial
}

// serverLogLine is a line of nats-server's log file with its pid and microsecond time.
var serverLogLine = regexp.MustCompile(`^\[(\d+)\] (\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}\.\d{6}) \[([A-Z]+)\] (.*)$`)

// serverLogTime is the layout of a log line's time.
const serverLogTime = "2006/01/02 15:04:05.000000"

// The messages of a denial line, after the connection's label.
const (
	publishViolation   = "Publish Violation - Subject "
	replyViolation     = "Publish Violation - Reply "
	subscribeViolation = "Subscription Violation - Subject "
)

// CollectServerDenials puts each named server's log parts back into its file and reads its
// generations and denials. Every server in servers needs parts; a part of a server not named is an
// error. A server's parts must be its file from byte 0 to the end its EOF part reached: numbered
// from 0 with none missing, each holding the bytes and the SHA-256 its manifest says, and each
// beginning at or before the end of the parts before it, where the bytes they share agree. A part
// collected twice, or a span read again, therefore adds each line once. The file must open with
// nats-server's start, and each banner Name must be the server's own. Every denial line must read.
// Any of these failures returns no denials and an error wrapping ErrDenialEvidenceIncomplete that
// names each reason.
func CollectServerDenials(servers []string, parts []ServerLogPart) (ServerDenials, error) {
	byServer := make(map[string][]ServerLogPart, len(servers))
	for _, server := range servers {
		byServer[server] = nil
	}
	var problems []error
	for _, p := range parts {
		if _, ok := byServer[p.Server]; !ok {
			problems = append(problems, incompleteDenials("a log part of server %q, which the comparison does not name", p.Server))
			continue
		}
		byServer[p.Server] = append(byServer[p.Server], p)
	}
	var out ServerDenials
	for _, server := range slices.Sorted(maps.Keys(byServer)) {
		log, spans, err := assembleServerLog(server, byServer[server])
		if err != nil {
			problems = append(problems, err)
			continue
		}
		generations, denials, err := readServerLog(server, log, spans)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		out.Generations = append(out.Generations, generations...)
		out.Denials = append(out.Denials, denials...)
	}
	if len(problems) > 0 {
		return ServerDenials{}, errors.Join(problems...)
	}
	return out, nil
}

// logSpan is the bytes one part holds of its server's file.
type logSpan struct {
	index       int
	offset, end int64
}

// assembleServerLog checks one server's parts and returns its file and each part's span.
func assembleServerLog(server string, parts []ServerLogPart) ([]byte, []logSpan, error) {
	if len(parts) == 0 {
		return nil, nil, incompleteDenials("server %s: its log has no part", server)
	}
	var problems []error
	for _, p := range parts {
		if int64(len(p.Data)) != p.Length {
			problems = append(problems, incompleteDenials("server %s: part %d holds %d bytes, its manifest says %d", server, p.Index, len(p.Data), p.Length))
		} else if sum := sha256Hex(p.Data); sum != p.SHA256 {
			problems = append(problems, incompleteDenials("server %s: part %d has SHA-256 %s, its manifest says %s", server, p.Index, sum, p.SHA256))
		}
	}
	if len(problems) > 0 {
		return nil, nil, errors.Join(problems...)
	}
	sorted := slices.Clone(parts)
	slices.SortStableFunc(sorted, func(a, b ServerLogPart) int { return cmp.Compare(a.Index, b.Index) })
	var unique []ServerLogPart
	for _, p := range sorted {
		if n := len(unique); n > 0 && unique[n-1].Index == p.Index {
			q := unique[n-1]
			if q.Offset != p.Offset || q.SHA256 != p.SHA256 {
				return nil, nil, incompleteDenials("server %s: part %d was collected twice with other bytes (offset %d, SHA-256 %s; then offset %d, SHA-256 %s)", server, p.Index, q.Offset, q.SHA256, p.Offset, p.SHA256)
			}
			unique[n-1].EOF = q.EOF || p.EOF
			continue
		}
		unique = append(unique, p)
	}
	var log []byte
	var spans []logSpan
	eofIndex, eofEnd := -1, int64(-1)
	for i, p := range unique {
		if p.Index != i {
			return nil, nil, incompleteDenials("server %s: part %d is missing", server, i)
		}
		have, end := int64(len(log)), p.Offset+p.Length
		switch {
		case p.Offset < 0 || p.Offset > have:
			return nil, nil, incompleteDenials("server %s: an offset gap: part %d begins at byte %d, and the parts before it end at byte %d", server, p.Index, p.Offset, have)
		case p.Offset < have:
			shared := min(have, end) - p.Offset
			if !bytes.Equal(log[p.Offset:p.Offset+shared], p.Data[:shared]) {
				return nil, nil, incompleteDenials("server %s: part %d holds bytes %d to %d otherwise than the parts before it", server, p.Index, p.Offset, p.Offset+shared)
			}
			log = append(log, p.Data[shared:]...)
		default:
			log = append(log, p.Data...)
		}
		if eofEnd >= 0 && end > eofEnd {
			return nil, nil, incompleteDenials("server %s: part %d holds bytes past the log's end, which part %d reached at byte %d", server, p.Index, eofIndex, eofEnd)
		}
		if p.EOF {
			if eofEnd >= 0 && end != eofEnd {
				return nil, nil, incompleteDenials("server %s: part %d reached the log's end at byte %d, part %d at byte %d", server, eofIndex, eofEnd, p.Index, end)
			}
			eofIndex, eofEnd = p.Index, end
		}
		spans = append(spans, logSpan{index: p.Index, offset: p.Offset, end: end})
	}
	switch {
	case eofIndex < 0:
		return nil, nil, incompleteDenials("server %s: no part reached the log's end; the last, part %d, ends at byte %d", server, len(unique)-1, len(log))
	case eofEnd != int64(len(log)):
		return nil, nil, incompleteDenials("server %s: part %d reached the log's end at byte %d, yet the parts hold %d bytes", server, eofIndex, eofEnd, len(log))
	case len(log) > 0 && log[len(log)-1] != '\n':
		return nil, nil, incompleteDenials("server %s: the log ends inside a line, at byte %d", server, len(log))
	}
	return log, spans, nil
}

// readServerLog reads one server's file into its generations and denials.
func readServerLog(server string, log []byte, spans []logSpan) ([]ServerGeneration, []ServerDenial, error) {
	var generations []ServerGeneration
	var denials []ServerDenial
	// banner is whether the lines just read are a start banner's, the indented lines that follow
	// "Starting nats-server".
	banner := false
	for start := 0; start < len(log); {
		end := start + bytes.IndexByte(log[start:], '\n')
		offset, line := int64(start), string(log[start:end])
		start = end + 1
		m := serverLogLine.FindStringSubmatch(line)
		message := ""
		if m != nil {
			message = m[4]
		}
		if message == "Starting nats-server" {
			pid, _ := strconv.Atoi(m[1])
			generations = append(generations, ServerGeneration{Server: server, Generation: len(generations), Offset: offset, PID: pid})
			banner = true
			continue
		}
		if len(generations) == 0 {
			return nil, nil, incompleteDenials("server %s: the log does not open with nats-server's start; its first line is %q", server, line)
		}
		g := &generations[len(generations)-1]
		if field, ok := strings.CutPrefix(message, "  "); ok && banner {
			name, value, _ := strings.Cut(field, ":")
			switch value = strings.TrimSpace(value); strings.TrimSpace(name) {
			case "Name":
				if value != server {
					return nil, nil, incompleteDenials("server %s: the start at byte %d is server %s's", server, g.Offset, value)
				}
				g.Name = value
			case "ID":
				g.ID = value
			}
			continue
		}
		banner = false
		if !strings.Contains(line, " - "+publishViolation) && !strings.Contains(line, " - "+replyViolation) && !strings.Contains(line, " - "+subscribeViolation) {
			continue
		}
		if m == nil {
			return nil, nil, incompleteDenials("server %s: the denial line at byte %d has no pid, time and level: %q", server, offset, line)
		}
		d, err := parseDenialMessage(message)
		if err != nil {
			return nil, nil, incompleteDenials("server %s: the denial line at byte %d does not read (%v): %q", server, offset, err, line)
		}
		at, err := time.ParseInLocation(serverLogTime, m[2], time.UTC)
		if err != nil {
			return nil, nil, incompleteDenials("server %s: the denial line at byte %d has the time %q: %v", server, offset, m[2], err)
		}
		d.DenialKey = DenialKey{Server: server, Generation: g.Generation, Offset: offset}
		d.ServerID, d.At, d.Line = g.ID, at, line
		for _, span := range spans {
			if span.offset <= offset && offset < span.end {
				d.Part = span.index
				break
			}
		}
		denials = append(denials, d)
	}
	if len(generations) == 0 {
		return nil, nil, incompleteDenials("server %s: the log holds no nats-server start", server)
	}
	return generations, denials, nil
}

// parseDenialMessage reads a denial line's message: the connection's label as format writes it,
// `<address> - cid:<id>[ - "<client>"][ - "<account>/<kind>:<user>"]`, then the violation.
func parseDenialMessage(message string) (ServerDenial, error) {
	var d ServerDenial
	address, rest, ok := strings.Cut(message, " - ")
	if !ok || address == "" {
		return d, errors.New("no connection address")
	}
	d.Address = address
	id, rest, ok := strings.Cut(rest, " - ")
	if !ok {
		return d, errors.New("no connection id")
	}
	kind, number, _ := strings.Cut(id, ":")
	if kind != "cid" && kind != "wid" {
		return d, fmt.Errorf("the connection %q is no client's", id)
	}
	var err error
	if d.ConnID, err = strconv.ParseUint(number, 10, 64); err != nil {
		return d, fmt.Errorf("the connection id %q: %w", id, err)
	}
	var labels []string
	for strings.HasPrefix(rest, `"`) {
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return d, fmt.Errorf("a connection label: %w", err)
		}
		label, _ := strconv.Unquote(quoted)
		labels = append(labels, label)
		if rest, ok = strings.CutPrefix(rest[len(quoted):], " - "); !ok {
			return d, fmt.Errorf("nothing follows the label %s", quoted)
		}
	}
	switch {
	case len(labels) == 2:
		d.Client = labels[0]
		if d.Account, d.UserKind, d.User, ok = splitAuthLabel(labels[1]); !ok {
			return d, fmt.Errorf("%q is no account and user", labels[1])
		}
	case len(labels) == 1:
		if d.Account, d.UserKind, d.User, ok = splitAuthLabel(labels[0]); !ok {
			d.Client = labels[0]
		}
	case len(labels) > 2:
		return d, fmt.Errorf("%d connection labels", len(labels))
	}
	d.Name = connectionName(d.Client)
	switch {
	case strings.HasPrefix(rest, publishViolation):
		d.Kind, rest = DenialPublish, rest[len(publishViolation):]
	case strings.HasPrefix(rest, replyViolation):
		d.Kind, rest = DenialReply, rest[len(replyViolation):]
	case strings.HasPrefix(rest, subscribeViolation):
		d.Kind, rest = DenialSubscribe, rest[len(subscribeViolation):]
	default:
		return d, fmt.Errorf("%q is no violation", rest)
	}
	quoted, err := strconv.QuotedPrefix(rest)
	if err != nil {
		return d, fmt.Errorf("the denied subject: %w", err)
	}
	d.Subject, _ = strconv.Unquote(quoted)
	rest = rest[len(quoted):]
	if d.Kind == DenialSubscribe {
		if after, ok := strings.CutPrefix(rest, ", Queue: "); ok {
			queue, err := strconv.QuotedPrefix(after)
			if err != nil {
				return d, fmt.Errorf("the denied queue group: %w", err)
			}
			d.Queue, _ = strconv.Unquote(queue)
			rest = after[len(queue):]
		}
		if d.SID, ok = strings.CutPrefix(rest, ", SID "); !ok || d.SID == "" || strings.ContainsAny(d.SID, " \t") {
			return d, fmt.Errorf("%q is no subscription id", rest)
		}
		rest = ""
	}
	if rest != "" {
		return d, fmt.Errorf("%q follows the subject", rest)
	}
	return d, nil
}

// splitAuthLabel reads the account and user label processConnect writes, <account>/<kind>:<user>
// (getAuthUserLabel: user:, nkey: or jwt:) or <account>/token. The account is the text before the
// first such kind, since an account's trace label may itself hold a slash (<name>/<tag>).
func splitAuthLabel(label string) (account, kind, user string, ok bool) {
	at := -1
	for _, k := range []string{"/user:", "/nkey:", "/jwt:"} {
		if i := strings.Index(label, k); i > 0 && (at < 0 || i < at) {
			at = i
		}
	}
	if at < 0 {
		if account, ok := strings.CutSuffix(label, "/token"); ok && account != "" {
			return account, "token", "", true
		}
		return "", "", "", false
	}
	kind, user, _ = strings.Cut(label[at+1:], ":")
	return label[:at], kind, user, user != ""
}

// connectionName is the name in a connection's label as processConnect writes it: a client that
// sends its version (a client library, which sends its language too) has v<version>:<lang>:<name>,
// or no name where it sends none; a client that sends neither has its name alone.
func connectionName(label string) string {
	parts := strings.SplitN(label, ":", 3)
	if len(parts) >= 2 && len(parts[0]) > 1 && parts[0][0] == 'v' && parts[0][1] >= '0' && parts[0][1] <= '9' {
		if len(parts) == 3 {
			return parts[2]
		}
		return ""
	}
	return label
}

// ProgramGeneration is the measured program generation a NATS user belongs to.
type ProgramGeneration struct {
	Program    string
	Generation int
}

// AttributedDenial is a denial with the program generation of its NATS user.
type AttributedDenial struct {
	ServerDenial
	Program ProgramGeneration
}

// AttributeDenials gives each denial the program generation programs maps its NATS user to;
// programs is keyed by user, since each generation of each measured program has one of its own. A
// denial that names no user, or whose user no generation holds, is never counted: the error wraps
// ErrDenialEvidenceIncomplete, names each such denial by its server, generation and offset, and no
// denial is returned.
func AttributeDenials(denials []ServerDenial, programs map[string]ProgramGeneration) ([]AttributedDenial, error) {
	out := make([]AttributedDenial, 0, len(denials))
	var problems []error
	for _, d := range denials {
		program, ok := programs[d.User]
		switch {
		case d.User == "":
			problems = append(problems, incompleteDenials("the denial at server %s generation %d byte %d names no NATS user: %q", d.Server, d.Generation, d.Offset, d.Line))
		case !ok:
			problems = append(problems, incompleteDenials("the denial at server %s generation %d byte %d is NATS user %q's, which no program generation holds: %q", d.Server, d.Generation, d.Offset, d.User, d.Line))
		default:
			out = append(out, AttributedDenial{ServerDenial: d, Program: program})
		}
	}
	if len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	return out, nil
}

// RequestClass is how the API comparison takes a request by its subject: an API request, which it
// counts; a CONSUMER.MSG.NEXT pull, kept for the delivery comparisons and never an API attempt,
// accepted or denied; or a stream publish, kept with its acknowledgement, never an API attempt.
type RequestClass string

const (
	RequestAPI           RequestClass = "api"
	RequestNext          RequestClass = "next"
	RequestStreamPublish RequestClass = "stream_publish"
)

// ClassifyRequestSubject is the class of a request's subject: a subject outside $JS.API. is a
// stream publish, and a $JS.API. subject takes its committed form's (ClassifyAPISubject), the pull's
// excluded form being RequestNext.
func ClassifyRequestSubject(subject string) (RequestClass, error) {
	if !strings.HasPrefix(subject, apiSubjectPrefix) {
		return RequestStreamPublish, nil
	}
	_, excluded, err := ClassifyAPISubject(subject)
	switch {
	case err != nil:
		return "", err
	case excluded:
		return RequestNext, nil
	}
	return RequestAPI, nil
}

// JSONErrorReply is the error object of a JetStream JSON reply: an API response's or a stream
// publish acknowledgement's.
type JSONErrorReply struct {
	Code        int    `json:"code"`
	ErrCode     int    `json:"err_code"`
	Description string `json:"description"`
}

// RawRequestObservation is what one raw request capture shows of its one request: the bytes its
// requester received (spike/raw-request.py), read apart from any counter. Source is the capture's
// file; Subject and Inbox are the request's subject and reply subject; ServerID and ConnID are the
// server process and the connection id its INFO gave. Refusal is the server's protocol refusal of
// the request, of kind RefusalKind naming Refused, and Reply the one message on the inbox, each with
// its frame's offset for provenance; JSONError is a reply's JetStream error object, read only from
// a reply with no header block to an API request or a stream publish (a header block's error is its
// status line, and a direct get's stored body is the stored message's own).
type RawRequestObservation struct {
	Source      string
	Subject     string
	Inbox       string
	Class       RequestClass
	ServerID    string
	ConnID      uint64
	Refusal     *WireFrame
	RefusalKind DenialKind
	Refused     string
	Reply       *WireFrame
	JSONError   *JSONErrorReply
}

// ObserveRawRequest reads a raw request capture. The capture must read whole (a partial frame is
// an error, never a capture without its refusal or reply), open with the server's INFO, and hold
// no -ERR but a refusal of this request, no message but on its inbox, and not both a refusal and a
// reply.
func ObserveRawRequest(source, subject, inbox string, capture []byte) (RawRequestObservation, error) {
	obs := RawRequestObservation{Source: source, Subject: subject, Inbox: inbox}
	fail := func(format string, args ...any) (RawRequestObservation, error) {
		return RawRequestObservation{}, fmt.Errorf("envoyload: %s: %s", source, fmt.Sprintf(format, args...))
	}
	class, err := ClassifyRequestSubject(subject)
	if err != nil {
		return fail("%v", err)
	}
	obs.Class = class
	frames, err := ReadWire(bytes.NewReader(capture))
	if err != nil {
		return RawRequestObservation{}, fmt.Errorf("envoyload: %s: %w", source, err)
	}
	if len(frames) == 0 || frames[0].Op != WireInfo {
		return fail("the capture does not open with the server's INFO")
	}
	info, err := frames[0].ServerInfo()
	if err != nil {
		return fail("%v", err)
	}
	obs.ServerID, obs.ConnID = info.ServerID, info.ClientID
	for i := 1; i < len(frames); i++ {
		f := &frames[i]
		switch f.Op {
		case WireInfo, WireOK, WirePing, WirePong:
		case WireErr:
			kind, refused, ok := wireRefusal(f.Error)
			if !ok || (kind == DenialPublish && refused != subject) || (kind == DenialReply && refused != inbox) {
				return fail("the -ERR at wire offset %d, %q, is no refusal of this request", f.Offset, f.Error)
			}
			if obs.Refusal != nil {
				return fail("a second refusal at wire offset %d", f.Offset)
			}
			obs.Refusal, obs.RefusalKind, obs.Refused = f, kind, refused
		case WireMsg, WireHMsg:
			if f.Subject != inbox {
				return fail("the %s at wire offset %d is on %s, not the request's inbox %s", f.Op, f.Offset, f.Subject, inbox)
			}
			if obs.Reply != nil {
				return fail("a second reply at wire offset %d", f.Offset)
			}
			obs.Reply = f
		default:
			return fail("the %s at wire offset %d is no frame a server sends", f.Op, f.Offset)
		}
	}
	if obs.Refusal != nil && obs.Reply != nil {
		return fail("the refusal at wire offset %d and the reply at wire offset %d answer one request", obs.Refusal.Offset, obs.Reply.Offset)
	}
	if obs.Reply != nil && obs.Reply.Op == WireMsg && obs.Class != RequestNext {
		var reply struct {
			Error *JSONErrorReply `json:"error"`
		}
		if err := json.Unmarshal(obs.Reply.Payload, &reply); err != nil {
			return fail("the reply at wire offset %d does not read as JSON: %v", obs.Reply.Offset, err)
		}
		obs.JSONError = reply.Error
	}
	return obs, nil
}

// wireRefusal reads a -ERR's text as nats-server's refusal of a publish:
// `Permissions Violation for Publish to "<subject>"` (pubPermissionViolation) or
// `Permissions Violation for Publish with Reply of "<reply>"` (replySubjectViolation).
func wireRefusal(text string) (DenialKind, string, bool) {
	for _, refusal := range []struct {
		prefix string
		kind   DenialKind
	}{{"Permissions Violation for Publish to ", DenialPublish}, {"Permissions Violation for Publish with Reply of ", DenialReply}} {
		if quoted, ok := strings.CutPrefix(text, refusal.prefix); ok {
			subject, err := strconv.Unquote(quoted)
			return refusal.kind, subject, err == nil
		}
	}
	return "", "", false
}

// DenialOf joins a raw request observation to the server's own record of it: the denials of the
// generation whose server id took the connection (INFO's server_id, its banner's ID), on that
// connection (INFO's client_id, its lines' cid). A refused request has exactly one, of the refusal's
// kind and subject; a request with no refusal has none and returns nil. Anything else wraps
// ErrDenialEvidenceIncomplete, naming the observation.
func (d ServerDenials) DenialOf(obs RawRequestObservation) (*ServerDenial, error) {
	var generation *ServerGeneration
	for i := range d.Generations {
		if d.Generations[i].ID != obs.ServerID {
			continue
		}
		if generation != nil {
			return nil, incompleteDenials("%s: server id %s starts two collected generations", obs.Source, obs.ServerID)
		}
		generation = &d.Generations[i]
	}
	if generation == nil {
		return nil, incompleteDenials("%s: no collected log holds the start of server id %s", obs.Source, obs.ServerID)
	}
	var found []ServerDenial
	for _, denial := range d.Denials {
		if denial.Server == generation.Server && denial.Generation == generation.Generation && denial.ConnID == obs.ConnID {
			found = append(found, denial)
		}
	}
	switch {
	case obs.Refusal == nil && len(found) == 0:
		return nil, nil
	case obs.Refusal == nil:
		return nil, incompleteDenials("%s: the wire holds no refusal, and server %s generation %d logged %d denials of cid %d", obs.Source, generation.Server, generation.Generation, len(found), obs.ConnID)
	case len(found) != 1:
		return nil, incompleteDenials("%s: the refusal at wire offset %d has %d denial lines of cid %d on server %s generation %d", obs.Source, obs.Refusal.Offset, len(found), obs.ConnID, generation.Server, generation.Generation)
	}
	denial := found[0]
	if denial.Kind != obs.RefusalKind || denial.Subject != obs.Refused {
		return nil, incompleteDenials("%s: the refusal at wire offset %d denied %s %q, the log line at byte %d %s %q", obs.Source, obs.Refusal.Offset, obs.RefusalKind, obs.Refused, denial.Offset, denial.Kind, denial.Subject)
	}
	return &denial, nil
}
