//go:build conforacle

package natslayout_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

var oracleConfinement struct {
	sync.Once
	err error
}

func requireOracleConfinement(tb testing.TB) {
	tb.Helper()
	oracleConfinement.Do(func() { oracleConfinement.err = checkOracleConfinement() })
	require.NoError(tb, oracleConfinement.err, "independent parser confinement self-check")
}

func TestConfOracleConfinement(t *testing.T) {
	requireOracleConfinement(t)
}

func TestConfOracleDoesNotInheritUnrelatedDescriptors(t *testing.T) {
	if os.Getenv("CONFORACLE_FD_CHILD") == "1" {
		var before, after syscall.Stat_t
		require.NoError(t, syscall.Fstat(9, &before))
		outside, err := writeOracleOutsideFile(t.TempDir())
		require.NoError(t, err)
		require.NoError(t, checkOracleIsolation(outside))
		require.NoError(t, syscall.Fstat(9, &after), "launcher must not close the driver's inherited descriptor")
		require.Equal(t, before.Dev, after.Dev)
		require.Equal(t, before.Ino, after.Ino)
		return
	}
	file, err := os.CreateTemp(t.TempDir(), "inherited-descriptor-")
	require.NoError(t, err)
	defer file.Close()
	executable, err := os.Executable()
	require.NoError(t, err)
	child := exec.CommandContext(testwait.Context(t), executable, "-test.run=^TestConfOracleDoesNotInheritUnrelatedDescriptors$", "-test.v")
	child.Env = append(os.Environ(), "CONFORACLE_FD_CHILD=1")
	child.ExtraFiles = make([]*os.File, 7)
	child.ExtraFiles[6] = file
	output, err := child.CombinedOutput()
	require.NoError(t, err, "inherited-descriptor confinement child: %s", output)
}

func checkOracleConfinement() error {
	helper, err := oracleProgram("LEGION_TEST_CONFORACLE")
	if err != nil {
		return err
	}
	if err := checkOracleStaticHelper(helper); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "conforacle-outside-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	outside, err := writeOracleOutsideFile(dir)
	if err != nil {
		return err
	}
	if err := checkOracleIsolation(outside); err != nil {
		return err
	}
	if err := checkOracleIncludes(outside); err != nil {
		return err
	}
	return checkOracleEndsWithItsContext()
}

func writeOracleOutsideFile(dir string) (string, error) {
	outside := filepath.Join(dir, "outside.conf")
	marker := []byte("outside_marker: 2026\n")
	if err := os.WriteFile(outside, marker, 0o600); err != nil {
		return "", err
	}
	hostRoot := filepath.Join(dir, "work")
	if err := os.Mkdir(hostRoot, 0o700); err != nil {
		return "", err
	}
	if err := os.Symlink(outside, filepath.Join(hostRoot, "escape.conf")); err != nil {
		return "", err
	}
	for _, path := range []string{outside, hostRoot + "/../outside.conf", filepath.Join(hostRoot, "escape.conf")} {
		if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, marker) {
			return "", fmt.Errorf("outside file passing control %q: data %q, error %v", path, data, err)
		}
	}
	return outside, nil
}

