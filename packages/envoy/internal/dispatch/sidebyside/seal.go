package sidebyside

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// GitHubConnection names the row of github_connections that holds a sealed token, as the seal binds it.
type GitHubConnection struct {
	Issuer, Subject, UserID string
}

// OpenGitHubToken opens a token of kind (access or refresh) that a server stored for the connection of,
// sealed under key and a random nonce (store.GitHubConnections). A token that a server could not open
// for that connection and kind does not open here.
func OpenGitHubToken(key []byte, kind string, of GitHubConnection, sealed string) (string, error) {
	encoded, ok := strings.CutPrefix(sealed, "gh1:")
	if !ok {
		return "", errors.New("the stored token is not sealed")
	}
	held, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("the sealed token is not base64url: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("the key of the sealed tokens: %w", err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return "", fmt.Errorf("the key of the sealed tokens: %w", err)
	}
	owner := strconv.Itoa(len(of.Issuer)) + ":" + of.Issuer + strconv.Itoa(len(of.Subject)) + ":" + of.Subject + ":" + of.UserID
	token, err := aead.Open(nil, nil, held, []byte(kind+"\x00"+owner))
	if err != nil {
		return "", fmt.Errorf("the sealed token does not open for its connection and kind: %w", err)
	}
	return string(token), nil
}
