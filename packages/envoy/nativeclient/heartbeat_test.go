package nativeclient

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestEveryTextOfThePresenceIsDescribed(t *testing.T) {
	t.Parallel()
	whole := native.Presence{
		SessionID: "01a2a80a-e8ad-7241-9081-1218b905fdad", ClientInstanceID: "process-1",
		TmuxPlace: &native.TmuxPlace{Socket: "s", ServerPID: "1", SessionName: "n", WindowID: "@1", PaneID: "%1"},
	}
	changed := func(p native.Presence) (fields []string) {
		fits := descriptions(native.FitPresence(p))
		for i, d := range descriptions(p) {
			if d != fits[i] {
				fields = append(fields, d.field)
			}
		}
		return fields
	}
	if fields := changed(whole); fields != nil {
		t.Fatalf("a presence that fits is changed in %q", fields)
	}
	for _, part := range []func(*native.Presence) reflect.Value{
		func(p *native.Presence) reflect.Value { return reflect.ValueOf(p).Elem() },
		func(p *native.Presence) reflect.Value { return reflect.ValueOf(p.TmuxPlace).Elem() },
	} {
		for i := range part(&whole).NumField() {
			p, place := whole, *whole.TmuxPlace
			p.TmuxPlace = &place
			field, name := part(&p).Field(i), part(&p).Type().Field(i).Name
			if field.Kind() != reflect.String || name == "SessionID" || name == "ClientInstanceID" {
				continue
			}
			field.SetString("\xff")
			if fields := changed(p); len(fields) != 1 {
				t.Errorf("%s is no UTF-8, and the changed fields are %q, want one", name, fields)
			}
		}
	}
}
