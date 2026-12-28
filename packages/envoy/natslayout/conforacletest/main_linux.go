// Package main provides the test-only NATS configuration oracle. The pinned
// nats-server v2.15.4 conf/parse.go processItem evaluates includes relative to the
// parser directory and lookupVariable evaluates environment values. ParseWithChecks
// wraps values in tokens exposing Value, Line, Position, SourceFile and
// IsUsedVariable; the comparison unwraps Value but the transport retains metadata.
// The launcher must confine this process before any request bytes are parsed.
package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats-server/v2/conf"
)

const (
	requestLimit = 2 << 20
	resultLimit  = 4 << 20
	parseLimit   = 10 * time.Second
)

var parsers = []struct {
	name  string
	parse func(string) (map[string]any, error)
}{{"Parse", conf.Parse}, {"ParseWithChecks", conf.ParseWithChecks}}

type fixtureFile struct {
	Name string
	Data []byte
}

type fixtureLink struct {
	Name, Target string
}

type request struct {
	Version     int
	Mode, Phase string
	Texts       [][]byte
	Files       []fixtureFile
	Env         map[string]string
	Paths       []string
	Links       []fixtureLink
	Address     string
}

type entry struct {
	Key   []byte
	Value node
}

type checkedToken struct {
	Value        *node
	Line         int
	Position     int
	SourceFile   []byte
	UsedVariable bool
}

type node struct {
	Kind      string
	String    []byte
	Integer   int64
	FloatBits uint64
	Boolean   bool
	Time      []byte
	Map       []entry
	Array     []node
	Token     *checkedToken
}

type pathResult struct {
	Path    string
	Data    []byte
	Errno   int
	Regular bool
}

type probeResult struct {
	Environment       []string
	LaunchEnvironment []string
	PID               int
	FDLimit           uint64
	OpenFDs           []int
	Paths             []pathResult
	Entries           []string
	Connected         bool
	ConnectError      string
}

type parseResult struct {
	Took, Since    int64
	Parser, Status string
	Tree           *node
	Error          []byte
}

type result struct {
	Version       int
	Phase, Status string
	Parses        [][]parseResult
	Probe         *probeResult
}

func main() {
	launchEnvironment := os.Environ()
	os.Clearenv()
	if len(os.Args) == 2 && os.Args[1] == "hang-child" {
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		<-timer.C
		return
	}
	if err := run(launchEnvironment); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}

func run(launchEnvironment []string) error {
	var input request
	if err := readRequest(&input); err != nil {
		return err
	}
	var descriptors *probeResult
	if input.Mode == "probe" {
		var err error
		descriptors, err = descriptorProbe()
		if err != nil {
			return err
		}
	}
	if err := validateRequest(input); err != nil {
		return err
	}
	for name, value := range input.Env {
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	response := result{Version: 1, Phase: input.Phase}
	switch input.Mode {
	case "probe":
		probe, err := confinementProbe(input, launchEnvironment, descriptors)
		if err != nil {
			return err
		}
		response.Status, response.Probe = "probe", probe
	case "hang":
		child := exec.Command("/conforacle", "hang-child")
		child.Env = []string{}
		child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			return err
		}
		response.Status = "hanging"
		if err := writeResult(response); err != nil {
			return err
		}
		return child.Wait()
	case "exit":
		return fmt.Errorf("deliberate helper death")
	case "parse":
		response.Status, response.Parses = "parsed", parseTexts(input.Texts)
	default:
		return fmt.Errorf("unknown helper mode")
	}
	return writeResult(response)
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 128 && filepath.Base(name) == name && !strings.ContainsAny(name, "/\\\x00")
}

