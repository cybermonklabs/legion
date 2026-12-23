package gitblob

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
)

func Read(run func(stdin io.Reader, args ...string) ([]byte, error), names, ids []string) ([][]byte, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out, err := run(strings.NewReader(strings.Join(ids, "\n")+"\n"), "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	texts := make([][]byte, len(ids))
	for i, id := range ids {
		header, rest, _ := bytes.Cut(out, []byte("\n"))
		fields := strings.Fields(string(header))
		if len(fields) != 3 || fields[0] != id || fields[1] != "blob" {
			return nil, fmt.Errorf("%s: git cat-file --batch answered %q for the blob %s", names[i], header, id)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || size >= len(rest) || rest[size] != '\n' {
			return nil, fmt.Errorf("%s: git cat-file --batch answered %q for the blob %s and %d bytes after it", names[i], header, id, len(rest))
		}
		texts[i], out = rest[:size:size], rest[size+1:]
	}
	return texts, nil
}
