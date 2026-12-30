package privacyentry

import (
	"reflect"
	"testing"
)

func TestEntryKeepsUnknownChannelsApartFromNoChannels(t *testing.T) {
	for _, row := range []struct {
		value string
		want  Entry
	}{
		{"123 preparing", Entry{Revision: 123, State: Preparing}},
		{"124 committed []", Entry{Revision: 124, State: Committed, SlackChannels: []string{}}},
		{"125 preparing [\"C0123456789\"]", Entry{Revision: 125, State: Preparing, SlackChannels: []string{"C0123456789"}}},
	} {
		got, ok := Decode([]byte(row.value))
		if !ok || !reflect.DeepEqual(got, row.want) {
			t.Errorf("Decode(%q) = %+v, %t; want %+v", row.value, got, ok, row.want)
		}
		if got := string(Encode(row.want)); got != row.value {
			t.Errorf("Encode(%+v) = %q; want %q", row.want, got, row.value)
		}
	}
	if Equal(Entry{Revision: 123, State: Preparing}, Entry{Revision: 123, State: Preparing, SlackChannels: []string{}}) {
		t.Fatal("unknown channels equal known empty channels")
	}
}

func TestEntryRefusesValuesThatNameNoSwitch(t *testing.T) {
	for _, value := range []string{"private", "0 preparing", "-1 committed", "5 cancelled", "5 unknown", "5 preparing null", "5 preparing [3]", "5 preparing [] trailing"} {
		if got, ok := Decode([]byte(value)); ok {
			t.Errorf("Decode(%q) = %+v; want no switch", value, got)
		}
	}
}