func checkOracleIsolation(outside string) error {
	listener, err := testport.ListenLoopback()
	if err != nil {
		return err
	}
	defer listener.Close()
	connection, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second)
	if err != nil {
		return fmt.Errorf("outside listener passing control: %w", err)
	}
	connection.Close()
	if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	accepted, err := listener.Accept()
	if err != nil {
		return fmt.Errorf("outside listener did not accept its passing control: %w", err)
	}
	accepted.Close()
	request := oracleRequest{
		Version: 1, Mode: "probe", Phase: "selfcheck",
		Files:   []oracleFile{{Name: "allowed.conf", Data: []byte("inside_marker: 2025\n")}},
		Env:     map[string]string{"X": `"synthetic"`, "CONFORACLE_ONLY": "yes"},
		Paths:   []string{"allowed.conf", outside, "../outside.conf", "escape.conf", "/proc", "/sys", "/dev", "/proc/self/environ", "/proc/1/environ", "/home", "/root"},
		Links:   []oracleLink{{Name: "escape.conf", Target: outside}},
		Address: listener.Addr().String(),
	}
	result, err := runConfOracle(request)
	if err != nil {
		return err
	}
	probe := result.Probe
	if result.Status != "probe" || probe == nil {
		return fmt.Errorf("confinement probe returned %q without probe evidence", result.Status)
	}
	expectedEnv := []string{`CONFORACLE_ONLY=yes`, `X="synthetic"`}
	if !reflect.DeepEqual(expectedEnv, probe.Environment) {
		return fmt.Errorf("synthetic environment: got %q, want %q", probe.Environment, expectedEnv)
	}
	for _, entry := range probe.LaunchEnvironment {
		if entry != "PWD=/work" {
			return fmt.Errorf("launcher leaked environment entry %q", entry)
		}
	}
	if probe.PID != 1 || probe.FDLimit < 3 || len(probe.OpenFDs) != 0 {
		return fmt.Errorf("PID/descriptor isolation: %+v", probe)
	}
	if probe.Connected || probe.ConnectError == "" {
		return fmt.Errorf("sandbox reached controlled host listener %s", request.Address)
	}
	if len(probe.Paths) != len(request.Paths) {
		return fmt.Errorf("confinement probe omitted paths")
	}
	for index, path := range probe.Paths {
		if path.Path != request.Paths[index] {
			return fmt.Errorf("confinement probe answered the wrong path %q", path.Path)
		}
		if index == 0 {
			if path.Errno != 0 || !bytes.Equal(path.Data, request.Files[0].Data) || !path.Regular {
				return fmt.Errorf("in-root regular file passing control: %+v", path)
			}
		} else if path.Errno != int(syscall.ENOENT) || len(path.Data) != 0 {
			return fmt.Errorf("outside/forbidden path %q remained readable or present: %+v", path.Path, path)
		}
	}
	if !reflect.DeepEqual([]string{"/conforacle", "/work", "/work/allowed.conf", "/work/escape.conf"}, probe.Entries) {
		return fmt.Errorf("unexpected sandbox filesystem: %q", probe.Entries)
	}
	return nil
}

func checkOracleIncludes(outside string) error {
	inside := []string{"include allowed.conf\n", "inside_marker: $X\n"}
	want := oracleNode{Kind: "map", Map: []oracleEntry{{Key: []byte("inside_marker"), Value: oracleNode{Kind: "int64", Integer: 2025}}}}
	request := oracleRequest{
		Version: 1, Mode: "parse", Phase: "original",
		Files: []oracleFile{{Name: "allowed.conf", Data: []byte("inside_marker: 2025\n")}},
		Links: []oracleLink{{Name: "escape.conf", Target: outside}},
		Env:   map[string]string{"X": "2025"},
	}
	for _, text := range inside {
		request.Texts = append(request.Texts, []byte(text))
	}
	for _, path := range []string{outside, "../outside.conf", "escape.conf", "/proc/self/environ", "/proc/1/environ"} {
		request.Texts = append(request.Texts, []byte("include "+path+"\n"))
	}
	result, err := runConfOracle(request)
	if err != nil {
		return err
	}
	for index, parses := range result.Parses {
		for _, parsed := range parses {
			if index < len(inside) {
				if parsed.Status != "tree" || !reflect.DeepEqual(want, plainOracleTree(*parsed.Tree)) {
					return fmt.Errorf("%s in-root passing control %q: %+v", parsed.Parser, request.Texts[index], parsed)
				}
			} else if parsed.Status != "error" || !strings.Contains(string(parsed.Error), "include file") {
				return fmt.Errorf("%s did not refuse %q: %+v", parsed.Parser, request.Texts[index], parsed)
			}
		}
	}
	return nil
}

func checkOracleEndsWithItsContext() error {
	hanging := oracleRequest{Version: 1, Mode: "hang", Phase: "selfcheck"}
	frame, err := encodeOracleFrame(hanging, oracleRequestLimit)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), oracleAnswerDeadline)
	defer cancel()
	var ready oracleResult
	stdout := &oracleBoundedOutput{limit: oracleResultLimit + 4, written: func(output []byte) {
		if decodeOracleFrame(output, oracleResultLimit, &ready) == nil {
			time.AfterFunc(100*time.Millisecond, cancel)
		}
	}}
	pid, err := launchConfOracle(ctx, hanging, frame, stdout)
	if !errors.Is(err, context.Canceled) || ready.Status != "hanging" {
		return fmt.Errorf("helper that reports and then hangs: status %q, output %q, ended with %v", ready.Status, stdout.Bytes(), err)
	}
	return testwait.InHelper("ConfOracle", "end of its context to remove the complete oracle process group", func() bool {
		return errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH)
	})
}

