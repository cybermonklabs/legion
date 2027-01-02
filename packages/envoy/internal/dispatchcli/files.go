package dispatchcli

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
	"golang.org/x/text/encoding/unicode"
)

const textFileLimit = 1_048_576

type fileReader struct {
	stdin io.Reader
	open  func(string) (io.ReadCloser, error)
}

func (f fileReader) readFile(flag, path string, limit int64) ([]byte, error) {
	reader := f.stdin
	if path != "-" && !stdinPath(path) {
		open := f.open
		if open == nil {
			open = func(name string) (io.ReadCloser, error) { return os.Open(name) }
		}
		file, err := open(path)
		if err != nil {
			return nil, clikit.Usage(fmt.Sprintf("--%s: %v", flag, err))
		}
		defer file.Close()
		reader = file
	}
	if reader == nil {
		reader = os.Stdin
	}
	body, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, clikit.Usage(fmt.Sprintf("--%s: could not read %q: %v", flag, path, err))
	}
	if int64(len(body)) > limit {
		return nil, clikit.Usage(fmt.Sprintf("--%s: input exceeds the limit of %d bytes.", flag, limit))
	}
	return body, nil
}

func stdinPath(value string) bool {
	return value == "/dev/stdin" || value == "/dev/fd/0" || value == "/proc/self/fd/0"
}

func bareDash(flag string) string {
	return fmt.Sprintf(`--%s - sends the one character "-". --%s-file <path> reads --%s from a file, and --%s-file - reads it from stdin. One flag of a call may read stdin.`, flag, flag, flag, flag)
}

func bareDashes(problems []string) error {
	refusal := clikit.Usage(problems...)
	refusal.Bare = true
	return refusal
}

func refuseBareDashes(cmd *cobra.Command, words []string) error {
	call := callArgs(cmd, words)
	var problems []string
	seen := make(map[string]bool)
	for i := 0; i < len(call); i++ {
		if call[i] == "--" {
			break
		}
		if !strings.HasPrefix(call[i], "--") {
			continue
		}
		name, value, inline := strings.Cut(call[i][2:], "=")
		flag := cmd.Flags().Lookup(name)
		if flag == nil {
			continue
		}
		if !inline {
			if flag.NoOptDefVal != "" || i+1 == len(call) {
				continue
			}
			i++
			value = call[i]
		}
		if value == "-" && !seen[name] && cmd.Flags().Lookup(name+"-file") != nil {
			seen[name] = true
			problems = append(problems, bareDash(name))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return bareDashes(problems)
}

// ReadTextValue applies the text flag policy using the supplied byte reader for the file form.
func ReadTextValue(flag, inline, file string, readFile func(flag, path string, limit int64) ([]byte, error)) (string, error) {
	flag = strings.TrimPrefix(flag, "--")
	if file == "" {
		switch inline {
		case "-":
			return "", bareDashes([]string{bareDash(flag)})
		case "/dev/stdin", "/dev/fd/0", "/proc/self/fd/0":
			return "", clikit.Usage(fmt.Sprintf("--%s names standard input. Use --%s-file - to read it.", flag, flag))
		}
	} else {
		body, err := readFile(flag+"-file", file, textFileLimit)
		if err != nil {
			return "", err
		}
		inline = string(body)
	}
	if flag == "observed" {
		return observedText(inline), nil
	}
	if file != "" {
		flag += "-file"
	}
	if !utf8.ValidString(inline) || strings.IndexByte(inline, 0) >= 0 {
		return "", unstorableText(flag, inline)
	}
	return inline, nil
}

func observedText(text string) string {
	body := bytes.ReplaceAll([]byte(text), []byte{0}, []byte("\uFFFD"))
	out, _ := unicode.UTF8.NewDecoder().Bytes(body)
	return string(out)
}

func unstorableText(flag, text string) error {
	position := 1
	for at := 0; at < len(text); {
		value, width := utf8.DecodeRuneInString(text[at:])
		switch {
		case value == 0:
			return clikit.Failure(clikit.Problem{Code: "NUL_CHARACTER", Detail: fmt.Sprintf("--%s holds a NUL character (U+0000) at character %d, which Dispatch cannot store.", flag, position)})
		case value == utf8.RuneError && width == 1:
			return clikit.Failure(clikit.Problem{Code: "INVALID_UTF8", Detail: fmt.Sprintf("--%s holds a byte that is not UTF-8 (0x%02X) at character %d, which Dispatch cannot store.", flag, text[at], position)})
		case value > 0xffff:
			position++
		}
		position++
		at += width
	}
	return nil
}

func (f *runtimeFrame) ReadFile(path string, limit int64) ([]byte, error) {
	return fileReader{stdin: f.stdio.Stdin}.readFile("file", path, limit)
}

func (x *commandExec) ReadFile(flag, path string, limit int64) ([]byte, error) {
	flag = strings.TrimPrefix(flag, "--")
	body, err := fileReader{stdin: x.stdio.Stdin}.readFile(flag, path, limit)
	if err == nil && x.compoundWrite() {
		if x.fileInput == nil {
			x.fileInput = make(map[string][][]byte)
		}
		x.fileInput[flag] = append(x.fileInput[flag], bytes.Clone(body))
	}
	return body, err
}

func (x *commandExec) ReadText(flag, inline, file string) (string, error) {
	return ReadTextValue(flag, inline, file, x.ReadFile)
}
