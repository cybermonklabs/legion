// Command sshgit is an SSH server on loopback that serves git pushes and fetches of the
// repositories under one directory, for tests of code that pushes over SSH with pinned host keys
// and needs no network: .github/scripts/release-push.test.sh's host-key cases.
//
//	sshgit -root DIR -authorized FILE -ready FILE -log FILE
//
// It listens on 127.0.0.1 on a port the kernel picks, with an ed25519 host key it makes at start.
// It accepts one client key, the public key in -authorized, and no password or other method. Once
// it listens it writes -ready, two lines: its address (127.0.0.1:PORT) and its host key in
// known_hosts form (ssh-ed25519 AAAA...), renamed into place so a reader never sees half of it.
// It appends one line to -log for each client key offered and each command run, so a test can
// tell a client that never logged in from one that was refused. A session may run only
// git-receive-pack or git-upload-pack on a repository under -root, which git runs there. It serves
// until it is killed.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
)

func main() {
	root := flag.String("root", "", "the directory whose repositories it serves")
	authorized := flag.String("authorized", "", "the one client public key it accepts, in authorized_keys form")
	ready := flag.String("ready", "", "the file it writes its address and host key to once it listens")
	logPath := flag.String("log", "", "the file it appends each offered key and each command to")
	flag.Parse()
	if err := serve(*root, *authorized, *ready, *logPath); err != nil {
		fmt.Fprintln(os.Stderr, "sshgit:", err)
		os.Exit(1)
	}
}

func serve(root, authorized, ready, logPath string) error {
	if root == "" || authorized == "" || ready == "" || logPath == "" {
		return errors.New("usage: sshgit -root DIR -authorized FILE -ready FILE -log FILE")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	text, err := os.ReadFile(authorized)
	if err != nil {
		return err
	}
	allowed, _, _, _, err := ssh.ParseAuthorizedKey(text)
	if err != nil {
		return fmt.Errorf("%s: %w", authorized, err)
	}
	logFile, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	var logMu sync.Mutex
	record := func(format string, args ...any) {
		logMu.Lock()
		defer logMu.Unlock()
		fmt.Fprintf(logFile, format+"\n", args...)
	}
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		return err
	}
	config := &ssh.ServerConfig{
		PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), allowed.Marshal()) {
				record("key %s accepted for %s", ssh.FingerprintSHA256(key), meta.User())
				return &ssh.Permissions{}, nil
			}
			record("key %s refused for %s", ssh.FingerprintSHA256(key), meta.User())
			return nil, errors.New("not the authorized key")
		},
	}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	hostKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	partial := ready + ".partial"
	if err := os.WriteFile(partial, []byte(listener.Addr().String()+"\n"+hostKey+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.Rename(partial, ready); err != nil {
		return err
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		go handle(conn, config, root, record)
	}
}

func handle(conn net.Conn, config *ssh.ServerConfig, root string, record func(string, ...any)) {
	defer conn.Close()
	server, channels, requests, err := ssh.NewServerConn(conn, config)
	if err != nil {
		record("connection ended before a login: %v", err)
		return
	}
	defer server.Close()
	go ssh.DiscardRequests(requests)
	for newChannel := range channels {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		channel, channelRequests, err := newChannel.Accept()
		if err != nil {
			continue
		}
		go session(channel, channelRequests, root, record)
	}
}

// session runs the one exec request a git client makes, and refuses any other request.
func session(channel ssh.Channel, requests <-chan *ssh.Request, root string, record func(string, ...any)) {
	defer channel.Close()
	for request := range requests {
		if request.Type != "exec" {
			_ = request.Reply(false, nil)
			continue
		}
		var payload struct{ Command string }
		if err := ssh.Unmarshal(request.Payload, &payload); err != nil {
			_ = request.Reply(false, nil)
			return
		}
		record("command %s", payload.Command)
		program, repository, err := gitCommand(payload.Command, root)
		if err != nil {
			_ = request.Reply(true, nil)
			fmt.Fprintln(channel.Stderr(), "sshgit:", err)
			exit(channel, 1)
			return
		}
		_ = request.Reply(true, nil)
		cmd := exec.Command("git", program, repository)
		cmd.Stdin = channel
		cmd.Stdout = channel
		cmd.Stderr = channel.Stderr()
		status := 0
		if err := cmd.Run(); err != nil {
			status = 1
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				status = exitErr.ExitCode()
			}
		}
		exit(channel, status)
		return
	}
}

// gitCommand reads `git-receive-pack '<path>'` or `git-upload-pack '<path>'` into git's
// subcommand and a repository path under root.
func gitCommand(command, root string) (string, string, error) {
	name, quoted, ok := strings.Cut(command, " ")
	program := map[string]string{"git-receive-pack": "receive-pack", "git-upload-pack": "upload-pack"}[name]
	if !ok || program == "" || len(quoted) < 2 || quoted[0] != '\'' || quoted[len(quoted)-1] != '\'' {
		return "", "", fmt.Errorf("not a git push or fetch: %q", command)
	}
	repository := filepath.Clean(quoted[1 : len(quoted)-1])
	if !strings.HasPrefix(repository, root+string(filepath.Separator)) {
		return "", "", fmt.Errorf("%s is not under %s", repository, root)
	}
	return program, repository, nil
}

// exit sends the client the command's exit status; session's deferred Close then ends the
// channel.
func exit(channel ssh.Channel, status int) {
	var payload [4]byte
	binary.BigEndian.PutUint32(payload[:], uint32(status))
	_, _ = channel.SendRequest("exit-status", false, payload[:])
}
