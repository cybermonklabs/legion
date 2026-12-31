package procchildren

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestOfFindsAChildThisTestStarted(t *testing.T) {
	t.Parallel()
	if _, err := os.ReadFile("/proc/self/stat"); errors.Is(err, fs.ErrNotExist) {
		t.Skipf("this test requires Linux process information in /proc: %v", err)
	} else if err != nil {
		t.Fatal(err)
	}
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

func TestReadNamesAChildOnceWhenTheProcListingRepeatsNames(t *testing.T) {
	t.Parallel()
	if _, err := os.ReadFile("/proc/self/stat"); errors.Is(err, fs.ErrNotExist) {
		t.Skipf("this test requires Linux process information in /proc: %v", err)
	} else if err != nil {
		t.Fatal(err)
	}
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
	noLists := func(path string) ([]byte, error) {
		if strings.HasSuffix(path, "/children") {
			return nil, fs.ErrNotExist
		}
		return os.ReadFile(path)
	}
	repeated := func(dir string) ([]string, error) {
		names, err := Names(dir)
		if dir == "/proc" {
			names = append(names, names...)
		}
		return names, err
	}

	children, err := Read(os.Getpid(), noLists, repeated)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, pid := range children {
		if pid == child.Process.Pid {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the children of this test's process %d over a /proc listing that names each process twice are %v, which name the child %d %d times, want once", os.Getpid(), children, child.Process.Pid, n)
	}
}

func TestReadTakesTheKernelsListsWhereTheyExist(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"/proc/7/task/7/children":  "8 9 ",
		"/proc/7/task/10/children": "11",
		"/proc/12/status":          "Name:\tsh\nPPid:\t7\n",
		"/proc/9/status":           "Name:\tsh\nPPid:\t7\n",
		"/proc/10/status":          "Name:\tsh\nPPid:\t7\n",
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
			return []string{"self", "7", "12", "9", "10", "9"}, nil
		}
		return nil, fs.ErrNotExist
	}
	if got, err := Read(7, readFile, readDirNames); err != nil || !slices.Equal(got, []int{8, 9, 11}) {
		t.Errorf("the children of 7 with its threads' lists = (%v, %v), want 8, 9 and 11 from the lists", got, err)
	}
	delete(files, "/proc/7/task/7/children")
	delete(files, "/proc/7/task/10/children")
	if got, err := Read(7, readFile, readDirNames); err != nil || !slices.Equal(got, []int{12, 9, 10}) {
		t.Errorf("the children of 7 with no list = (%v, %v), want each child once in directory order: 12, 9 and 10", got, err)
	}
}