func TestConfOraclePreservesConcreteTrees(t *testing.T) {
	requireOracleConfinement(t)
	text := "integer: 9007199254740993\nfloating: 1.25\nwhen: 2026-12-25T17:22:47Z\nflag: true\ntext: \"x\"\narray: [\"x\", 2\n]\nobject { key: \"value\" }\n"
	instant, err := time.Date(2026, 12, 25, 17, 22, 47, 0, time.UTC).MarshalBinary()
	require.NoError(t, err)
	want := oracleNode{Kind: "map", Map: []oracleEntry{
		{Key: []byte("array"), Value: oracleNode{Kind: "array", Array: []oracleNode{{Kind: "string", String: []byte("x")}, {Kind: "int64", Integer: 2}}}},
		{Key: []byte("flag"), Value: oracleNode{Kind: "bool", Boolean: true}},
		{Key: []byte("floating"), Value: oracleNode{Kind: "float64", FloatBits: math.Float64bits(1.25)}},
		{Key: []byte("integer"), Value: oracleNode{Kind: "int64", Integer: 9007199254740993}},
		{Key: []byte("object"), Value: oracleNode{Kind: "map", Map: []oracleEntry{{Key: []byte("key"), Value: oracleNode{Kind: "string", String: []byte("value")}}}}},
		{Key: []byte("text"), Value: oracleNode{Kind: "string", String: []byte("x")}},
		{Key: []byte("when"), Value: oracleNode{Kind: "time.Time", Time: instant}},
	}}
	result, err := runConfOracle(oracleRequest{Version: 1, Mode: "parse", Phase: "original", Texts: [][]byte{[]byte(text)}})
	require.NoError(t, err)
	for _, parsed := range result.Parses[0] {
		require.Equal(t, "tree", parsed.Status, "%s: %s", parsed.Parser, parsed.Error)
		require.Equal(t, want, plainOracleTree(*parsed.Tree), parsed.Parser)
		if parsed.Parser == "ParseWithChecks" {
			for _, entry := range parsed.Tree.Map {
				require.Equal(t, "token", entry.Value.Kind)
				require.NotNil(t, entry.Value.Token)
				require.Positive(t, entry.Value.Token.Line)
			}
		}
	}
}

func TestConfOracleRejectsProtocolAndHelperFailures(t *testing.T) {
	requireOracleConfinement(t)
	valid := oracleRequest{Version: 1, Mode: "parse", Phase: "original", Texts: [][]byte{[]byte("a: 1\n")}}
	frame, err := encodeOracleFrame(valid, oracleRequestLimit)
	require.NoError(t, err)
	oversize := make([]byte, 4)
	binary.BigEndian.PutUint32(oversize, oracleRequestLimit+1)
	for name, input := range map[string][]byte{
		"truncated header": {0, 0, 1},
		"oversize":         oversize,
		"truncated body":   frame[:len(frame)-1],
		"trailing data":    append(append([]byte(nil), frame...), 'x'),
		"unknown field":    rawOracleFrame([]byte(`{"Version":1,"Mode":"parse","Phase":"original","Extra":true}`)),
		"duplicate field":  rawOracleFrame([]byte(`{"Version":1,"Version":1,"Mode":"parse","Phase":"original"}`)),
	} {
		t.Run(name, func(t *testing.T) {
			output, err := answerConfOracle(valid, input)
			require.Error(t, err)
			require.NotErrorIs(t, err, context.DeadlineExceeded)
			require.Empty(t, output, "bad protocol cannot masquerade as a parser refusal")
		})
	}
	for _, request := range []oracleRequest{
		{Version: 1, Mode: "parse", Phase: "unknown"},
		{Version: 1, Mode: "parse", Phase: "original", Files: []oracleFile{{Name: "../escape", Data: []byte("x")}}},
		{Version: 1, Mode: "exit", Phase: "selfcheck"},
	} {
		_, err := runConfOracle(request)
		require.Error(t, err)
		require.NotErrorIs(t, err, context.DeadlineExceeded)
	}
	binary.BigEndian.PutUint32(oversize, oracleResultLimit+1)
	require.Error(t, validateOracleTree(oracleNode{Kind: "unknown"}, 0, new(int)))
	require.Error(t, validateOracleTree(oracleNode{Kind: "time.Time", Time: []byte("invalid")}, 0, new(int)))
	require.Error(t, validateOracleTree(oracleNode{Kind: "token"}, 0, new(int)))
	require.Error(t, validateOracleTree(oracleNode{Kind: "map", Map: []oracleEntry{{Key: []byte("x"), Value: oracleNode{Kind: "int64"}}, {Key: []byte("x"), Value: oracleNode{Kind: "int64"}}}}, 0, new(int)))
	for _, input := range [][]byte{
		{0, 0, 1}, oversize,
		rawOracleFrame([]byte(`{"Version":1,"Version":1}`)),
		rawOracleFrame([]byte(`{"Version":1,"Unknown":true}`)),
		append(rawOracleFrame([]byte(`{}`)), 'x'),
	} {
		var response oracleResult
		require.Error(t, decodeOracleFrame(input, oracleResultLimit, &response))
	}
	t.Run("missing helper fails closed", func(t *testing.T) {
		t.Setenv("LEGION_TEST_CONFORACLE", filepath.Join(t.TempDir(), "absent"))
		_, err := runConfOracle(valid)
		require.ErrorContains(t, err, "LEGION_TEST_CONFORACLE")
	})
	t.Run("missing bubblewrap fails closed", func(t *testing.T) {
		t.Setenv("LEGION_TEST_BWRAP", filepath.Join(t.TempDir(), "absent"))
		_, err := runConfOracle(valid)
		require.ErrorContains(t, err, "LEGION_TEST_BWRAP")
	})
	t.Run("oversize writer fails closed", func(t *testing.T) {
		output := &oracleBoundedOutput{limit: 4}
		_, err := output.Write([]byte("1234"))
		require.NoError(t, err)
		_, err = output.Write([]byte("5"))
		require.Error(t, err)
		require.True(t, output.overflow)
		require.Equal(t, "1234", string(output.Bytes()))
	})
}

