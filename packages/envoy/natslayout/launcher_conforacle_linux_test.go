//go:build conforacle

package natslayout_test

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	oracleRequestLimit   = 2 << 20
	oracleResultLimit    = 4 << 20
	oracleAnswerDeadline = 30 * time.Second
)

var oracleParsers = []string{"Parse", "ParseWithChecks"}

type oracleFile struct {
	Name string
	Data []byte
}

type oracleLink struct {
	Name, Target string
}

type oracleRequest struct {
	Version     int
	Mode, Phase string
	Texts       [][]byte
	Files       []oracleFile
	Env         map[string]string
	Paths       []string
	Links       []oracleLink
	Address     string
}

type oracleEntry struct {
	Key   []byte
	Value oracleNode
}

type oracleToken struct {
	Value        *oracleNode
	Line         int
	Position     int
	SourceFile   []byte
	UsedVariable bool
}

type oracleNode struct {
	Kind      string
	String    []byte
	Integer   int64
	FloatBits uint64
	Boolean   bool
	Time      []byte
	Map       []oracleEntry
	Array     []oracleNode
	Token     *oracleToken
}

type oraclePath struct {
	Path    string
	Data    []byte
	Errno   int
	Regular bool
}

type oracleProbe struct {
	Environment       []string
	LaunchEnvironment []string
	PID               int
	FDLimit           uint64
	OpenFDs           []int
	Paths             []oraclePath
	Entries           []string
	Connected         bool
	ConnectError      string
}

type oracleParse struct {
	Took, Since    int64
	Parser, Status string
	Tree           *oracleNode
	Error          []byte
}

type oracleResult struct {
	Version       int
	Phase, Status string
	Parses        [][]oracleParse
	Probe         *oracleProbe
}

func oracleProgram(variable string) (string, error) {
	path := os.Getenv(variable)
	if path == "" {
		return "", fmt.Errorf("%s must name the prebuilt test runfile; no host-tool fallback is allowed", variable)
	}
	if !filepath.IsAbs(path) {
		root := os.Getenv("TEST_SRCDIR")
		if root == "" || !filepath.IsLocal(filepath.FromSlash(path)) {
			return "", fmt.Errorf("%s must be absolute or a runfile under TEST_SRCDIR", variable)
		}
		path = filepath.Join(root, filepath.FromSlash(path))
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("%s=%q is not an executable regular file: %v", variable, path, err)
	}
	return path, nil
}

func checkOracleStaticHelper(path string) error {
	file, err := elf.Open(path)
	if err != nil {
		return fmt.Errorf("oracle helper is not an ELF binary: %w", err)
	}
	defer file.Close()
	for _, program := range file.Progs {
		if program.Type == elf.PT_INTERP {
			return fmt.Errorf("oracle helper has a dynamic interpreter")
		}
	}
	libraries, err := file.ImportedLibraries()
	if err != nil || len(libraries) != 0 {
		return fmt.Errorf("oracle helper is not static: libraries %q, error %v", libraries, err)
	}
	return nil
}

