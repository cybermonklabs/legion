package native

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// capabilityPattern is one capability word a session advertises (aside, btw, steer, shell-input).
var capabilityPattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// TmuxPlace is a session's pane and the window and tmux session holding it, as a presence carries
// it, in the names every side of the listener's hop uses (listenerwire.TmuxPlace).
type TmuxPlace struct {
	Socket      string `json:"socket"`
	ServerPID   string `json:"server_pid"`
	SessionName string `json:"session_name"`
	WindowID    string `json:"window_id"`
	WindowIndex uint64 `json:"window_index"`
	WindowName  string `json:"window_name"`
	PaneID      string `json:"pane_id"`
	PaneIndex   uint64 `json:"pane_index"`
	// Layout is tmux's window_layout, empty where the client dropped it.
	Layout string `json:"layout,omitempty"`
	Zoomed bool   `json:"zoomed"`
}

// Presence is one client instance's presence in the envoy_presence bucket: the stable instance, or
// none for a client that sent no instance id (InstanceMissing), the session's metadata of the
// listener's session record (session.SessionEntry), the plugin and its version. It holds no time:
// a reader takes a presence's age from the entry's server-stored time. Its key is PresenceKey, and
// the twins of its codec are packages/contracts' encodeEnvoyPresence and decodeEnvoyPresence.
type Presence struct {
	SessionID string
	// ClientInstanceID is the instance's id, empty for a client that sent none; no code makes one
	// up for it.
	ClientInstanceID string
	Plugin           string
	PluginVersion    string
	// MachineID is the listener machine the session registered through, empty for a native
	// client, and Host the machine the client reports it runs on.
	MachineID    string
	Host         string
	Dir          string
	Title        string
	Capabilities []string
	TmuxPlace    *TmuxPlace
}

// InstanceMissing reports whether the client sent no instance id.
func (p Presence) InstanceMissing() bool {
	return p.ClientInstanceID == ""
}

// presenceWire is a presence as the bucket stores it, in its one field order.
type presenceWire struct {
	Protocol         int        `json:"protocol"`
	SessionID        string     `json:"session_id"`
	ClientInstanceID string     `json:"client_instance_id"`
	InstanceMissing  bool       `json:"instance_missing"`
	Plugin           string     `json:"plugin"`
	PluginVersion    string     `json:"plugin_version"`
	MachineID        string     `json:"machine_id"`
	Host             string     `json:"host"`
	Dir              string     `json:"dir"`
	Title            string     `json:"title"`
	Capabilities     []string   `json:"capabilities"`
	TmuxPlace        *TmuxPlace `json:"tmux_place,omitempty"`
}

// PresenceKey is the presence key of a session's client instance: <sid>.<instance>, the instance
// the base64url encoding without padding of the id's bytes, and <sid>._ for a client that sent no
// id, which no encoding produces.
func PresenceKey(sid, clientInstanceID string) (string, error) {
	if !ValidSessionID(sid) {
		return "", fmt.Errorf("native: %q is not a session id of the native path", sid)
	}
	if clientInstanceID == "" {
		return sid + "." + PresenceMissingInstance, nil
	}
	if len(clientInstanceID) > PresenceClientInstanceIDMaxBytes || !utf8.ValidString(clientInstanceID) || strings.ContainsFunc(clientInstanceID, unicode.IsControl) {
		return "", fmt.Errorf("native: %q is not a client instance id of at most %d bytes with no control character", clientInstanceID, PresenceClientInstanceIDMaxBytes)
	}
	return sid + "." + base64.RawURLEncoding.EncodeToString([]byte(clientInstanceID)), nil
}

// Key is p's presence key (PresenceKey).
func (p Presence) Key() (string, error) {
	return PresenceKey(p.SessionID, p.ClientInstanceID)
}

