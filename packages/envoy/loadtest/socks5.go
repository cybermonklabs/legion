package main

import (
	"errors"
	"io"
	"net"
	"slices"
	"time"
)

func acceptSOCKS5(client net.Conn) (net.Conn, error) {
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	var greeting [2]byte
	if _, err := io.ReadFull(client, greeting[:]); err != nil {
		return nil, err
	}
	if greeting[0] != 5 || greeting[1] == 0 {
		return nil, errors.New("invalid SOCKS5 greeting")
	}
	methods := make([]byte, int(greeting[1]))
	if _, err := io.ReadFull(client, methods); err != nil {
		return nil, err
	}
	if !slices.Contains(methods, byte(0)) {
		_, _ = client.Write([]byte{5, 255})
		return nil, errors.New("SOCKS5 requires no-auth method")
	}
	if _, err := client.Write([]byte{5, 0}); err != nil {
		return nil, err
	}
	var request [4]byte
	if _, err := io.ReadFull(client, request[:]); err != nil {
		return nil, err
	}
	if request[0] != 5 || request[1] != 1 || request[2] != 0 {
		return nil, errors.New("SOCKS5 supports CONNECT only")
	}
	target, err := socks5Address(client, request[3])
	if err != nil {
		return nil, err
	}
	server, err := net.DialTimeout("tcp", target, 5*time.Second)
	if err != nil {
		_, _ = client.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		return nil, err
	}
	if _, err := client.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		_ = server.Close()
		return nil, err
	}
	_ = client.SetDeadline(time.Time{})
	return server, nil
}
