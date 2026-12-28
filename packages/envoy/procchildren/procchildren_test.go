package procchildren

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"testing"
)

func TestOfFindsAChildThisTestStarted(t *testing.T) {
	t.Parallel()
	child := exec.Command("/bin/sh", "-c", "read _")
	hold, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = hold.Close()
		_ = child.Wait()
	})
	_, listed := os.Stat(fmt.Sprintf("/proc/%d/task/%d/children", os.Getpid(), os.Getpid()))
	t.Logf("this kernel lists children in /proc/<pid>/task/<tid>/children: %t", listed == nil)

	children, err := Of(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(children, child.Process.Pid) {
		t.Fatalf("the children of this test's process %d are %v, want the child %d it started", os.Getpid(), children, child.Process.Pid)
	}
}

func TestReadTakesTheKernelsListsWhereTheyExist(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"/proc/7/task/7/children":  "8 9 ",
		"/proc/7/task/10/children": "11",
		"/proc/12/status":          "Name:\tsh\nPPid:\t7\n",
	}
	readFile := func(path string) ([]byte, error) {
		body, ok := files[path]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return []byte(body), nil
	}
	readDirNames := func(dir string) ([]string, error) {
		switch dir {
		case "/proc/7/task":
			return []string{"7", "10"}, nil
		case "/proc":
			return []string{"self", "7", "12"}, nil
		}
		return nil, fs.ErrNotExist
	}
	if got, err := Read(7, readFile, readDirNames); err != nil || !slices.Equal(got, []int{8, 9, 11}) {
		t.Errorf("the children of 7 with its threads' lists = (%v, %v), want 8, 9 and 11 from the lists", got, err)
	}
	delete(files, "/proc/7/task/7/children")
	delete(files, "/proc/7/task/10/children")
	if got, err := Read(7, readFile, readDirNames); err != nil || !slices.Equal(got, []int{12}) {
		t.Errorf("the children of 7 with no list = (%v, %v), want 12 by its PPid line", got, err)
	}
}
