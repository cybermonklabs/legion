package native

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type TmuxPlace struct {
	Socket      string `json:"socket"`
	ServerPID   string `json:"server_pid"`
	SessionName string `json:"session_name"`
	WindowID    string `json:"window_id"`
	WindowIndex uint64 `json:"window_index"`
	WindowName  string `json:"window_name"`
	PaneID      string `json:"pane_id"`
	PaneIndex   uint64 `json:"pane_index"`
	Layout      string `json:"layout,omitempty"`
	Zoomed      bool   `json:"zoomed"`
}

type Presence struct {
	SessionID        string
	ClientInstanceID string
	Plugin           string
	PluginVersion    string
	MachineID        string
	Host             string
	MachineLabel     string
	Dir              string
	Title            string
	Capabilities     []string
	TmuxPlace        *TmuxPlace
}

func (p Presence) InstanceMissing() bool {
	return p.ClientInstanceID == ""
}

type presenceWire struct {
	Protocol         int        `json:"protocol"`
	SessionID        string     `json:"session_id"`
	ClientInstanceID string     `json:"client_instance_id"`
	InstanceMissing  bool       `json:"instance_missing"`
	Plugin           string     `json:"plugin"`
	PluginVersion    string     `json:"plugin_version"`
	MachineID        string     `json:"machine_id"`
	Host             string     `json:"host"`
	MachineLabel     string     `json:"machine_label,omitempty"`
	Dir              string     `json:"dir"`
	Title            string     `json:"title"`
	Capabilities     []string   `json:"capabilities"`
	TmuxPlace        *TmuxPlace `json:"tmux_place,omitempty"`
}

func PresenceKey(sid, clientInstanceID string) (string, error) {
	if err := checkNativeSessionID(sid); err != nil {
		return "", err
	}
	if clientInstanceID == "" {
		return sid + "." + PresenceMissingInstance, nil
	}
	if len(clientInstanceID) > PresenceClientInstanceIDMaxBytes || !utf8.ValidString(clientInstanceID) || strings.ContainsFunc(clientInstanceID, unicode.IsControl) {
		return "", fmt.Errorf("native: %q is not a client instance id of at most %d bytes with no control character", clientInstanceID, PresenceClientInstanceIDMaxBytes)
	}
	return sid + "." + base64.RawURLEncoding.EncodeToString([]byte(clientInstanceID)), nil
}

func (p Presence) Key() (string, error) {
	return PresenceKey(p.SessionID, p.ClientInstanceID)
}

// FitPresence makes each value of p but its two ids one that the codec takes, so that EncodePresence
// refuses the result only for an id that PresenceKey refuses. It leaves out a tmux layout that it
// would have to change, since a cut layout describes no window, and writes into neither p's list nor
// its tmux place.
func FitPresence(p Presence) Presence {
	p.Plugin = FitText(p.Plugin, PresencePluginMaxBytes)
	p.PluginVersion = FitText(p.PluginVersion, PresencePluginVersionMaxBytes)
	p.MachineID = FitText(p.MachineID, PresenceMachineIDMaxBytes)
	p.Host = FitText(p.Host, PresenceHostMaxBytes)
	p.MachineLabel = FitText(p.MachineLabel, PresenceMachineLabelMaxBytes)
	p.Dir = FitText(p.Dir, PresenceDirMaxBytes)
	p.Title = FitText(p.Title, PresenceTitleMaxBytes)
	p.Capabilities = fitCapabilities(p.Capabilities)
	p.TmuxPlace = fitTmuxPlace(p.TmuxPlace)
	return p
}

// FitText cuts text to at most max bytes at the start of a character, with a space for each control character and U+FFFD
// for each byte that is no UTF-8.
func FitText(text string, max int) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(text, "\uFFFD"))
	if len(text) <= max {
		return text
	}
	cut := max
	for !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

func fitCapabilities(words []string) []string {
	fitted := slices.DeleteFunc(slices.Clone(words), func(word string) bool { return !validCapability(word) })
	return fitted[:min(len(fitted), PresenceCapabilitiesMax)]
}

func fitTmuxPlace(place *TmuxPlace) *TmuxPlace {
	if place == nil || place.WindowIndex > PresenceTmuxIndexMax || place.PaneIndex > PresenceTmuxIndexMax ||
		slices.Contains([]string{place.Socket, place.ServerPID, place.SessionName, place.WindowID, place.PaneID}, "") {
		return nil
	}
	fitted := *place
	for _, name := range []*string{&fitted.Socket, &fitted.ServerPID, &fitted.SessionName, &fitted.WindowID, &fitted.WindowName, &fitted.PaneID} {
		*name = FitText(*name, PresenceTmuxNameMaxBytes)
	}
	if FitText(place.Layout, PresenceTmuxLayoutMaxBytes) != place.Layout {
		fitted.Layout = ""
	}
	return &fitted
}

func EncodePresence(p Presence) ([]byte, error) {
	capabilities := p.Capabilities
	if capabilities == nil {
		capabilities = []string{}
	}
	texts := append([]string{p.SessionID, p.ClientInstanceID, p.Plugin, p.PluginVersion, p.MachineID, p.Host, p.MachineLabel, p.Dir, p.Title}, capabilities...)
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
		MachineLabel:     p.MachineLabel,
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

func (r *recordReader) presence() Presence {
	r.required("protocol", "session_id", "client_instance_id", "instance_missing", "plugin", "plugin_version", "machine_id", "host", "dir", "title", "capabilities")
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
	if missing := r.boolean("instance_missing"); missing != p.InstanceMissing() {
		r.fail("instance_missing must be true exactly when client_instance_id is empty")
	}
	if r.has("machine_label") {
		p.MachineLabel = r.text("machine_label", PresenceMachineLabelMaxBytes, true)
	}
	p.Capabilities = decodeCapabilities(r)
	if r.has("tmux_place") && r.failed() == nil {
		p.TmuxPlace = decodeTmuxPlace(r.object("tmux_place", r.fields["tmux_place"]))
	}
	return p
}

func DecodePresence(raw []byte) (Presence, error) {
	r := readRecord("presence", raw, 0)
	p := r.presence()
	if err := r.failed(); err != nil {
		return Presence{}, err
	}
	return p, nil
}

func validCapability(word string) bool {
	return len(word) <= PresenceCapabilityMaxBytes && capabilityPattern.MatchString(word)
}

func decodeCapabilities(r *recordReader) []string {
	values := r.array("capabilities")
	if len(values) > PresenceCapabilitiesMax {
		r.fail("capabilities names more than %d", PresenceCapabilitiesMax)
	}
	capabilities := make([]string, 0, len(values))
	for i, value := range values {
		var capability string
		if err := json.Unmarshal(value, &capability); err != nil || !validCapability(capability) {
			r.fail("capabilities[%d] is no capability word", i)
		}
		capabilities = append(capabilities, capability)
	}
	return capabilities
}

func decodeTmuxPlace(r *recordReader) *TmuxPlace {
	r.required("socket", "server_pid", "session_name", "window_id", "window_index", "window_name", "pane_id", "pane_index", "zoomed")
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
