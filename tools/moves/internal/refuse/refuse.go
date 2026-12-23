package refuse

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func Path(path string) string { return strconv.QuoteToASCII(path) }

func Paths(paths []string) string {
	var listed strings.Builder
	for i, path := range paths {
		if i > 0 {
			listed.WriteString(", ")
		}
		listed.WriteString(Path(path))
	}
	return listed.String()
}

type Refusal struct {
	Kind, Subject, Reason, Next string
}

func (r *Refusal) Error() string {
	subject := r.Subject
	if !utf8.ValidString(subject) || strings.ContainsFunc(subject, func(c rune) bool { return !unicode.IsPrint(c) }) {
		subject = strconv.Quote(subject)
	}
	return fmt.Sprintf("REFUSED [%s]: %s: %s", r.Kind, subject, r.Reason)
}

type Failure struct {
	What string
	Err  error
	Next string
}

func (f *Failure) Error() string { return f.What + ": " + f.Err.Error() }

func (f *Failure) Unwrap() error { return f.Err }

type retryKey struct{}

func WithRetry(ctx context.Context, command string) context.Context {
	return context.WithValue(ctx, retryKey{}, command)
}

func Retry(ctx context.Context) string {
	if command, ok := ctx.Value(retryKey{}).(string); ok {
		return "run `" + command + "` again"
	}
	return "run legion-carry again"
}

func Print(w io.Writer, err error) int {
	if err == nil {
		return 0
	}
	var refusal *Refusal
	if errors.As(err, &refusal) {
		_, _ = fmt.Fprintf(w, "legion-carry: %s\nNext: %s\n", refusal.Error(), refusal.Next)
		return 1
	}
	var failure *Failure
	if errors.As(err, &failure) {
		_, _ = fmt.Fprintf(w, "legion-carry: FAILED: %s\nNext: %s\n", failure.Error(), failure.Next)
		return 3
	}
	_, _ = fmt.Fprintf(w, "legion-carry: FAILED: %s\nNext: nothing was written; fix the cause above and run the same command again\n", err)
	return 1
}