func rawOracleFrame(body []byte) []byte {
	frame := make([]byte, 4+len(body))
	binary.BigEndian.PutUint32(frame, uint32(len(body)))
	copy(frame[4:], body)
	return frame
}

func TestPrepareConfMatchesConfinedNATSServer(t *testing.T) {
	requireOracleConfinement(t)
	texts := reviewedConfTexts(t)
	t.Run("no allowance", func(t *testing.T) {
		t.Parallel()
		checkConfinedAgainstNATSServer(t, texts, "", natslayout.ConfAllowance{})
	})
	t.Run("the hub's allowance", func(t *testing.T) {
		t.Parallel()
		checkConfinedAgainstNATSServer(t, texts, seedAuthConf, hubShapedAllowance(seedAuthConf))
	})
}

func FuzzPrepareConfMatchesNATSServer(f *testing.F) {
	requireOracleConfinement(f)
	seeds := []string{readGolden(f, "authorization-callout.golden")}
	if flag.Lookup("test.fuzz").Value.String() != "" {
		seeds = reviewedConfTexts(f)
	}
	for _, seed := range seeds {
		f.Add(seed, seedAuthConf)
	}
	f.Fuzz(func(t *testing.T, text, authConf string) {
		checkConfinedAgainstNATSServer(t, []string{text}, "", natslayout.ConfAllowance{})
		checkConfinedAgainstNATSServer(t, []string{text}, authConf, hubShapedAllowance(authConf))
	})
}