func launchConfOracle(ctx context.Context, request oracleRequest, frame []byte, stdout *oracleBoundedOutput) (int, error) {
	bwrap, err := oracleProgram("LEGION_TEST_BWRAP")
	if err != nil {
		return 0, err
	}
	helper, err := oracleProgram("LEGION_TEST_CONFORACLE")
	if err != nil {
		return 0, err
	}
	if err := validateOracleFixtures(request); err != nil {
		return 0, err
	}
	dir, err := os.MkdirTemp("", "conforacle-input-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)
	var files []*os.File
	defer func() {
		for _, file := range files {
			file.Close()
		}
	}()
	static, err := os.Open(helper)
	if err != nil {
		return 0, err
	}
	files = append(files, static)
	args := []string{
		"--unshare-user", "--unshare-pid", "--unshare-net", "--unshare-ipc", "--unshare-uts",
		"--die-with-parent", "--as-pid-1", "--cap-drop", "ALL", "--clearenv",
		"--tmpfs", "/", "--dir", "/work", "--perms", "0500", "--file", "3", "/conforacle",
	}
	for index, fixture := range request.Files {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		path := filepath.Join(dir, fixture.Name)
		if err := os.WriteFile(path, fixture.Data, 0o600); err != nil {
			return 0, err
		}
		file, err := os.Open(path)
		if err != nil {
			return 0, err
		}
		files = append(files, file)
		args = append(args, "--perms", "0400", "--file", strconv.Itoa(index+4), "/work/"+fixture.Name)
	}
	for _, link := range request.Links {
		args = append(args, "--symlink", link.Target, "/work/"+link.Name)
	}
	args = append(args, "--chdir", "/work", "--remount-ro", "/", "--", "/conforacle")
	command := exec.CommandContext(ctx, bwrap, args...)
	command.Dir = dir
	command.Env = []string{}
	command.ExtraFiles = files
	if os.Getenv("CONFORACLE_LEAK") != "" {
		leak, _ := syscall.Open("/", 0x200000, 0)
		command.ExtraFiles = append(files, os.NewFile(uintptr(leak), "leak"))
	}
	command.Stdin = bytes.NewReader(frame)
	stderr := &oracleBoundedOutput{limit: 64 << 10}
	command.Stdout, command.Stderr = stdout, stderr
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	command.WaitDelay = time.Second
	command.Cancel = func() error {
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	if err := markOracleDescriptorsCloseOnExec(); err != nil {
		return 0, err
	}
	began := time.Now()
	err = command.Run()
	var usage time.Duration
	if command.ProcessState != nil {
		usage = command.ProcessState.UserTime() + command.ProcessState.SystemTime()
	}
	fmt.Printf("\nLAUNCH %s %s wall=%d cpu=%d\n", request.Mode, request.Phase, time.Since(began).Microseconds(), usage.Microseconds())
	pid := 0
	if command.Process != nil {
		pid = command.Process.Pid
		syscall.Kill(-pid, syscall.SIGKILL)
	}
	if ctx.Err() != nil {
		return pid, fmt.Errorf("oracle ended before it answered: %w", ctx.Err())
	}
	if stdout.overflow || stderr.overflow {
		return pid, fmt.Errorf("oracle output exceeded its protocol bound")
	}
	if err != nil {
		return pid, fmt.Errorf("confined helper/setup failed: %w; stderr: %s", err, stderr.Bytes())
	}
	if stderr.Len() != 0 {
		return pid, fmt.Errorf("confined helper/setup wrote stderr: %s", stderr.Bytes())
	}
	return pid, nil
}

func markOracleDescriptorsCloseOnExec() error {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return fmt.Errorf("cannot list launcher descriptors: %w", err)
	}
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil {
			return fmt.Errorf("invalid launcher descriptor %q: %w", entry.Name(), err)
		}
		if fd <= 2 {
			continue
		}
		flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0)
		if errno == syscall.EBADF {
			continue
		}
		if errno != 0 {
			return fmt.Errorf("cannot read launcher descriptor %d flags: %w", fd, errno)
		}
		_, _, errno = syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_SETFD, flags|syscall.FD_CLOEXEC)
		if errno != 0 && errno != syscall.EBADF {
			return fmt.Errorf("cannot mark launcher descriptor %d close-on-exec: %w", fd, errno)
		}
	}
	return nil
}

type oracleBoundedOutput struct {
	buffer   bytes.Buffer
	limit    int
	overflow bool
	written  func(output []byte)
}

func (output *oracleBoundedOutput) Write(data []byte) (int, error) {
	if len(data) > output.limit-output.buffer.Len() {
		output.overflow = true
		return 0, fmt.Errorf("oracle output exceeds %d bytes", output.limit)
	}
	output.buffer.Write(data)
	if output.written != nil {
		output.written(output.buffer.Bytes())
	}
	return len(data), nil
}

func (output *oracleBoundedOutput) Bytes() []byte {
	return output.buffer.Bytes()
}

func (output *oracleBoundedOutput) Len() int {
	return output.buffer.Len()
}

func validateOracleFixtures(request oracleRequest) error {
	if len(request.Files)+len(request.Links) > 16 {
		return fmt.Errorf("too many oracle fixtures")
	}
	names := make(map[string]bool)
	total := 0
	for _, text := range request.Texts {
		total += len(text)
	}
	for _, file := range request.Files {
		if !validOracleName(file.Name) || names[file.Name] {
			return fmt.Errorf("invalid or duplicate oracle fixture name %q", file.Name)
		}
		names[file.Name] = true
		total += len(file.Data)
	}
	for _, link := range request.Links {
		if !validOracleName(link.Name) || names[link.Name] || !filepath.IsAbs(link.Target) || strings.ContainsRune(link.Target, 0) {
			return fmt.Errorf("invalid or duplicate oracle symlink %q", link.Name)
		}
		names[link.Name] = true
	}
	if total > 1<<20 {
		return fmt.Errorf("oracle texts and fixtures exceed 1 MiB")
	}
	return nil
}

func validOracleName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 128 && filepath.Base(name) == name && !strings.ContainsAny(name, "/\\\x00")
}

func answerConfOracle(request oracleRequest, frame []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), oracleAnswerDeadline)
	defer cancel()
	stdout := &oracleBoundedOutput{limit: oracleResultLimit + 4}
	_, err := launchConfOracle(ctx, request, frame, stdout)
	return stdout.Bytes(), err
}

