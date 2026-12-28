package id

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

func New() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func planted() { fmt.Printf("%d", "x") }

var _ = planted