func validateRequest(input request) error {
	if input.Version != 1 {
		return fmt.Errorf("unsupported request version")
	}
	if input.Mode == "parse" {
		if input.Phase != "original" && input.Phase != "prepared" {
			return fmt.Errorf("invalid parse phase")
		}
		if len(input.Paths) != 0 || input.Address != "" {
			return fmt.Errorf("parse request contains probes")
		}
	} else if (input.Mode != "probe" && input.Mode != "hang" && input.Mode != "exit") || input.Phase != "selfcheck" {
		return fmt.Errorf("invalid self-check mode/phase")
	}
	if len(input.Files)+len(input.Links) > 16 || len(input.Env) > 64 || len(input.Paths) > 32 || len(input.Address) > 256 {
		return fmt.Errorf("request fixture/probe bound exceeded")
	}
	total := 0
	for _, text := range input.Texts {
		total += len(text)
	}
	names := make(map[string]bool)
	for _, file := range input.Files {
		if !validName(file.Name) || names[file.Name] {
			return fmt.Errorf("invalid or duplicate fixture file")
		}
		names[file.Name] = true
		total += len(file.Data)
		info, err := os.Lstat(file.Name)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("fixture file is not regular: %q", file.Name)
		}
		data, err := os.ReadFile(file.Name)
		if err != nil || !bytes.Equal(data, file.Data) {
			return fmt.Errorf("fixture file differs from request: %q", file.Name)
		}
	}
	for _, link := range input.Links {
		if !validName(link.Name) || names[link.Name] || !filepath.IsAbs(link.Target) || strings.ContainsRune(link.Target, 0) {
			return fmt.Errorf("invalid or duplicate fixture link")
		}
		names[link.Name] = true
		target, err := os.Readlink(link.Name)
		if err != nil || target != link.Target {
			return fmt.Errorf("fixture link differs from request")
		}
	}
	entries, err := os.ReadDir(".")
	if err != nil || len(entries) != len(names) {
		return fmt.Errorf("fixture directory differs from exact request")
	}
	for _, item := range entries {
		if !names[item.Name()] {
			return fmt.Errorf("unexpected fixture file")
		}
	}
	root, err := os.ReadDir("/")
	if err != nil || len(root) != 2 || root[0].Name() != "conforacle" || root[1].Name() != "work" {
		return fmt.Errorf("sandbox root differs from exact request")
	}
	if info, err := os.Lstat("/conforacle"); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("sandbox helper is not regular")
	}
	if total > 1<<20 {
		return fmt.Errorf("texts and files exceed 1 MiB")
	}
	for name, value := range input.Env {
		if name == "" || len(name) > 128 || len(value) > 64<<10 || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
			return fmt.Errorf("invalid synthetic environment")
		}
	}
	return nil
}

func parseTexts(texts [][]byte) [][]parseResult {
	type answer struct {
		text, parser int
		parsed       parseResult
	}
	answers := make(chan answer, len(texts)*len(parsers))
	began := time.Now()
	parses := make([][]parseResult, len(texts))
	for text := range texts {
		for index, parser := range parsers {
			parses[text] = append(parses[text], parseResult{Parser: parser.name, Status: "hang", Error: []byte("no end after " + parseLimit.String())})
			go func() {
				started := time.Now()
				parsed := parseText(parser.name, parser.parse, string(texts[text]))
				parsed.Took, parsed.Since = time.Since(started).Microseconds(), time.Since(began).Microseconds()
				answers <- answer{text, index, parsed}
			}()
		}
	}
	limit := time.After(parseLimit)
	for range cap(answers) {
		select {
		case done := <-answers:
			parses[done.text][done.parser] = done.parsed
		case <-limit:
			return parses
		}
	}
	return parses
}

func parseText(parser string, parse func(string) (map[string]any, error), text string) (response parseResult) {
	response.Parser = parser
	defer func() {
		if recovered := recover(); recovered != nil {
			response.Status, response.Tree, response.Error = "panic", nil, []byte(fmt.Sprint(recovered))
		}
	}()
	tree, err := parse(text)
	if err != nil {
		response.Status, response.Error = "error", []byte(err.Error())
		return response
	}
	count := 0
	encoded, err := encodeTree(tree, 0, &count)
	if err != nil {
		response.Status, response.Error = "protocol", []byte(err.Error())
		return response
	}
	response.Status, response.Tree = "tree", &encoded
	return response
}

type parserToken interface {
	Value() any
	Line() int
	Position() int
	SourceFile() string
	IsUsedVariable() bool
}

