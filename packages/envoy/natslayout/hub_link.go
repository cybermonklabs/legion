package natslayout

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	natsconf "github.com/nats-io/nats-server/v2/conf"
	"github.com/nats-io/nkeys"
)

// OldHubAPI is the old hub's JetStream API as the mirrors of the new hub name it (external.api). A leaf
// connection carries nothing under $JS.API, so the old hub maps this name to it (LinkOldHub).
const OldHubAPI = "$JS.OLD.API"

// MirrorDelivery is the delivery prefix of the new hub's mirror of stream (external.deliver). The consumer
// that delivers there is the mirror's own: the old hub's JetStream API names it in no list.
func MirrorDelivery(stream string) string { return "MIRROR." + stream }

// HubLinkAccount is the account of the new hub in which the old hub's connection arrives. No user sits
// in it, and no step declares it.
const HubLinkAccount = "HUB_LINK"

// HubLinkPort is the port on which the servers of the new hub take the old hub's connection.
const HubLinkPort = 7422

// HubLinkSeedVariable is the environment variable from which a server of the old hub reads the seed of
// the link's key. nats-server refuses to start, and refuses a reload, on a linked file without it.
const HubLinkSeedVariable = "NATS_HUB_LINK_SEED"

const (
	hubLinkScheme  = "nats-leaf://"
	signInRequests = "$SYS.REQ.USER.AUTH"
	signInReplies  = "$SYS._INBOX."
)

var (
	hubAddress       = regexp.MustCompile(`^[0-9A-Za-z.-]+:[1-9][0-9]{0,4}$`)
	hubLinkAllowance = ConfAllowance{Variables: map[string]ConfVariable{"leafnodes.remotes.[].nkey": {Name: HubLinkSeedVariable, Value: `""`}}}
	errHubLinkKey    = errors.New("natslayout: the key of the link between the hubs is no public user key")
)

// CloseHub makes the auth.conf of the new hub's servers closed: it adds the tag that lets the operator
// alone in (ClosedHubTag), a listener for the old hub's connection, which signs in with the seed of the
// public key linkKey, the account HubLinkAccount for it, and the crossings from there to the accounts of
// the streams that a mirror copies. The crossings carry the calls of those mirrors and what their
// consumers deliver, and nothing else.
//
// It refuses a file that holds one of these already, and one that lets a client in past the auth
// service. The auth service's own user may stand in the file. It is known by its permissions, which hear
// the server's sign-in requests, answer them and allow nothing else.
//
// OpenHub gives conf back, byte for byte. nats-server opens and closes a listener for leaf connections only
// as it starts, so it takes both changes by a restart and refuses them by a reload.
//
// Each of the four functions that change a file writes its entry FileEntryKey anew, where it has one, and
// adds none. The way back could not restore an entry that is another file's hash, so CloseHub and
// LinkOldHub refuse one.
func CloseHub(conf, linkKey string) (string, error) {
	if !nkeys.IsValidPublicUserKey(linkKey) {
		return "", errHubLinkKey
	}
	hub, err := readHubFile(conf)
	if err != nil {
		return "", err
	}
	if held, _ := hub.closedParts(); len(held) > 0 {
		return "", fmt.Errorf("natslayout: this auth.conf already holds %s", strings.Join(held, ", "))
	}
	if err := hub.admitsNoClient(); err != nil {
		return "", err
	}
	if err := hub.holdsNoOtherHash(); err != nil {
		return "", err
	}
	pieces, err := hub.closingPieces(linkKey)
	if err != nil {
		return "", err
	}
	closed, err := hub.renewed(hub.with(pieces))
	if err != nil {
		return "", err
	}
	if opened, err := OpenHub(closed); err != nil || opened != conf {
		return "", errors.New("natslayout: this auth.conf has no closed form that opens back to its text; each account's fields stand on lines of their own")
	}
	return closed, nil
}

// OpenHub takes out of a closed auth.conf all that CloseHub added. It refuses an open file, one with
// only some of the additions or with an altered one, and one that lets a client in past the auth service.
func OpenHub(conf string) (string, error) {
	opened, _, err := openHub(conf)
	return opened, err
}

