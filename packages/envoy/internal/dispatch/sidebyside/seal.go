package sidebyside

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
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

const sealedQuestionMapTag = `"qm3.`

// QuestionMapTagContext is the control server's answer to POST /question-map-tag: the associated
// data the server bound the question-map ETag to when it sealed or opened it.
type QuestionMapTagContext struct {
	AAD []byte `json:"aad"`
}

// IsQuestionMapTag reports whether an ETag value carries a question-map seal marker.
// Matching any occurrence ensures weak or misframed qm3. tags are refused by OpenQuestionMapTag
// rather than compared as opaque strings.
func IsQuestionMapTag(tag string) bool {
	return strings.Contains(tag, "qm3.")
}

// OpenQuestionMapTag authenticates a question-map ETag under key and aad and answers the JSON state
// it holds. Errors carry no key, associated data or plaintext.
func OpenQuestionMapTag(key, aad []byte, tag string) (json.RawMessage, error) {
	encoded, ok := strings.CutPrefix(tag, sealedQuestionMapTag)
	if !ok || !strings.HasSuffix(encoded, `"`) {
		return nil, errors.New("the question-map ETag has invalid framing")
	}
	if len(key) != 32 {
		return nil, errors.New("the question-map ETag needs a 32-byte key")
	}
	if len(aad) == 0 {
		return nil, errors.New("the question-map ETag needs its captured associated data")
	}
	held, err := base64.RawURLEncoding.DecodeString(strings.TrimSuffix(encoded, `"`))
	if err != nil {
		return nil, errors.New("the question-map ETag is not base64url")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("the question-map ETag key is invalid")
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, errors.New("the question-map ETag cipher is invalid")
	}
	plain, err := aead.Open(nil, nil, held, aad)
	if err != nil {
		return nil, errors.New("the question-map ETag does not open for its key and associated data")
	}
	var state struct {
		OwnerIssueKey   string `json:"oi"`
		OwnerArtifactID string `json:"oa"`
	}
	if len(plain) == 0 || plain[0] != '{' || json.Unmarshal(plain, &state) != nil {
		return nil, errors.New("the question-map ETag payload is malformed")
	}
	if state.OwnerIssueKey != "" && state.OwnerArtifactID != "" {
		return nil, errors.New("the question-map ETag names two owners")
	}
	return json.RawMessage(plain), nil
}