func encodeTree(value any, depth int, count *int) (node, error) {
	(*count)++
	if depth > 256 || *count > 65536 {
		return node{}, fmt.Errorf("tree exceeds depth/node bound")
	}
	if token, ok := value.(parserToken); ok {
		inner, err := encodeTree(token.Value(), depth+1, count)
		if err != nil {
			return node{}, err
		}
		return node{Kind: "token", Token: &checkedToken{
			Value: &inner, Line: token.Line(), Position: token.Position(),
			SourceFile: []byte(token.SourceFile()), UsedVariable: token.IsUsedVariable(),
		}}, nil
	}
	switch value := value.(type) {
	case string:
		return node{Kind: "string", String: []byte(value)}, nil
	case int64:
		return node{Kind: "int64", Integer: value}, nil
	case float64:
		return node{Kind: "float64", FloatBits: math.Float64bits(value)}, nil
	case bool:
		return node{Kind: "bool", Boolean: value}, nil
	case time.Time:
		data, err := value.MarshalBinary()
		return node{Kind: "time.Time", Time: data}, err
	case map[string]any:
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		encoded := node{Kind: "map", Map: make([]entry, 0, len(keys))}
		for _, key := range keys {
			item, err := encodeTree(value[key], depth+1, count)
			if err != nil {
				return node{}, err
			}
			encoded.Map = append(encoded.Map, entry{Key: []byte(key), Value: item})
		}
		return encoded, nil
	case []any:
		encoded := node{Kind: "array", Array: make([]node, 0, len(value))}
		for _, value := range value {
			item, err := encodeTree(value, depth+1, count)
			if err != nil {
				return node{}, err
			}
			encoded.Array = append(encoded.Array, item)
		}
		return encoded, nil
	default:
		return node{}, fmt.Errorf("unsupported concrete parser type %T", value)
	}
}

func descriptorProbe() (*probeResult, error) {
	probe := &probeResult{PID: os.Getpid()}
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		return nil, err
	}
	probe.FDLimit = limit.Cur
	if limit.Cur > 1<<20 {
		return nil, fmt.Errorf("descriptor check exceeds 1048576-descriptor bound")
	}
	for descriptor := uintptr(3); descriptor < uintptr(limit.Cur); descriptor++ {
		if _, _, errno := syscall.RawSyscall(syscall.SYS_FCNTL, descriptor, syscall.F_GETFD, 0); errno != syscall.EBADF {
			probe.OpenFDs = append(probe.OpenFDs, int(descriptor))
		}
	}
	return probe, nil
}

func confinementProbe(input request, launchEnvironment []string, probe *probeResult) (*probeResult, error) {
	probe.Environment, probe.LaunchEnvironment = os.Environ(), launchEnvironment
	sort.Strings(probe.Environment)
	sort.Strings(probe.LaunchEnvironment)
	for _, path := range input.Paths {
		item := pathResult{Path: path}
		info, err := os.Stat(path)
		if err == nil {
			item.Regular = info.Mode().IsRegular()
			if item.Regular {
				item.Data, err = os.ReadFile(path)
			}
		}
		if err != nil {
			var errno syscall.Errno
			if !errors.As(err, &errno) {
				return nil, err
			}
			item.Errno = int(errno)
		}
		probe.Paths = append(probe.Paths, item)
	}
	if err := filepath.WalkDir("/", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != "/" {
			probe.Entries = append(probe.Entries, path)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	sort.Strings(probe.Entries)
	connection, err := net.DialTimeout("tcp", input.Address, time.Second)
	if err == nil {
		probe.Connected = true
		connection.Close()
	} else {
		probe.ConnectError = err.Error()
	}
	return probe, nil
}

type rawStdin struct{}

func (rawStdin) Read(data []byte) (int, error) {
	for {
		n, err := syscall.Read(0, data)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if n == 0 && err == nil {
			return 0, io.EOF
		}
		return n, err
	}
}

func readRequest(input *request) error {
	var header [4]byte
	if _, err := io.ReadFull(rawStdin{}, header[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size == 0 || size > requestLimit {
		return fmt.Errorf("invalid request frame size %d", size)
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(rawStdin{}, body); err != nil {
		return err
	}
	var extra [1]byte
	if n, err := (rawStdin{}).Read(extra[:]); n != 0 || !errors.Is(err, io.EOF) {
		return fmt.Errorf("trailing request bytes")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := checkJSON(decoder, 0); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("trailing request JSON")
	}
	decoder = json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	return decoder.Decode(input)
}

func checkJSON(decoder *json.Decoder, depth int) error {
	if depth > 1024 {
		return fmt.Errorf("request JSON exceeds depth bound")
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
				return fmt.Errorf("invalid/duplicate request JSON key %q", key)
			}
			seen[key] = true
			if err := checkJSON(decoder, depth+1); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := checkJSON(decoder, depth+1); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected request JSON delimiter")
	}
	_, err = decoder.Token()
	return err
}

func writeResult(response result) error {
	body, err := json.Marshal(response)
	if err != nil {
		return err
	}
	if len(body) == 0 || len(body) > resultLimit {
		return fmt.Errorf("result frame exceeds %d bytes", resultLimit)
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(body)))
	if _, err := os.Stdout.Write(header[:]); err != nil {
		return err
	}
	_, err = os.Stdout.Write(body)
	return err
}
