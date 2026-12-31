package nativeclient

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestEveryTextOfThePresenceIsChecked(t *testing.T) {
	t.Parallel()
	whole := native.Presence{
		SessionID: "01a2a80a-e8ad-7241-9081-1218b905fdad", ClientInstanceID: "process-1",
		TmuxPlace: &native.TmuxPlace{Socket: "s", ServerPID: "1", SessionName: "n", WindowID: "@1", PaneID: "%1"},
	}
	if bad := misfit(whole); bad != nil {
		t.Fatalf("a whole presence does not fit: %+v", bad)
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
			if bad := misfit(p); bad == nil || bad.bytes != 1 {
				t.Errorf("%s is no UTF-8, and the presence is found %+v", name, bad)
			}
		}
	}
}