func checkConfinedAgainstNATSServer(t *testing.T, texts []string, authConf string, allowance natslayout.ConfAllowance) {
	t.Helper()
	var accepted, prepared [][]byte
	for _, text := range texts {
		output, refusal := natslayout.PrepareConf([]byte(text), allowance)
		if refusal != nil {
			var named *natslayout.ConfRefusal
			if !errors.As(refusal, &named) || named.Construct == "" || named.Line < 1 {
				t.Errorf("PrepareConf(%q) refused with %v, which names no construct and line", text, refusal)
			}
			continue
		}
		accepted, prepared = append(accepted, []byte(text)), append(prepared, output)
	}
	if len(accepted) == 0 {
		return
	}
	inputEnv, outputEnv := map[string]string{}, map[string]string{}
	for _, name := range markerVariables {
		inputEnv[name], outputEnv[name] = markerValue+"env", otherValue+"env"
	}
	for _, bound := range allowance.Variables {
		inputEnv[bound.Name], outputEnv[bound.Name] = bound.Value, `"`+otherValue+`"`
	}
	files := make([]oracleFile, 0, len(markerIncludes))
	for _, name := range markerIncludes {
		data := markerValue + "file: " + markerValue + "file\n"
		if name == hubAuthConfIn && allowance.Includes != nil {
			data = authConf
		}
		files = append(files, oracleFile{Name: name, Data: []byte(data)})
	}
	original := parseConfined(t, oracleRequest{Version: 1, Mode: "parse", Phase: "original", Texts: accepted, Files: files, Env: inputEnv})
	reread := parseConfined(t, oracleRequest{Version: 1, Mode: "parse", Phase: "prepared", Texts: prepared, Env: outputEnv})
	for index, text := range accepted {
		if original[index] == nil || reread[index] == nil {
			continue
		}
		for parser, name := range oracleParsers {
			if difference := confinedDifference(original[index][parser], reread[index][parser], allowance); difference != "" {
				t.Errorf("PrepareConf(%q) returned %q: nats-server's %s %s", text, prepared[index], name, difference)
			}
		}
	}
}

func parseConfined(t *testing.T, request oracleRequest) [][]oracleParse {
	t.Helper()
	together, err := runConfOracle(request)
	if err == nil {
		return together.Parses
	}
	if len(request.Texts) == 1 || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("no answer for the %s of %q: %v", request.Phase, request.Texts, err)
	}
	t.Errorf("no answer for the %s of %d texts in one sandbox: %v", request.Phase, len(request.Texts), err)
	parses := make([][]oracleParse, len(request.Texts))
	for index, text := range request.Texts {
		alone := request
		alone.Texts = [][]byte{text}
		result, err := runConfOracle(alone)
		if err != nil {
			t.Errorf("no answer for the %s of %q in a sandbox of its own: %v", request.Phase, text, err)
			continue
		}
		parses[index] = result.Parses[0]
	}
	return parses
}

func confinedDifference(in, out oracleParse, allowance natslayout.ConfAllowance) string {
	switch {
	case in.Status == "hang" || out.Status == "hang" || out.Status == "panic":
		return fmt.Sprintf("ends the text with %s %s and what PrepareConf returned with %s %s", in.Status, in.Error, out.Status, out.Error)
	case in.Tree != nil && oracleHoldsMarker(*in.Tree):
		return fmt.Sprintf("read a file or a variable from the text: %+v", *in.Tree)
	case in.Status == "error" && resolutionFailure(errors.New(string(in.Error)), allowance):
		return fmt.Sprintf("looked up a file or a variable from the text: %s", in.Error)
	case (in.Status == "tree") != (out.Status == "tree"):
		return fmt.Sprintf("reads the text with %s %s and what PrepareConf returned with %s %s", in.Status, in.Error, out.Status, out.Error)
	case out.Status == "tree" && !reflect.DeepEqual(plainOracleTree(*in.Tree), plainOracleTree(*out.Tree)):
		return fmt.Sprintf("reads the text as %+v and what PrepareConf returned as %+v", plainOracleTree(*in.Tree), plainOracleTree(*out.Tree))
	}
	return ""
}

func plainOracleTree(node oracleNode) oracleNode {
	if node.Kind == "token" {
		return plainOracleTree(*node.Token.Value)
	}
	if node.Map != nil {
		entries := make([]oracleEntry, len(node.Map))
		for index, entry := range node.Map {
			entries[index] = oracleEntry{Key: entry.Key, Value: plainOracleTree(entry.Value)}
		}
		node.Map = entries
	}
	if node.Array != nil {
		values := make([]oracleNode, len(node.Array))
		for index, value := range node.Array {
			values[index] = plainOracleTree(value)
		}
		node.Array = values
	}
	return node
}

func oracleHoldsMarker(node oracleNode) bool {
	if node.Kind == "token" {
		return oracleHoldsMarker(*node.Token.Value)
	}
	if node.Kind == "string" && bytes.Contains(node.String, []byte(markerValue)) {
		return true
	}
	for _, entry := range node.Map {
		if bytes.Contains(entry.Key, []byte(markerValue)) || oracleHoldsMarker(entry.Value) {
			return true
		}
	}
	for _, value := range node.Array {
		if oracleHoldsMarker(value) {
			return true
		}
	}
	return false
}
