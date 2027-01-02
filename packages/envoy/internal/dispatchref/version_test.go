package dispatchref

import "testing"

func TestADocumentVersionIsAPositiveDecimalWithNoLeadingZero(t *testing.T) {
	const server = "https://dispatch.test"
	for _, test := range []struct {
		value   string
		ok      bool
		version string
	}{
		{"CORE-1/artifact/notes-md", true, ""},
		{"CORE-1/artifact/notes-md@v2", true, "2"},
		{"CORE-1/artifact/notes-md@v12", true, "12"},
		{"CORE/artifact/handbook-md@v3", true, "3"},
		{"agent/s1/artifact/shot-png@v4", true, "4"},
		{"CORE-1/artifact/notes-md@v01", false, ""},
		{"CORE-1/artifact/notes-md@v0", false, ""},
		{"CORE-1/artifact/notes-md@v", false, ""},
		{"CORE-1/artifact/notes-md@2", false, ""},
		{"CORE-1/artifact/notes-md@v+2", false, ""},
		{"CORE-1/artifact/notes-md@latest", false, ""},
		{"CORE-1/artifact/Notes-md", false, ""},
		{"CORE-1/spec#b-ship-it@v01", false, ""},
	} {
		ref, version, ok := ParseAddress(test.value)
		if ok != test.ok || version != test.version {
			t.Errorf("ParseAddress(%q) = %#v, %q, %v, want %q, %v", test.value, ref, version, ok, test.version, test.ok)
		}
	}
	for _, test := range []struct {
		page    string
		ok      bool
		version string
	}{
		{"/issues/CORE-1/artifacts/notes-md?v=2", true, "2"},
		{"/issues/CORE-1/artifact/notes-md?v=02", false, ""},
		{"/projects/CORE/documents/handbook-md?version=3", true, "3"},
		{"/projects/CORE/documents/handbook-md?version=03", false, ""},
		{"/agents/s1/artifacts/shot-png?v=0", false, ""},
	} {
		ref, version, ok := ParsePage(server+test.page, NewOrigins(server))
		if ok != test.ok || version != test.version {
			t.Errorf("ParsePage(%q) = %#v, %q, %v, want %q, %v", test.page, ref, version, ok, test.version, test.ok)
		}
	}
}
