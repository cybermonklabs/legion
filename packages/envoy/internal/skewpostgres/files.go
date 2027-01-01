package skewpostgres

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	envFormOK      = "one line POSTGRES_PASSWORD=<32 hexadecimal digits>"
	envFormUnknown = "UNKNOWN (not one line POSTGRES_PASSWORD=<32 hexadecimal digits>)"
)

var (
	envForm        = regexp.MustCompile(`\APOSTGRES_PASSWORD=([0-9a-f]{32})\n\z`)
	passwordForm   = regexp.MustCompile(`\A[0-9a-f]{32}\z`)
	hexRun         = regexp.MustCompile(`[0-9A-Fa-f]{32}`)
	secretUserinfo = regexp.MustCompile(`(postgres(?:ql)?://[^/@:\s]+):[^/@\s]+@`)
)

func (w world) envFile(o startOptions, out *messages) (string, bool) {
	path := o.envFile
	if !filepath.IsAbs(path) || filepath.Base(path) != "postgres.env" {
		out.say("the env file must be an absolute path whose base name is postgres.env")
		return "", false
	}
	info, err := os.Lstat(path)
	if err != nil {
		out.say("cannot read the env file: %v", err)
		return "", false
	}
	if !info.Mode().IsRegular() {
		out.say("the env file %s is not a regular file: %s", path, info.Mode().Type())
		return "", false
	}
	password := ""
	if content, ok := readSame(path, info); ok {
		if match := envForm.FindSubmatch(content); match != nil {
			password = string(match[1])
		}
	}
	mode, form := unixMode(info.Mode()), envFormOK
	if password == "" {
		form = envFormUnknown
	}
	if err := writeEvidence(o.evidence, "env-file.txt", "env_file_mode="+mode+"\nenv_file_form="+form+"\n", password); err != nil {
		out.say("could not write the evidence env-file.txt: %v", err)
		return "", false
	}
	if mode != "600" {
		out.say("the env file must have mode 0600")
		return "", false
	}
	if password == "" {
		out.say("the env file must hold one line POSTGRES_PASSWORD=<32 hexadecimal digits>")
		return "", false
	}
	return password, true
}

func readSame(path string, info fs.FileInfo) ([]byte, bool) {
	file, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, false
	}
	content, err := io.ReadAll(io.LimitReader(file, 4096))
	return content, err == nil
}

func unixMode(mode fs.FileMode) string {
	bits := uint64(mode.Perm())
	for _, special := range []struct {
		mode fs.FileMode
		bit  uint64
	}{{fs.ModeSetuid, 0o4000}, {fs.ModeSetgid, 0o2000}, {fs.ModeSticky, 0o1000}} {
		if mode&special.mode != 0 {
			bits |= special.bit
		}
	}
	return strconv.FormatUint(bits, 8)
}

func privatePassword(private string) (string, bool) {
	file, err := os.Open(filepath.Join(private, "password"))
	if err != nil {
		return "", false
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, 4096))
	if err != nil {
		return "", false
	}
	line, _, _ := strings.Cut(string(content), "\n")
	return line, passwordForm.MatchString(line)
}

func verified(private, name string) bool {
	content, err := os.ReadFile(filepath.Join(private, "container"))
	return err == nil && strings.TrimRight(string(content), "\n") == name
}

func writeEvidence(dir, name, content, password string) error {
	if password != "" {
		content = strings.ReplaceAll(content, password, "[redacted]")
	}
	return writeFile(filepath.Join(dir, name), content, 0o644)
}

func writePrivate(dir, name, content string) error {
	return writeFile(filepath.Join(dir, name), content, 0o600)
}

func writeFile(path, content string, mode fs.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NONBLOCK, mode)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New(path + " is not a regular file")
	}
	if err == nil {
		err = file.Chmod(mode)
	}
	if err == nil {
		_, err = io.WriteString(file, content)
	}
	if closed := file.Close(); err == nil {
		err = closed
	}
	return err
}

type timeoutError struct{ limit time.Duration }

func (e timeoutError) Error() string { return "timed out after " + seconds(e.limit) }

func seconds(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) + " s"
}

func call[T any](ctx context.Context, limit time.Duration, do func(context.Context) (T, error)) (T, error) {
	bounded, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	type answer struct {
		value T
		err   error
	}
	answers := make(chan answer, 1)
	go func() {
		value, err := do(bounded)
		answers <- answer{value, err}
	}()
	settle := func(a answer) (T, error) {
		if a.err != nil && ctx.Err() == nil && bounded.Err() != nil {
			return a.value, timeoutError{limit}
		}
		return a.value, a.err
	}
	select {
	case a := <-answers:
		return settle(a)
	case <-bounded.Done():
		select {
		case a := <-answers:
			return settle(a)
		default:
		}
		var zero T
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		return zero, timeoutError{limit}
	}
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if len(line) > 300 {
		line = line[:300]
	}
	return strings.TrimSpace(line)
}

func dockerReason(err error, password string) string {
	text := err.Error()
	if password != "" {
		text = strings.ReplaceAll(text, password, "[redacted]")
	}
	return firstLine(text)
}

func queryReason(err error, password string) string {
	var timeout timeoutError
	if errors.As(err, &timeout) {
		return "the query " + timeout.Error()
	}
	text := err.Error()
	if password != "" {
		text = strings.ReplaceAll(text, password, "[redacted]")
	}
	text = secretUserinfo.ReplaceAllString(hexRun.ReplaceAllString(text, "[redacted]"), "${1}:[redacted]@")
	return "the query failed: " + firstLine(text)
}

func unknown(reason string) string {
	return "UNKNOWN (" + reason + ")"
}

func oneLine(value string) string {
	return strings.ReplaceAll(value, "\n", "; ")
}