// EncodePresence writes p as the bucket stores it. It refuses what DecodePresence refuses, so no
// writer stores a presence a reader cannot read.
func EncodePresence(p Presence) ([]byte, error) {
	capabilities := p.Capabilities
	if capabilities == nil {
		capabilities = []string{}
	}
	texts := append([]string{p.SessionID, p.ClientInstanceID, p.Plugin, p.PluginVersion, p.MachineID, p.Host, p.Dir, p.Title}, capabilities...)
	if place := p.TmuxPlace; place != nil {
		texts = append(texts, place.Socket, place.ServerPID, place.SessionName, place.WindowID, place.WindowName, place.PaneID, place.Layout)
	}
	raw, err := encodeRecord(presenceWire{
		Protocol:         PresenceProtocol,
		SessionID:        p.SessionID,
		ClientInstanceID: p.ClientInstanceID,
		InstanceMissing:  p.InstanceMissing(),
		Plugin:           p.Plugin,
		PluginVersion:    p.PluginVersion,
		MachineID:        p.MachineID,
		Host:             p.Host,
		Dir:              p.Dir,
		Title:            p.Title,
		Capabilities:     capabilities,
		TmuxPlace:        p.TmuxPlace,
	}, texts...)
	if err != nil {
		return nil, err
	}
	if _, err := DecodePresence(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodePresence reads a presence the bucket stores. It refuses an unknown protocol version, a
// field it does not know (a client timestamp among them), a missing field, a value past its bound,
// and an instance_missing that does not say whether client_instance_id is empty.
func DecodePresence(raw []byte) (Presence, error) {
	r := readRecord("presence", raw, 0)
	r.keys([]string{"protocol", "session_id", "client_instance_id", "instance_missing", "plugin", "plugin_version", "machine_id", "host", "dir", "title", "capabilities"}, "tmux_place")
	r.protocol(PresenceProtocol)
	p := Presence{
		SessionID:        r.session("session_id"),
		ClientInstanceID: r.text("client_instance_id", PresenceClientInstanceIDMaxBytes, false),
		Plugin:           r.text("plugin", PresencePluginMaxBytes, false),
		PluginVersion:    r.text("plugin_version", PresencePluginVersionMaxBytes, false),
		MachineID:        r.text("machine_id", PresenceMachineIDMaxBytes, false),
		Host:             r.text("host", PresenceHostMaxBytes, false),
		Dir:              r.text("dir", PresenceDirMaxBytes, false),
		Title:            r.text("title", PresenceTitleMaxBytes, false),
	}
	if missing := r.boolean("instance_missing"); r.failed() == nil && missing != p.InstanceMissing() {
		r.fail("instance_missing must be true exactly when client_instance_id is empty")
	}
	p.Capabilities = decodeCapabilities(r)
	if r.has("tmux_place") && r.failed() == nil {
		p.TmuxPlace = decodeTmuxPlace(r.object("tmux_place", r.fields["tmux_place"]))
	}
	if err := r.failed(); err != nil {
		return Presence{}, err
	}
	return p, nil
}

// decodeCapabilities reads the capability words of a presence: at most PresenceCapabilitiesMax of
// them, each of capabilityPattern.
func decodeCapabilities(r *recordReader) []string {
	values := r.array("capabilities")
	if len(values) > PresenceCapabilitiesMax {
		r.fail("capabilities names more than %d", PresenceCapabilitiesMax)
	}
	capabilities := make([]string, 0, len(values))
	for i, value := range values {
		var capability string
		if err := json.Unmarshal(value, &capability); err != nil || len(capability) > PresenceCapabilityMaxBytes || !capabilityPattern.MatchString(capability) {
			r.fail("capabilities[%d] is no capability word", i)
		}
		capabilities = append(capabilities, capability)
	}
	return capabilities
}

func decodeTmuxPlace(r *recordReader) *TmuxPlace {
	r.keys([]string{"socket", "server_pid", "session_name", "window_id", "window_index", "window_name", "pane_id", "pane_index", "zoomed"}, "layout")
	place := &TmuxPlace{
		Socket:      r.text("socket", PresenceTmuxNameMaxBytes, true),
		ServerPID:   r.text("server_pid", PresenceTmuxNameMaxBytes, true),
		SessionName: r.text("session_name", PresenceTmuxNameMaxBytes, true),
		WindowID:    r.text("window_id", PresenceTmuxNameMaxBytes, true),
		WindowIndex: r.integer("window_index", PresenceTmuxIndexMax),
		WindowName:  r.text("window_name", PresenceTmuxNameMaxBytes, false),
		PaneID:      r.text("pane_id", PresenceTmuxNameMaxBytes, true),
		PaneIndex:   r.integer("pane_index", PresenceTmuxIndexMax),
		Zoomed:      r.boolean("zoomed"),
	}
	if r.has("layout") {
		place.Layout = r.text("layout", PresenceTmuxLayoutMaxBytes, true)
	}
	return place
}
