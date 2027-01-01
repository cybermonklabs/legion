//go:build testhooks

package processcontrol

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"sync"
)

type Client struct {
	gate                  chan struct{}
	configure             sync.Mutex
	configured            bool
	read, write           *os.File
	childRead, childWrite *os.File
	answers               *bufio.Scanner
	started               sync.Once
	closed                sync.Once
}

func New() *Client {
	client := &Client{gate: make(chan struct{}, 1)}
	client.gate <- struct{}{}
	return client
}

func (client *Client) Configure(command *exec.Cmd) error {
	client.configure.Lock()
	defer client.configure.Unlock()
	if client.configured || command.Process != nil {
		return errors.New("the private control must configure one process before it starts")
	}
	childRead, write, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("make the private control request pipe: %w", err)
	}
	read, childWrite, err := os.Pipe()
	if err != nil {
		_ = childRead.Close()
		_ = write.Close()
		return fmt.Errorf("make the private control answer pipe: %w", err)
	}
	client.read, client.write = read, write
	client.childRead, client.childWrite = childRead, childWrite
	client.answers = bufio.NewScanner(read)
	client.answers.Buffer(make([]byte, 4096), messageBytes)
	fd := 3 + len(command.ExtraFiles)
	command.Env = append(command.Environ(), DescriptorsEnv+"="+strconv.Itoa(fd)+","+strconv.Itoa(fd+1))
	command.ExtraFiles = append(command.ExtraFiles, childRead, childWrite)
	client.configured = true
	return nil
}

func (client *Client) Ready(ctx context.Context) error {
	if !client.configured {
		return errors.New("the private control has not configured a process")
	}
	client.started.Do(func() {
		_ = client.childRead.Close()
		_ = client.childWrite.Close()
	})
	answer, err := client.call(ctx, request{Operation: "metadata"})
	if err != nil {
		return err
	}
	if answer.Build == "" {
		return errors.New("the process answered no release build")
	}
	return nil
}

func (client *Client) ReleaseBuild(ctx context.Context) (string, error) {
	answer, err := client.call(ctx, request{Operation: "metadata"})
	return answer.Build, err
}

func (client *Client) ReleasePasses(ctx context.Context) ([]string, error) {
	answer, err := client.call(ctx, request{Operation: "metadata"})
	return answer.Passes, err
}

func (client *Client) QuestionMapAAD(ctx context.Context, tag string) ([]byte, error) {
	answer, err := client.call(ctx, request{Operation: "question-map-context", Tag: tag})
	return answer.AAD, err
}

func (client *Client) call(ctx context.Context, call request) (response, error) {
	select {
	case <-ctx.Done():
		return response{}, ctx.Err()
	case <-client.gate:
	}
	defer func() { client.gate <- struct{}{} }()
	if err := ctx.Err(); err != nil {
		return response{}, err
	}
	if !client.configured {
		return response{}, errors.New("the private control has not configured a process")
	}
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stop()
	fail := func(err error) (response, error) {
		_ = client.Close()
		if ctx.Err() != nil {
			return response{}, ctx.Err()
		}
		return response{}, err
	}
	if err := json.NewEncoder(client.write).Encode(call); err != nil {
		return fail(fmt.Errorf("send the private control request: %w", err))
	}
	if !client.answers.Scan() {
		err := client.answers.Err()
		if err == nil {
			err = errors.New("the private control ended before answering")
		}
		return fail(err)
	}
	var answer response
	if err := json.Unmarshal(client.answers.Bytes(), &answer); err != nil {
		return fail(errors.New("the private control answer is invalid"))
	}
	if answer.Error != "" {
		return response{}, errors.New(answer.Error)
	}
	return answer, nil
}

func (client *Client) Close() error {
	client.closed.Do(func() {
		for _, file := range []*os.File{client.read, client.write, client.childRead, client.childWrite} {
			if file != nil {
				_ = file.Close()
			}
		}
	})
	return nil
}
