package dispatchdaemon

import (
	"bytes"
	"errors"
	"os"
	"unicode/utf8"
)

const inputLimit = 1_048_576

// FileReader reads up to limit+1 bytes from path, or stdin for "-". It returns any over-limit byte so the command can report the flag and its bound.
type FileReader interface {
	ReadFile(path string, limit int64) ([]byte, error)
}

// Input holds a flag's inline or file form. A non-nil pointer means the flag was given, including for empty text.
type Input struct {
	Inline, File *string
}

func readInput(in Input, files FileReader, flag string) ([]byte, error) {
	switch {
	case in.Inline != nil && in.File != nil:
		return nil, usage("CONFLICTING_INPUT", "give either %s or %s-file", flag, flag)
	case in.Inline != nil:
		return []byte(*in.Inline), nil
	case in.File == nil:
		return nil, nil
	case files == nil:
		return nil, failure("FILE_READ_FAILED", "%s-file needs a file reader", flag)
	}
	data, err := files.ReadFile(*in.File, inputLimit)
	if len(data) > inputLimit {
		return nil, usage("FILE_TOO_LARGE", "%s-file reads at most 1,048,576 bytes", flag)
	}
	if err != nil {
		return nil, failure("FILE_READ_FAILED", "%s-file: %v", flag, underlyingFileError(err))
	}
	return data, nil
}

func underlyingFileError(err error) error {
	var path *os.PathError
	if errors.As(err, &path) {
		return path.Err
	}
	return err
}

func validateText(data []byte, flag string) error {
	if !utf8.Valid(data) {
		return failure("INVALID_UTF8", "%s must be UTF-8", flag)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return failure("NUL_CHARACTER", "%s must not contain a NUL character", flag)
	}
	return nil
}