// HubLinkKey is the public key that a closed auth.conf links with, so that the hub can be closed again
// with it once OpenHub took it out. It refuses each file that OpenHub refuses.
func HubLinkKey(conf string) (string, error) {
	_, key, err := openHub(conf)
	return key, err
}

func openHub(conf string) (opened, linkKey string, err error) {
	hub, err := readHubFile(conf)
	if err != nil {
		return "", "", err
	}
	held, lacking := hub.closedParts()
	if len(held) == 0 {
		return "", "", errors.New("natslayout: this auth.conf is not closed")
	}
	if len(lacking) > 0 {
		return "", "", fmt.Errorf("natslayout: this auth.conf is half closed: it holds %s and lacks %s", strings.Join(held, ", "), strings.Join(lacking, ", "))
	}
	if err := hub.admitsNoClient(); err != nil {
		return "", "", err
	}
	linkKey, _ = lowerFields(lowerFields(hub.root["leafnodes"])["authorization"])["nkey"].(string)
	if !nkeys.IsValidPublicUserKey(linkKey) {
		return "", "", errHubLinkKey
	}
	pieces, err := hub.closingPieces(linkKey)
	if err != nil {
		return "", "", err
	}
	opened, whole := hub.without(pieces)
	if !whole {
		return "", "", errors.New("natslayout: this auth.conf holds the link between the hubs in another form than CloseHub writes")
	}
	if opened, err = hub.renewed(opened); err != nil {
		return "", "", err
	}
	rest, err := readHubFile(opened)
	if err != nil {
		return "", "", err
	}
	if again, _ := rest.closedParts(); len(again) > 0 {
		return "", "", fmt.Errorf("natslayout: this auth.conf holds %s a second time", strings.Join(again, ", "))
	}
	return opened, linkKey, nil
}

// LinkOldHub adds the old hub's side of the link to the auth.conf of its servers, a file without
// accounts: the name OldHubAPI for its JetStream API, and a connection that each server opens to
// address, the host and the port (HubLinkPort) of the new hub. The server signs in there with the seed
// in HubLinkSeedVariable, which the file names and never holds.
//
// It refuses a file that holds one of the two already. UnlinkOldHub gives conf back, byte for byte.
// nats-server opens the connection by a reload.
func LinkOldHub(conf, address string) (string, error) {
	if !hubAddress.MatchString(address) {
		return "", errors.New("natslayout: the new hub's address is no host and port")
	}
	hub, err := readOldHubFile(conf)
	if err != nil {
		return "", err
	}
	if held, _ := hub.linkedParts(); len(held) > 0 {
		return "", fmt.Errorf("natslayout: this auth.conf already holds %s", strings.Join(held, ", "))
	}
	if err := hub.holdsNoOtherHash(); err != nil {
		return "", err
	}
	pieces, err := hub.linkingPieces(address)
	if err != nil {
		return "", err
	}
	return hub.renewed(hub.with(pieces))
}

// UnlinkOldHub takes out of the old hub's auth.conf both entries that LinkOldHub added. It refuses a file
// without them, with only one of them or with an altered one. nats-server closes the connection by a
// reload and keeps the name OldHubAPI until it restarts, since it takes no mapping of the global account
// back from a file without mappings. Each call under that name is judged as the call it stands for.
func UnlinkOldHub(conf string) (string, error) {
	hub, err := readOldHubFile(conf)
	if err != nil {
		return "", err
	}
	held, lacking := hub.linkedParts()
	if len(held) == 0 {
		return "", errors.New("natslayout: this auth.conf is not linked to a new hub")
	}
	if len(lacking) > 0 {
		return "", fmt.Errorf("natslayout: this auth.conf is half linked: it holds %s and lacks %s", strings.Join(held, ", "), strings.Join(lacking, ", "))
	}
	address := hub.linkedAddress()
	pieces, err := hub.linkingPieces(address)
	if err != nil {
		return "", err
	}
	unlinked, whole := hub.without(pieces)
	if !whole || !hubAddress.MatchString(address) {
		return "", errors.New("natslayout: this auth.conf holds the link between the hubs in another form than LinkOldHub writes")
	}
	return hub.renewed(unlinked)
}

