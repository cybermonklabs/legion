package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestAnotherTestInAProcessRunsAllOfIt has two tests in one process. A third one comes, which leaves something behind that the last one cannot stand, and
// then the two change places. Neither edit touches a function that they ran.
func TestAnotherTestInAProcessRunsAllOfIt(t *testing.T) {
	head := "package m\n\nimport \"testing\"\n\nvar left, first bool\n\n"
	first := "func TestFirst(t *testing.T) { first = true }\n"
	last := "func TestLast(t *testing.T) {\n\tif left || !first {\n\t\tt.Fatal(\"something was left, or nobody was first\")\n\t}\n}\n"
	h := newHost(t, map[string]string{"go.mod": "module example.com/m\n\ngo 1.26\n", "m_test.go": head + first + "\n" + last}, "-size=1000000")
	h.expect("nothing was there", "program m", "m TestFirst")
	h.expect("no edit")
	h.write("a_test.go", "package m\n\nimport \"testing\"\n\nfunc TestNew(t *testing.T) { left = true }\n")
	h.expect("a test more", "program m", "failed m TestNew")
	if err := os.Remove(filepath.Join(h.root, "a_test.go")); err != nil {
		t.Fatal(err)
	}
	h.expect("it is gone, and there is a result from before")
	h.write("m_test.go", head+last+"\n"+first)
	h.expect("the two in the other order", "program m", "failed m TestLast")
}

// TestAFileThatChangedAfterATestReadItCounts changes a file while the test that read it still runs. The test saw the old text and passed, and with the new
// one it fails.
func TestAFileThatChangedAfterATestReadItCounts(t *testing.T) {
	for _, one := range []struct {
		name    string
		changes bool
	}{{"nobody changes it", false}, {"somebody changes it", true}} {
		t.Run(one.name, func(t *testing.T) {
			h := newHost(t, map[string]string{
				"go.mod":   "module example.com/m\n\ngo 1.26\n",
				"data.txt": "good",
				"m_test.go": `package m

import (
	"os"
	"testing"
	"time"
)

func TestReads(t *testing.T) {
	b, err := os.ReadFile("data.txt")
	time.Sleep(time.Second)
	if err != nil || string(b) != "good" {
		t.Fatal(string(b), err)
	}
}
`,
			})
			changed := make(chan error, 1)
			if one.changes {
				fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = syscall.Close(fd) }()
				data := filepath.Join(h.root, "data.txt")
				if _, err := syscall.InotifyAddWatch(fd, data, syscall.IN_CLOSE_NOWRITE); err != nil {
					t.Fatal(err)
				}
				go func() {
					if _, err := syscall.Read(fd, make([]byte, 4096)); err != nil {
						changed <- err
						return
					}
					changed <- os.WriteFile(data, []byte("bad"), 0o644)
				}()
			} else {
				changed <- nil
			}
			h.expect("nothing was there", "program m", "m TestReads")
			if err := <-changed; err != nil {
				t.Fatal(err)
			}
			if !one.changes {
				h.expect("no edit")
				return
			}
			h.expect("it changed after the test had read it", "failed m TestReads")
			h.expect("no edit", "failed m TestReads")
		})
	}
}
