package onesource

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ErrListTooOld says that no list of public projects reaches to the end of what comes next: there is
// none, it is not one, or it was read more than 24 hours before that end.
var ErrListTooOld = Refuse("no list of public projects reaches to the end of what comes next")

// ErrNotPublic is the kind of error that NotPublic gives. Every clone of the copy has it.
var ErrNotPublic = Refuse("a project of the clone is not public in production now")

// NotPublic refuses a clone of which some projects are not public in production now.
func NotPublic(projects int) error {
	return failure{said: fmt.Sprintf("projects of the clone that are not public in production now: %d", projects), cause: ErrNotPublic}
}

const (
	publicKey     = "public-projects.json"
	lookForPublic = 10 * time.Minute
	verbTakes     = time.Hour
)

func (t *There) public(ctx context.Context, lasting time.Duration) error {
	for told := false; ; told = true {
		err := t.listed(ctx)
		if err == nil {
			err = t.StillPublic(ctx, t.config.ConnString(), t.publicFile(), time.Now().Add(lasting))
		}
		if !errors.Is(err, ErrListTooOld) {
			return err
		}
		if !told {
			t.Log.Say("waiting for a newer list of the public projects", Name("configmap", Word(t.Public)))
		}
		if err := pause(ctx, t.lookEvery()); err != nil {
			return err
		}
	}
}

func (t *There) lookEvery() time.Duration {
	if t.LookEvery > 0 {
		return t.LookEvery
	}
	return lookForPublic
}

func (t *There) publicFile() string { return filepath.Join(t.Dir, publicKey) }

func (t *There) listed(ctx context.Context) error {
	raw, err := t.got(ctx, "get", "configmap", t.Public, "-o", "json")
	if notThere(err) {
		return ErrListTooOld
	}
	if err != nil {
		return Fail("the list of the public projects", err)
	}
	var object struct {
		Data       map[string]string `json:"data"`
		BinaryData map[string]string `json:"binaryData"`
	}
	if err := json.Unmarshal(raw, &object); err != nil {
		return Fail("the list of the public projects", err)
	}
	list := []byte(object.Data[publicKey])
	if packed := object.BinaryData[publicKey]; packed != "" {
		if list, err = base64.StdEncoding.DecodeString(packed); err != nil {
			return Fail("the list of the public projects", err)
		}
	}
	if err := os.WriteFile(t.publicFile(), list, 0o600); err != nil {
		return Fail("the list of the public projects", err)
	}
	return nil
}