type hubFile struct {
	text   string
	root   map[string]any
	places map[string]hubField
}

func readHubFile(text string) (*hubFile, error) {
	prepared, err := PrepareConf([]byte(text), hubLinkAllowance)
	if err != nil {
		return nil, fmt.Errorf("natslayout: this auth.conf is in no form that this release edits: %w", err)
	}
	parsed, err := natsconf.Parse(string(prepared))
	if err != nil {
		return nil, errGraphConfiguration
	}
	root, err := graphFields(parsed)
	if err != nil {
		return nil, err
	}
	hub := &hubFile{text: text, root: root}
	if hub.places, err = hub.fields(0); err != nil {
		return nil, err
	}
	return hub, nil
}

func readOldHubFile(text string) (*hubFile, error) {
	hub, err := readHubFile(text)
	if err != nil {
		return nil, err
	}
	if _, moved := hub.root["accounts"]; moved {
		return nil, errors.New("natslayout: this auth.conf declares accounts, so it is not the old hub's")
	}
	return hub, nil
}

func (h *hubFile) namesItself() bool {
	metadata, _ := h.root["server_metadata"].(map[string]any)
	_, named := metadata[FileEntryKey]
	return named
}

func (h *hubFile) holdsNoOtherHash() error {
	if !h.namesItself() {
		return nil
	}
	if _, err := FileEntryOf([]byte(h.text)); err != nil {
		return fmt.Errorf("%w; render the file again, then repeat the command", err)
	}
	return nil
}

func (h *hubFile) renewed(text string) (string, error) {
	if !h.namesItself() {
		return text, nil
	}
	file, err := RenewFileEntry([]byte(text))
	return string(file), err
}

func lowerFields(value any) map[string]any {
	fields, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	lowered, err := graphFields(fields)
	if err != nil {
		return nil
	}
	return lowered
}

type hubFilePart struct {
	name  string
	holds bool
}

func sortParts(parts ...hubFilePart) (held, lacking []string) {
	for _, part := range parts {
		if part.holds {
			held = append(held, part.name)
		} else {
			lacking = append(lacking, part.name)
		}
	}
	return held, lacking
}

func (h *hubFile) closedParts() (held, lacking []string) {
	accounts, _ := h.root["accounts"].(map[string]any)
	_, account := accounts[HubLinkAccount]
	crossings := false
	for _, fields := range accounts {
		rows, _ := lowerFields(fields)["imports"].([]any)
		crossings = crossings || slices.ContainsFunc(rows, importsFromHubLink)
	}
	return sortParts(
		hubFilePart{"the tag " + ClosedHubTag, ClosedFromTags(h.tags())},
		hubFilePart{"the listener of the link", h.holdsAny("leafnodes", "leaf")},
		hubFilePart{"the account " + HubLinkAccount, account},
		hubFilePart{"the crossings of the link", crossings},
	)
}

func importsFromHubLink(row any) bool {
	for _, source := range lowerFields(row) {
		if lowerFields(source)["account"] == HubLinkAccount {
			return true
		}
	}
	return false
}

func (h *hubFile) linkedParts() (held, lacking []string) {
	return sortParts(
		hubFilePart{"the mapping of " + OldHubAPI, h.holdsAny("mappings", "maps")},
		hubFilePart{"the connection to the new hub", h.holdsAny("leafnodes", "leaf")},
	)
}

func (h *hubFile) holdsAny(keys ...string) bool {
	return slices.ContainsFunc(keys, func(key string) bool { _, holds := h.root[key]; return holds })
}

func (h *hubFile) tags() []string {
	rows, _ := h.root["server_tags"].([]any)
	var tags []string
	for _, row := range rows {
		if tag, ok := row.(string); ok {
			tags = append(tags, strings.ToLower(tag))
		}
	}
	return tags
}

