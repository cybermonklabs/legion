package native_test

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func soundPresence() native.Presence {
	return native.Presence{
		SessionID:        "ses_a",
		ClientInstanceID: "6f1c0d8a \u2028é",
		Plugin:           "@sjawhar/pi-envoy",
		PluginVersion:    "0.42.0",
		MachineID:        "hub-1",
		Host:             "devbox",
		MachineLabel:     "Build box, café",
		Dir:              "/home/agent/<legion> & co",
		Title:            "first\u2028second \uFFFD 😀",
		Capabilities:     []string{"aside", "btw", "aside"},
		TmuxPlace: &native.TmuxPlace{
			Socket:      "/tmp/tmux-1000/default",
			ServerPID:   "4242",
			SessionName: "legion",
			WindowID:    "@3",
			WindowIndex: 2,
			WindowName:  "implementer",
			PaneID:      "%7",
			PaneIndex:   1,
			Layout:      "b25d,80x24,0,0,7",
			Zoomed:      true,
		},
		Mail: &native.PresenceMail{MailboxID: "m.1_A-z", AtHost: map[string]uint64{"ses_a": 1, "ses_b": native.JSONSequenceMax}},
	}
}

func checkFit(t *testing.T, name string, given func() native.Presence, want native.Presence) {
	t.Helper()
	p := given()
	fitted := native.FitPresence(p)
	if !reflect.DeepEqual(fitted, want) {
		t.Errorf("%s: FitPresence = %+v (place %+v), want %+v (place %+v)", name, fitted, fitted.TmuxPlace, want, want.TmuxPlace)
	}
	if !reflect.DeepEqual(p, given()) {
		t.Errorf("%s: FitPresence wrote into its argument: %+v (place %+v)", name, p, p.TmuxPlace)
	}
	if _, err := p.Key(); err != nil {
		return
	}
	if _, err := native.EncodePresence(fitted); err != nil {
		t.Errorf("%s: EncodePresence of the fitted presence = %v", name, err)
	}
}

func TestFitPresenceMakesEachTextEncodable(t *testing.T) {
	t.Parallel()
	for field, text := range map[string]struct {
		max int
		of  func(*native.Presence) *string
	}{
		"plugin":            {native.PresencePluginMaxBytes, func(p *native.Presence) *string { return &p.Plugin }},
		"plugin version":    {native.PresencePluginVersionMaxBytes, func(p *native.Presence) *string { return &p.PluginVersion }},
		"machine id":        {native.PresenceMachineIDMaxBytes, func(p *native.Presence) *string { return &p.MachineID }},
		"host":              {native.PresenceHostMaxBytes, func(p *native.Presence) *string { return &p.Host }},
		"machine label":     {native.PresenceMachineLabelMaxBytes, func(p *native.Presence) *string { return &p.MachineLabel }},
		"dir":               {native.PresenceDirMaxBytes, func(p *native.Presence) *string { return &p.Dir }},
		"title":             {native.PresenceTitleMaxBytes, func(p *native.Presence) *string { return &p.Title }},
		"tmux socket":       {native.PresenceTmuxNameMaxBytes, func(p *native.Presence) *string { return &p.TmuxPlace.Socket }},
		"tmux server pid":   {native.PresenceTmuxNameMaxBytes, func(p *native.Presence) *string { return &p.TmuxPlace.ServerPID }},
		"tmux session name": {native.PresenceTmuxNameMaxBytes, func(p *native.Presence) *string { return &p.TmuxPlace.SessionName }},
		"tmux window id":    {native.PresenceTmuxNameMaxBytes, func(p *native.Presence) *string { return &p.TmuxPlace.WindowID }},
		"tmux window name":  {native.PresenceTmuxNameMaxBytes, func(p *native.Presence) *string { return &p.TmuxPlace.WindowName }},
		"tmux pane id":      {native.PresenceTmuxNameMaxBytes, func(p *native.Presence) *string { return &p.TmuxPlace.PaneID }},
	} {
		filled := func(n int) string { return strings.Repeat("a", n) }
		for hard, row := range map[string]struct{ given, want string }{
			"at its bound":                             {filled(text.max-2) + "é", filled(text.max-2) + "é"},
			"one byte past its bound":                  {filled(text.max + 1), filled(text.max)},
			"a two-byte character across its bound":    {filled(text.max-1) + "éb", filled(text.max - 1)},
			"a four-byte character across its bound":   {filled(text.max-3) + "😀", filled(text.max - 3)},
			"control characters":                       {"a\nb\x00c\x7fd\u0085e", "a b c d e"},
			"a control character at its bound":         {filled(text.max-1) + "\n", filled(text.max-1) + " "},
			"bytes that are not UTF-8":                 {"a\xffb\xe2\x82", "a\uFFFDb\uFFFD"},
			"a byte whose replacement is past its end": {filled(text.max-1) + "\xff", filled(text.max - 1)},
		} {
			with := func(value string) native.Presence {
				p := soundPresence()
				*text.of(&p) = value
				return p
			}
			checkFit(t, field+" with "+hard, func() native.Presence { return with(row.given) }, with(row.want))
		}
	}
}

