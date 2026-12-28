//go:build conforacle

package natslayout_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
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

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslayout"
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
		require.NoError(t, checkOracleConfinement())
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
	outside := filepath.Join(dir, "outside.conf")
	marker := []byte("outside_marker: 2026\n")
	if err := os.WriteFile(outside, marker, 0o600); err != nil {
		return err
	}
	hostRoot := filepath.Join(dir, "work")
	if err := os.Mkdir(hostRoot, 0o700); err != nil {
		return err
	}
	if err := os.Symlink(outside, filepath.Join(hostRoot, "escape.conf")); err != nil {
		return err
	}
	for _, path := range []string{outside, hostRoot + "/../outside.conf", filepath.Join(hostRoot, "escape.conf")} {
		if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, marker) {
			return fmt.Errorf("outside file passing control %q: data %q, error %v", path, data, err)
		}
	}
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
		Version: 1, Mode: "probe", Phase: "selfcheck", Parser: "none",
		Files:   []oracleFile{{Name: "allowed.conf", Data: []byte("inside_marker: 2025\n")}},
		Env:     map[string]string{"X": `"synthetic"`, "CONFORACLE_ONLY": "yes"},
		Paths:   []string{"allowed.conf", outside, "../outside.conf", "escape.conf", "/proc", "/sys", "/dev", "/proc/self/environ", "/proc/1/environ", "/home", "/root"},
		Links:   []oracleLink{{Name: "escape.conf", Target: outside}},
		Address: listener.Addr().String(),
	}
	result, err := runConfOracle(request, oracleCaseDeadline)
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
	if probe.PID != 1 || probe.FDLimit < 3 || len(probe.OpenFDs) != 0 || len(probe.FDErrors) != 0 {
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
	for _, parser := range []string{"Parse", "ParseWithChecks"} {
		for _, phase := range []string{"original", "prepared"} {
			for _, text := range []string{"include allowed.conf\n", "inside_marker: $X\n"} {
				parsed, err := runConfOracle(oracleRequest{
					Version: 1, Mode: "parse", Phase: phase, Parser: parser,
					Text: []byte(text), Files: request.Files, Env: map[string]string{"X": "2025"},
				}, oracleCaseDeadline)
				if err != nil {
					return err
				}
				want := oracleNode{Kind: "map", Map: []oracleEntry{{Key: []byte("inside_marker"), Value: oracleNode{Kind: "int64", Integer: 2025}}}}
				if parsed.Status != "tree" || parsed.Tree == nil || !reflect.DeepEqual(want, plainOracleTree(*parsed.Tree)) {
					return fmt.Errorf("%s %s in-root file/environment passing control: %+v", parser, phase, parsed)
				}
			}
			for _, path := range []string{outside, "../outside.conf", "escape.conf", "/proc/self/environ", "/proc/1/environ"} {
				parsed, err := runConfOracle(oracleRequest{
					Version: 1, Mode: "parse", Phase: phase, Parser: parser,
					Text: []byte("include " + path + "\n"), Links: request.Links,
				}, oracleCaseDeadline)
				if err != nil {
					return err
				}
				if parsed.Status != "error" || !strings.Contains(string(parsed.Error), "include file") {
					return fmt.Errorf("%s %s did not refuse outside include %q: %+v", parser, phase, path, parsed)
				}
			}
		}
	}
	hanging := oracleRequest{Version: 1, Mode: "hang", Phase: "selfcheck", Parser: "none"}
	frame, err := encodeOracleFrame(hanging, oracleRequestLimit)
	if err != nil {
		return err
	}
	output, pid, err := launchConfOracle(hanging, frame, oracleCaseDeadline)
	if !errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("hanging helper did not reach the outer deadline: %v", err)
	}
	var ready oracleResult
	if decodeOracleFrame(output, oracleResultLimit, &ready) != nil || ready.Status != "hanging" {
		return fmt.Errorf("deadline expired before the deliberately hanging helper was ready: %q", output)
	}
	if err := testwait.InHelper("ConfOracle", "deadline to remove the complete oracle process group", func() bool {
		return errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH)
	}); err != nil {
		return err
	}
	return nil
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
	for _, parser := range []string{"Parse", "ParseWithChecks"} {
		parsed, err := runConfOracle(oracleRequest{Version: 1, Mode: "parse", Phase: "original", Parser: parser, Text: []byte(text)}, oracleCaseDeadline)
		require.NoError(t, err)
		require.Equal(t, "tree", parsed.Status, "%s: %s", parser, parsed.Error)
		require.NotNil(t, parsed.Tree)
		require.Equal(t, want, plainOracleTree(*parsed.Tree), parser)
		if parser == "ParseWithChecks" {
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
	valid := oracleRequest{Version: 1, Mode: "parse", Phase: "original", Parser: "Parse", Text: []byte("a: 1\n")}
	frame, err := encodeOracleFrame(valid, oracleRequestLimit)
	require.NoError(t, err)
	oversize := make([]byte, 4)
	binary.BigEndian.PutUint32(oversize, oracleRequestLimit+1)
	for name, input := range map[string][]byte{
		"truncated header": {0, 0, 1},
		"oversize":         oversize,
		"truncated body":   frame[:len(frame)-1],
		"trailing data":    append(append([]byte(nil), frame...), 'x'),
		"unknown field":    rawOracleFrame([]byte(`{"Version":1,"Mode":"parse","Phase":"original","Parser":"Parse","Extra":true}`)),
		"duplicate field":  rawOracleFrame([]byte(`{"Version":1,"Version":1,"Mode":"parse","Phase":"original","Parser":"Parse"}`)),
	} {
		t.Run(name, func(t *testing.T) {
			output, _, err := launchConfOracle(valid, input, oracleCaseDeadline)
			require.Error(t, err)
			require.NotErrorIs(t, err, context.DeadlineExceeded)
			require.Empty(t, output, "bad protocol cannot masquerade as a parser refusal")
		})
	}
	for _, request := range []oracleRequest{
		{Version: 1, Mode: "parse", Phase: "unknown", Parser: "Parse"},
		{Version: 1, Mode: "parse", Phase: "original", Parser: "unknown"},
		{Version: 1, Mode: "parse", Phase: "original", Parser: "Parse", Files: []oracleFile{{Name: "../escape", Data: []byte("x")}}},
		{Version: 1, Mode: "exit", Phase: "selfcheck", Parser: "none"},
	} {
		_, err := runConfOracle(request, oracleCaseDeadline)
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
		_, err := runConfOracle(valid, oracleCaseDeadline)
		require.ErrorContains(t, err, "LEGION_TEST_CONFORACLE")
	})
	t.Run("missing bubblewrap fails closed", func(t *testing.T) {
		t.Setenv("LEGION_TEST_BWRAP", filepath.Join(t.TempDir(), "absent"))
		_, err := runConfOracle(valid, oracleCaseDeadline)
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

func FuzzPrepareConfMatchesNATSServer(f *testing.F) {
	requireOracleConfinement(f)
	for _, seed := range prepareConfSeeds {
		f.Add(seed, seedAuthConf)
	}
	for _, name := range coreGoldens {
		f.Add(readGolden(f, name), seedAuthConf)
	}
	f.Fuzz(func(t *testing.T, text, authConf string) {
		checkConfinedAgainstNATSServer(t, text, "", natslayout.ConfAllowance{})
		checkConfinedAgainstNATSServer(t, text, authConf, hubShapedAllowance(authConf))
	})
}

func checkConfinedAgainstNATSServer(t *testing.T, text, authConf string, allowance natslayout.ConfAllowance) {
	t.Helper()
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
	prepared, refusal := natslayout.PrepareConf([]byte(text), allowance)
	if refusal != nil {
		var named *natslayout.ConfRefusal
		require.ErrorAs(t, refusal, &named)
		require.NotEmpty(t, named.Construct)
		require.Positive(t, named.Line)
	}
	for _, parser := range []string{"Parse", "ParseWithChecks"} {
		in, err := runConfOracle(oracleRequest{Version: 1, Mode: "parse", Phase: "original", Parser: parser, Text: []byte(text), Files: files, Env: inputEnv}, oracleCaseDeadline)
		require.NoError(t, err, "%s original oracle failed for %q", parser, text)
		if refusal != nil {
			continue
		}
		if in.Tree != nil && oracleHoldsMarker(*in.Tree) {
			t.Fatalf("PrepareConf(%q) accepted a text from which %s read a marker: %+v", text, parser, in.Tree)
		}
		if in.Status == "error" && resolutionFailure(errors.New(string(in.Error)), allowance) {
			t.Fatalf("PrepareConf(%q) accepted a text for which %s looked up a file or variable: %s", text, parser, in.Error)
		}
		out, err := runConfOracle(oracleRequest{Version: 1, Mode: "parse", Phase: "prepared", Parser: parser, Text: prepared, Env: outputEnv}, oracleCaseDeadline)
		require.NoError(t, err, "%s prepared oracle failed for %q", parser, prepared)
		require.NotEqual(t, "panic", out.Status, "%s panicked on prepared %q: %s", parser, prepared, out.Error)
		require.Equal(t, in.Status == "tree", out.Status == "tree", "%s original=%s %s, prepared=%s %s, text=%q, prepared=%q", parser, in.Status, in.Error, out.Status, out.Error, text, prepared)
		if out.Status == "tree" {
			require.Equal(t, plainOracleTree(*in.Tree), plainOracleTree(*out.Tree), "%s text=%q, prepared=%q", parser, text, prepared)
		}
	}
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
