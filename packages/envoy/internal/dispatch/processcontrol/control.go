//go:build testhooks

package processcontrol

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
)

const DescriptorsEnv = "TEST_PROCESS_CONTROL_FDS"
const messageBytes = 8 << 20

type Metadata struct {
	Build  string   `json:"build"`
	Passes []string `json:"passes"`
}

type request struct {
	Operation string `json:"operation"`
	Tag       string `json:"tag,omitempty"`
}

type response struct {
	Metadata
	AAD   []byte `json:"aad,omitempty"`
	Error string `json:"error,omitempty"`
}

func Start(raw string, metadata func() (Metadata, error)) error {
	if raw == "" {
		return nil
	}
	input, output, found := strings.Cut(raw, ",")
	readFD, readErr := strconv.Atoi(input)
	writeFD, writeErr := strconv.Atoi(output)
	if !found || readErr != nil || writeErr != nil || readFD < 3 || writeFD < 3 || readFD == writeFD {
		return errors.New("the private control descriptors are invalid")
	}
	syscall.CloseOnExec(readFD)
	syscall.CloseOnExec(writeFD)
	reader := os.NewFile(uintptr(readFD), "dispatch-private-control-read")
	writer := os.NewFile(uintptr(writeFD), "dispatch-private-control-write")
	processObserver = newObserver()
	go func() {
		defer reader.Close()
		defer writer.Close()
		_ = serve(reader, writer, processObserver, metadata)
	}()
	return nil
}

func serve(reader io.Reader, writer io.Writer, observer *observer, metadata func() (Metadata, error)) error {
	lines := bufio.NewScanner(reader)
	lines.Buffer(make([]byte, 4096), messageBytes)
	encoder := json.NewEncoder(writer)
	for lines.Scan() {
		var call request
		var answer response
		if err := json.Unmarshal(lines.Bytes(), &call); err != nil {
			answer.Error = "the private control request is invalid"
		} else {
			switch call.Operation {
			case "metadata":
				value, err := metadata()
				if err != nil {
					answer.Error = "the process could not read its release metadata"
				} else {
					answer.Metadata = value
				}
			case "question-map-context":
				value, err := observer.aadFor(call.Tag)
				if err != nil {
					answer.Error = err.Error()
				} else {
					answer.AAD = value
				}
			default:
				answer.Error = "the private control operation is unknown"
			}
		}
		if err := encoder.Encode(answer); err != nil {
			return fmt.Errorf("write the private control answer: %w", err)
		}
	}
	return lines.Err()
}