func runConfOracle(request oracleRequest) (oracleResult, error) {
	frame, err := encodeOracleFrame(request, oracleRequestLimit)
	if err != nil {
		return oracleResult{}, err
	}
	output, err := answerConfOracle(request, frame)
	if err != nil {
		return oracleResult{}, err
	}
	var result oracleResult
	if err := decodeOracleFrame(output, oracleResultLimit, &result); err != nil {
		return oracleResult{}, fmt.Errorf("oracle response framing: %w", err)
	}
	if result.Version != 1 || result.Phase != request.Phase {
		return oracleResult{}, fmt.Errorf("oracle response version/phase mismatch")
	}
	switch result.Status {
	case "parsed":
		if request.Mode != "parse" || result.Probe != nil || len(result.Parses) != len(request.Texts) {
			return oracleResult{}, fmt.Errorf("malformed oracle parse response")
		}
		var took, since int64
		for _, parses := range result.Parses {
			for _, parsed := range parses {
				took, since = max(took, parsed.Took), max(since, parsed.Since)
			}
		}
		fmt.Printf("\nPARSES %s texts=%d longest=%dus last-end=%dus\n", request.Phase, len(request.Texts), took, since)
		for _, parses := range result.Parses {
			if len(parses) != len(oracleParsers) {
				return oracleResult{}, fmt.Errorf("oracle answered %d parsers for a text", len(parses))
			}
			for index, parsed := range parses {
				if err := validateOracleParse(parsed, oracleParsers[index]); err != nil {
					return oracleResult{}, err
				}
			}
		}
	case "probe":
		if request.Mode != "probe" || result.Probe == nil || len(result.Parses) != 0 {
			return oracleResult{}, fmt.Errorf("malformed oracle probe response")
		}
	default:
		return oracleResult{}, fmt.Errorf("unknown oracle response status %q", result.Status)
	}
	return result, nil
}

func validateOracleParse(parsed oracleParse, parser string) error {
	if parsed.Parser != parser {
		return fmt.Errorf("oracle answered for parser %q in the place of %q", parsed.Parser, parser)
	}
	switch parsed.Status {
	case "tree":
		if parsed.Tree == nil || parsed.Tree.Kind != "map" || len(parsed.Error) != 0 {
			return fmt.Errorf("malformed oracle tree of %s", parser)
		}
		count := 0
		return validateOracleTree(*parsed.Tree, 0, &count)
	case "error", "panic", "hang":
		if len(parsed.Error) == 0 || parsed.Tree != nil {
			return fmt.Errorf("malformed oracle refusal/panic/hang of %s", parser)
		}
		return nil
	default:
		return fmt.Errorf("unknown oracle status %q of %s", parsed.Status, parser)
	}
}

func validateOracleTree(node oracleNode, depth int, count *int) error {
	(*count)++
	if depth > 256 || *count > 65536 {
		return fmt.Errorf("oracle tree exceeds depth/node bound")
	}
	if node.Kind != "string" && node.String != nil ||
		node.Kind != "int64" && node.Integer != 0 ||
		node.Kind != "float64" && node.FloatBits != 0 ||
		node.Kind != "bool" && node.Boolean ||
		node.Kind != "time.Time" && node.Time != nil ||
		node.Kind != "map" && node.Map != nil ||
		node.Kind != "array" && node.Array != nil ||
		node.Kind != "token" && node.Token != nil {
		return fmt.Errorf("oracle tree carries fields of another concrete type")
	}
	switch node.Kind {
	case "string", "int64", "float64", "bool":
	case "time.Time":
		var instant time.Time
		if err := instant.UnmarshalBinary(node.Time); err != nil {
			return fmt.Errorf("invalid oracle time: %w", err)
		}
	case "map":
		var previous []byte
		for index, entry := range node.Map {
			if index != 0 && bytes.Compare(previous, entry.Key) >= 0 {
				return fmt.Errorf("oracle map keys are duplicate or unsorted")
			}
			previous = entry.Key
			if err := validateOracleTree(entry.Value, depth+1, count); err != nil {
				return err
			}
		}
	case "array":
		for _, value := range node.Array {
			if err := validateOracleTree(value, depth+1, count); err != nil {
				return err
			}
		}
	case "token":
		if node.Token == nil || node.Token.Value == nil || node.Token.Line < 1 {
			return fmt.Errorf("invalid oracle checked-parser token")
		}
		return validateOracleTree(*node.Token.Value, depth+1, count)
	default:
		return fmt.Errorf("unknown oracle tree type %q", node.Kind)
	}
	return nil
}

func encodeOracleFrame(value any, limit int) ([]byte, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 || len(body) > limit {
		return nil, fmt.Errorf("oracle frame exceeds %d bytes", limit)
	}
	return rawOracleFrame(body), nil
}

func decodeOracleFrame(frame []byte, limit int, value any) error {
	if len(frame) < 4 {
		return fmt.Errorf("truncated oracle frame header")
	}
	size := int(binary.BigEndian.Uint32(frame))
	if size < 1 || size > limit || size != len(frame)-4 {
		return fmt.Errorf("invalid oracle frame size %d", size)
	}
	body := frame[4:]
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := checkOracleJSON(decoder, 0); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("trailing oracle JSON")
	}
	decoder = json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	return decoder.Decode(value)
}

func checkOracleJSON(decoder *json.Decoder, depth int) error {
	if depth > 1024 {
		return fmt.Errorf("oracle JSON exceeds depth bound")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := make(map[string]bool)
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := token.(string)
			if !ok || seen[key] {
				return fmt.Errorf("invalid/duplicate oracle JSON key %q", key)
			}
			seen[key] = true
			if err := checkOracleJSON(decoder, depth+1); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := checkOracleJSON(decoder, depth+1); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected oracle JSON delimiter")
	}
	_, err = decoder.Token()
	return err
}