func (h *hubFile) linkedAddress() string {
	remotes, _ := lowerFields(h.root["leafnodes"])["remotes"].([]any)
	if len(remotes) != 1 {
		return ""
	}
	url, _ := lowerFields(remotes[0])["url"].(string)
	return strings.TrimPrefix(url, hubLinkScheme)
}

func (h *hubFile) admitsNoClient() error {
	if lowerFields(lowerFields(h.root["authorization"])["auth_callout"]) == nil {
		return errors.New("natslayout: this auth.conf's authorization has no auth_callout, so the server judges its clients itself")
	}
	if at := pastTheAuthService("", h.root); at != "" {
		return fmt.Errorf("natslayout: this auth.conf lets a client in at %s, and a closed hub has no user but the auth service's", at)
	}
	return nil
}

func pastTheAuthService(path string, fields map[string]any) string {
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		at := strings.TrimPrefix(path+"."+key, ".")
		switch strings.ToLower(key) {
		case "no_auth_user":
			return at
		case "user", "username", "token":
			if strings.HasSuffix(strings.ToLower(path), "authorization") {
				return at
			}
		case "users":
			users, _ := fields[key].([]any)
			for i, user := range users {
				if !isAuthService(user) {
					return at + "[" + strconv.Itoa(i) + "]"
				}
			}
		}
		if inner, ok := fields[key].(map[string]any); ok {
			if found := pastTheAuthService(at, inner); found != "" {
				return found
			}
		}
	}
	return ""
}

func isAuthService(user any) bool {
	permissions := lowerFields(lowerFields(user)["permissions"])
	return allowsOnly(permissions["subscribe"], func(entry string) bool {
		subject, _, _ := strings.Cut(entry, " ")
		return subject == signInRequests
	}) && allowsOnly(permissions["publish"], func(entry string) bool {
		return strings.HasPrefix(entry, signInReplies)
	})
}

func allowsOnly(rules any, judged func(entry string) bool) bool {
	entries, _ := lowerFields(rules)["allow"].([]any)
	return len(entries) > 0 && !slices.ContainsFunc(entries, func(entry any) bool {
		text, ok := entry.(string)
		return !ok || !judged(text)
	})
}

type hubPiece struct {
	at   int
	text string
}

func (h *hubFile) with(pieces []hubPiece) string {
	var b strings.Builder
	from := 0
	for _, piece := range pieces {
		b.WriteString(h.text[from:piece.at])
		b.WriteString(piece.text)
		from = piece.at
	}
	b.WriteString(h.text[from:])
	return b.String()
}

func (h *hubFile) without(pieces []hubPiece) (string, bool) {
	var b strings.Builder
	from := 0
	for _, piece := range pieces {
		if !strings.HasPrefix(h.text[piece.at:], piece.text) {
			return "", false
		}
		b.WriteString(h.text[from:piece.at])
		from = piece.at + len(piece.text)
	}
	b.WriteString(h.text[from:])
	return b.String(), true
}

