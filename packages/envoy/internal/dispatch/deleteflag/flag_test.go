package deleteflag

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheFlagFileGrammar(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "flag")
	for _, tt := range []struct {
		input, display string
		sdcheck, other bool
	}{
		{"off", "off", false, false},
		{"on", "on", true, true},
		{"project:SDCHECK", "project:SDCHECK", true, false},
		{" \toff\r\n", "off", false, false},
		{" \ton\r\n", "on", true, true},
		{" \tproject:SDCHECK\r\n", "project:SDCHECK", true, false},
		{"project:sdcheck", "invalid", false, false},
		{"project:", "invalid", false, false},
		{"project:A", "invalid", false, false},
		{"project:ABCDEFGHIJK", "invalid", false, false},
		{"project: SD CHECK", "invalid", false, false},
		{"maybe", "invalid", false, false},
		{"", "invalid", false, false},
		{"on\noff", "invalid", false, false},
	} {
		if err := os.WriteFile(path, []byte(tt.input), 0600); err != nil {
			t.Fatal(err)
		}
		flag := Read(path)
		if flag.String() != tt.display || flag.Allows("SDCHECK") != tt.sdcheck || flag.Allows("OTHER") != tt.other {
			t.Errorf("read %q: got %q with SDCHECK=%t, OTHER=%t; want %q with SDCHECK=%t, OTHER=%t",
				tt.input, flag, flag.Allows("SDCHECK"), flag.Allows("OTHER"), tt.display, tt.sdcheck, tt.other)
		}
	}
}

func TestTheFlagFileReadsOffWhenItCannotBeRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, tt := range []struct{ path, display string }{
		{"", "off"},
		{filepath.Join(dir, "missing"), "invalid"},
		{dir, "invalid"},
	} {
		if flag := Read(tt.path); flag.Allows("SDCHECK") || flag.String() != tt.display {
			t.Errorf("read %q: got %q with SDCHECK=%t; want %q and delete off", tt.path, flag, flag.Allows("SDCHECK"), tt.display)
		}
	}
}
