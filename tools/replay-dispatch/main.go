// Command replay-dispatch forwards judge reads to a private historical replay socket.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	if err := forward(os.Getenv("OWNER_PROXY_REPLAY_SOCKET"), os.Getenv("OWNER_PROXY_REPLAY_ROUTE"), os.Args[1:]); err != nil {
		fmt.Fprint(os.Stderr, err)
		os.Exit(1)
	}
}

func forward(socket, route string, args []string) error {
	if !filepath.IsAbs(socket) || !strings.HasPrefix(route, "/historical-dispatch/") {
		return errors.New("Historical Dispatch needs its private replay socket")
	}
	form := url.Values{"arg": args}
	request, err := http.NewRequest(http.MethodPost, "http://localhost"+route, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Close = true
	conn, err := net.Dial("unix", socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := request.Write(conn); err != nil {
		return err
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if refused := response.Header.Get("X-Replay-Refusal"); refused != "" {
			return errors.New(refused)
		}
		return fmt.Errorf("Historical Dispatch returned HTTP %d", response.StatusCode)
	}
	_, err = io.Copy(os.Stdout, response.Body)
	return err
}