func (h *hubFile) closingPieces(linkKey string) ([]hubPiece, error) {
	step, err := StepFromTags(h.tags())
	if err != nil {
		return nil, err
	}
	if step == StepNone {
		return nil, errors.New("natslayout: this auth.conf names no layout step, so it is not the new hub's")
	}
	layout, err := Declared(step, Inputs{})
	if err != nil {
		return nil, err
	}
	tags, err := h.inside(h.places, "server_tags", '[')
	if err != nil {
		return nil, err
	}
	inAccounts, err := h.inside(h.places, "accounts", '{')
	if err != nil {
		return nil, err
	}
	accounts, err := h.fields(inAccounts)
	if err != nil {
		return nil, err
	}
	var exports strings.Builder
	pieces := []hubPiece{
		{tags, `"` + ClosedHubTag + `", `},
		{h.places["server_tags"].end, fmt.Sprintf("\nleafnodes {\n  port: %d\n  authorization {\n    nkey: %q\n    account: %q\n  }\n}", HubLinkPort, linkKey, HubLinkAccount)},
	}
	for _, account := range layout.Accounts {
		streams := layout.MirroredStreams(account.Name)
		if len(streams) == 0 {
			continue
		}
		var imports strings.Builder
		for _, stream := range streams {
			for _, c := range hubCrossings(stream) {
				fmt.Fprintf(&exports, "\n      {%q: %q, \"accounts\": [%q]}", c.kind, c.subject, account.Name)
				fmt.Fprintf(&imports, "\n      {%q: {\"account\": %q, \"subject\": %q}}", c.kind, HubLinkAccount, c.subject)
			}
		}
		at, err := h.inside(accounts, account.Name, '{')
		if err != nil {
			return nil, err
		}
		piece := hubPiece{at, "\n    imports: [" + imports.String() + "\n    ]"}
		if !strings.HasPrefix(h.text[at:], piece.text) {
			fields, err := h.fields(at)
			if err != nil {
				return nil, err
			}
			if _, own := fields["imports"]; own {
				at, err := h.inside(fields, "imports", '[')
				if err != nil {
					return nil, err
				}
				piece = hubPiece{at, imports.String() + ","}
			}
		}
		pieces = append(pieces, piece)
	}
	pieces = append(pieces, hubPiece{inAccounts, "\n  # The link to the old hub, while its stores move to this one. No user sits here.\n  " +
		HubLinkAccount + " {\n    exports: [" + exports.String() + "\n    ]\n  }"})
	slices.SortFunc(pieces, func(a, b hubPiece) int { return a.at - b.at })
	return pieces, nil
}

type hubCrossing struct{ kind, subject string }

func hubCrossings(stream string) []hubCrossing {
	return []hubCrossing{
		{"service", OldHubAPI + ".CONSUMER.CREATE." + stream},
		{"service", OldHubAPI + ".CONSUMER.DELETE." + stream + ".*"},
		{"service", jsFlow + stream + ".*.*"},
		{"stream", MirrorDelivery(stream) + ".>"},
	}
}

func (h *hubFile) linkingPieces(address string) ([]hubPiece, error) {
	if _, err := h.inside(h.places, "authorization", '{'); err != nil {
		return nil, err
	}
	return []hubPiece{{h.places["authorization"].end, fmt.Sprintf("\nmappings {\n  \"%s.>\": \"%s>\"\n}", OldHubAPI, jsAPI) +
		fmt.Sprintf("\nleafnodes {\n  remotes: [\n    {\n      url: %q\n      nkey: $%s\n    }\n  ]\n}", hubLinkScheme+address, HubLinkSeedVariable)}}, nil
}

type hubField struct{ value, end int }

func (h *hubFile) fields(from int) (map[string]hubField, error) {
	s := &confScanner{text: []byte(h.text), pos: from, allow: hubLinkAllowance}
	fields := map[string]hubField{}
	for {
		if err := s.blank(); err != nil {
			return nil, err
		}
		if s.pos == len(s.text) || s.is('}') {
			return fields, nil
		}
		key, _, err := s.key()
		if err != nil {
			return nil, err
		}
		if _, twice := fields[string(key)]; twice {
			return nil, fmt.Errorf("natslayout: this auth.conf holds %s twice", key)
		}
		s.spaces()
		if s.is(':') {
			s.pos++
			s.spaces()
		}
		field := hubField{value: s.pos}
		s.path = append(s.path[:0], key)
		if err := s.value(); err != nil {
			return nil, err
		}
		field.end = s.pos
		fields[string(key)] = field
		if err := s.valueEnd(confMap); err != nil {
			return nil, err
		}
	}
}

func (h *hubFile) inside(fields map[string]hubField, key string, bracket byte) (int, error) {
	field, ok := fields[key]
	if !ok || h.text[field.value] != bracket {
		return 0, fmt.Errorf("natslayout: this auth.conf has no %s %c", key, bracket)
	}
	return field.value + 1, nil
}
