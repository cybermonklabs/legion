package specgraph

import (
	"slices"
	"testing"
)

// If this test fails because it is brittle, delete it.
func TestAKeptReadIsTheReadOfItsNameAndItsBytes(t *testing.T) {
	t.Parallel()
	c := fileReadCache{bound: fileReadsBound}
	one := specFile(t, Term{ID: "first-term", Name: "first term", Definition: "A first term is the term of the first file."})
	two := specFile(t, Term{ID: "second-term", Name: "second term", Definition: "A second term is the term of the second file."})
	read := func(name string, data []byte) []Document {
		t.Helper()
		documents, problems, _ := c.read(name, data)
		if len(problems) != 0 || len(documents) != 1 || documents[0].Node == nil {
			t.Fatalf("read(%s): %d documents and the problems %+v; want one document with a node, and no problem", name, len(documents), problems)
		}
		return documents
	}
	kept := read("terms.yaml", one)
	if got := read("terms.yaml", two)[0].Node.NodeID(); got != "second-term" {
		t.Errorf("terms.yaml read again with other bytes gave the node %s; want second-term, the node of its new bytes", got)
	}
	if got := read("other.yaml", one)[0].Node.NodePos(); got.File != "other.yaml" {
		t.Errorf("the bytes of terms.yaml read under the name other.yaml gave a node at %+v; want a node of other.yaml", got)
	}
	if again := read("terms.yaml", one); &again[0] != &kept[0] {
		t.Error("terms.yaml read a second time with the same bytes gave new documents; want the documents its first read kept")
	}
	if len(c.reads) != 3 {
		t.Errorf("the cache holds %d reads; want 3, one for each name and content read", len(c.reads))
	}
	want := 3*fileReadEntryCharge + len("terms.yaml") + len(one) + len("terms.yaml") + len(two) + len("other.yaml") + len(one)
	if c.bytes != want {
		t.Errorf("the cache counts %d bytes against its bound for its three reads; want %d, fileReadEntryCharge and the name's and content's bytes of each", c.bytes, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestAWriteIntoTheProblemsOfAReadReachesNoLaterRead(t *testing.T) {
	t.Parallel()
	c := fileReadCache{bound: fileReadsBound}
	name, data := "problems.yaml", []byte("---\n1\n---\n2\n---\n3\n")
	files := map[string][]byte{name: data}
	_, problems := readLayout(&c, files)
	if len(problems) < 2 {
		t.Fatalf("read of %s returned %d diagnostics, want at least two", name, len(problems))
	}
	if len(c.reads) != 1 {
		t.Fatalf("the cache kept %d reads after the first, want 1: the next read would not be the kept one", len(c.reads))
	}
	want := slices.Clone(problems)
	problems[0] = Problem{Detail: "changed by a caller"}
	_, again := readLayout(&c, files)
	if !slices.Equal(again, want) {
		t.Errorf("next read returned %+v, want the original diagnostics %+v", again, want)
	}
}

func TestDiagnosticsCountTowardTheReadCacheBound(t *testing.T) {
	t.Parallel()
	name, data := "problems.yaml", []byte("---\n1\n")
	c := fileReadCache{bound: fileReadEntryCharge + len(name) + len(data)}
	_, problems := readLayout(&c, map[string][]byte{name: data})
	if len(problems) == 0 {
		t.Fatal("the malformed document produced no diagnostic")
	}
	if len(c.reads) != 0 {
		t.Error("the cache retained a read whose diagnostics put it over budget")
	}
}

// If this test fails because it is brittle, delete it.
func TestTheKeptReadsOfFilesHoldAtMostTheirBound(t *testing.T) {
	t.Parallel()
	c := fileReadCache{bound: 10}
	expect := func(when string, want ...string) {
		t.Helper()
		var got []string
		for _, name := range []string{"a", "b", "c", "d"} {
			if _, kept := c.reads[fileKey{name: name}]; kept {
				got = append(got, name)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: the cache holds %v, want %v", when, got, want)
		}
	}
	c.keep(fileKey{name: "a"}, 6, fileRead{})
	c.keep(fileKey{name: "b"}, 4, fileRead{})
	expect("after 6 and 4 bytes of a bound of 10", "a", "b")
	c.keep(fileKey{name: "a"}, 6, fileRead{})
	expect("after a second keep of a, at the bound", "a", "b")
	c.keep(fileKey{name: "c"}, 2, fileRead{})
	expect("after 2 more bytes, past the bound", "c")
	c.keep(fileKey{name: "d"}, 11, fileRead{})
	expect("after a file of 11 bytes, over the bound alone", "c")
	if c.bytes != 2 {
		t.Errorf("the cache counts %d bytes, want 2: the bytes of c alone", c.bytes)
	}
}