func TestFitPresenceDropsWhatNoCutMakesEncodable(t *testing.T) {
	t.Parallel()
	words := func(from, to int) []string {
		var words []string
		for i := from; i < to; i++ {
			words = append(words, capabilityWord(i))
		}
		return words
	}
	noPlace := func(p *native.Presence) { p.TmuxPlace = nil }
	noLayout := func(p *native.Presence) { p.TmuxPlace.Layout = "" }
	same := func(*native.Presence) {}
	noMail := func(p *native.Presence) { p.Mail = nil }
	emptyMail := func(p *native.Presence) { p.Mail = &native.PresenceMail{} }
	for name, row := range map[string]struct{ given, want func(*native.Presence) }{
		"every value within its bounds": {same, same},
		"a place with no window name":   {func(p *native.Presence) { p.TmuxPlace.WindowName = "" }, func(p *native.Presence) { p.TmuxPlace.WindowName = "" }},
		"a place with no socket":        {func(p *native.Presence) { p.TmuxPlace.Socket = "" }, noPlace},
		"a place with no server pid":    {func(p *native.Presence) { p.TmuxPlace.ServerPID = "" }, noPlace},
		"a place with no session name":  {func(p *native.Presence) { p.TmuxPlace.SessionName = "" }, noPlace},
		"a place with no window id":     {func(p *native.Presence) { p.TmuxPlace.WindowID = "" }, noPlace},
		"a place with no pane id":       {func(p *native.Presence) { p.TmuxPlace.PaneID = "" }, noPlace},
		"a window index past its bound": {func(p *native.Presence) { p.TmuxPlace.WindowIndex = native.PresenceTmuxIndexMax + 1 }, noPlace},
		"a pane index past its bound":   {func(p *native.Presence) { p.TmuxPlace.PaneIndex = native.PresenceTmuxIndexMax + 1 }, noPlace},
		"a layout past its bound":       {func(p *native.Presence) { p.TmuxPlace.Layout = wide(native.PresenceTmuxLayoutMaxBytes + 1) }, noLayout},
		"a layout holding a newline":    {func(p *native.Presence) { p.TmuxPlace.Layout = "b25d,80x24\n" }, noLayout},
		"no capabilities":               {func(p *native.Presence) { p.Capabilities = nil }, func(p *native.Presence) { p.Capabilities = nil }},
		"no capability word":            {func(p *native.Presence) { p.Capabilities = []string{"Aside", ""} }, func(p *native.Presence) { p.Capabilities = []string{} }},
		"no mail":                       {noMail, noMail},
		"mail before the first mailbox": {emptyMail, emptyMail},
		"bad capabilities between words": {func(p *native.Presence) {
			p.Capabilities = []string{"-x", "aside", "btw\n", "é", capabilityWord(0) + "z", "steer"}
		}, func(p *native.Presence) { p.Capabilities = []string{"aside", "steer"} }},
		"a bad capability before too many words": {
			func(p *native.Presence) {
				p.Capabilities = append([]string{"Aside"}, words(0, native.PresenceCapabilitiesMax+1)...)
			},
			func(p *native.Presence) { p.Capabilities = words(0, native.PresenceCapabilitiesMax) },
		},
		"ids that fit no key": {
			func(p *native.Presence) { p.SessionID, p.ClientInstanceID = "ses.a\n", strings.Repeat("é\n", 64) },
			func(p *native.Presence) { p.SessionID, p.ClientInstanceID = "ses.a\n", strings.Repeat("é\n", 64) },
		},
	} {
		want := soundPresence()
		row.want(&want)
		checkFit(t, name, func() native.Presence {
			p := soundPresence()
			row.given(&p)
			return p
		}, want)
	}
	checkFit(t, "every value at its bound", maximalPresence, maximalPresence())
	bare := native.Presence{SessionID: "ses_a"}
	checkFit(t, "a session id alone", func() native.Presence { return bare }, bare)
}

func TestFitPresenceDropsTheMailThatEncodePresenceRefuses(t *testing.T) {
	t.Parallel()
	bare := soundPresence()
	bare.Mail = nil
	want, err := native.EncodePresence(bare)
	if err != nil {
		t.Fatalf("EncodePresence of a presence with no mail = %v", err)
	}
	tooMany := maximalPresence().Mail.AtHost
	tooMany["ses_a"] = 1
	for name, mail := range map[string]*native.PresenceMail{
		"copies under no identity":      {AtHost: map[string]uint64{"ses_a": 1}},
		"an identity past its bound":    {MailboxID: strings.Repeat("m", native.PresenceMailIdentityMaxBytes+1)},
		"an identity holding a slash":   {MailboxID: "m/1"},
		"an identity that is not UTF-8": {MailboxID: "m\xff"},
		"one mailbox past the most":     {MailboxID: "m1", AtHost: tooMany},
		"a session past its bound":      {MailboxID: "m1", AtHost: map[string]uint64{strings.Repeat("s", native.PresenceMailSessionMaxBytes+1): 1}},
		"a session holding a dot":       {MailboxID: "m1", AtHost: map[string]uint64{"ses.a": 1}},
		"a session with no name":        {MailboxID: "m1", AtHost: map[string]uint64{"": 1}},
		"copy 0 beside a sound one":     {MailboxID: "m1", AtHost: map[string]uint64{"ses_a": 3, "ses_b": 0}},
		"a copy past its bound":         {MailboxID: "m1", AtHost: map[string]uint64{"ses_a": native.JSONSequenceMax + 1}},
	} {
		given := soundPresence()
		given.Mail = mail
		if raw, err := native.EncodePresence(given); err == nil {
			t.Errorf("%s: EncodePresence = %s, want a refusal", name, raw)
		}
		if raw, err := native.EncodePresence(native.FitPresence(given)); err != nil || !bytes.Equal(raw, want) {
			t.Errorf("%s: EncodePresence of the fitted presence = %s, %v; want the presence with no mail, %s", name, raw, err, want)
		}
	}
}

func FuzzFitPresence(f *testing.F) {
	f.Add("ses_a", "", "INFRA-8631 implementer", "aside,btw,steer", "b25d,80x24,0,0,7", uint64(2))
	f.Add("ses_a", "6f1c0d8a", strings.Repeat("é\n", native.PresenceDirMaxBytes), "Aside,,btw", "\xff", uint64(native.PresenceTmuxIndexMax))
	f.Add("ses_a", "é", strings.Repeat("\xf0\x9f\x98", native.PresenceDirMaxBytes), strings.Repeat("a,", 40), wide(native.PresenceTmuxLayoutMaxBytes+1), uint64(native.PresenceTmuxIndexMax+1))
	f.Add("ses.a", "\n", "", "", "", uint64(0))
	f.Fuzz(func(t *testing.T, sid, instance, text, capabilities, layout string, index uint64) {
		given := func() native.Presence {
			return native.Presence{
				SessionID:        sid,
				ClientInstanceID: instance,
				Plugin:           text,
				PluginVersion:    text,
				MachineID:        text,
				Host:             text,
				MachineLabel:     text,
				Dir:              text,
				Title:            text,
				Capabilities:     strings.Split(capabilities, ","),
				TmuxPlace: &native.TmuxPlace{
					Socket:      text,
					ServerPID:   text,
					SessionName: text,
					WindowID:    text,
					WindowIndex: index,
					WindowName:  text,
					PaneID:      text,
					PaneIndex:   index,
					Layout:      layout,
				},
				Mail: &native.PresenceMail{MailboxID: instance, AtHost: map[string]uint64{sid: index}},
			}
		}
		p := given()
		fitted := native.FitPresence(p)
		if !reflect.DeepEqual(p, given()) {
			t.Fatalf("FitPresence wrote into its argument: %+v (place %+v)", p, p.TmuxPlace)
		}
		if fitted.SessionID != sid || fitted.ClientInstanceID != instance {
			t.Fatalf("FitPresence changed the ids to %q and %q", fitted.SessionID, fitted.ClientInstanceID)
		}
		if _, err := p.Key(); err != nil {
			return
		}
		raw, err := native.EncodePresence(fitted)
		if err != nil || len(raw) > native.PresenceMaxBytes {
			t.Fatalf("EncodePresence of the fitted presence = %d bytes, %v", len(raw), err)
		}
		if _, err := native.EncodePresence(p); err == nil && !reflect.DeepEqual(fitted, p) {
			t.Fatalf("FitPresence changed %+v, which encodes as it is, to %+v", p, fitted)
		}
	})
}
