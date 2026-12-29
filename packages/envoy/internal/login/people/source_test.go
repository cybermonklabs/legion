package people_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestSourceReopensTheRealSignedPacket(t *testing.T) {
	t.Parallel()
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("the source test has no source path")
	}
	packet, err := os.ReadFile(filepath.Join(filepath.Dir(testcheckout.Runfile(self)), "../../../accesswire/testdata/signed-example.json"))
	if err != nil {
		t.Fatal(err)
	}
	var example struct {
		PublicKey jose.JSONWebKey     `json:"public_key"`
		Question  accesswire.Question `json:"question"`
		Answer    accesswire.Answer   `json:"answer"`
		Unknown   accesswire.Answer   `json:"answer_unknown"`
	}
	if err := json.Unmarshal(packet, &example); err != nil {
		t.Fatal(err)
	}
	public, ok := example.PublicKey.Key.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("fixture key = %T, want ECDSA public key", example.PublicKey.Key)
	}
	keys, err := accesswire.NewKeys(public)
	if err != nil {
		t.Fatal(err)
	}
	verdict, err := keys.Judge(example.Question, example.Answer, example.Question.Record)
	if err != nil || verdict.Outcome != accesswire.NewList {
		t.Fatalf("full fixture answer = %+v, %v", verdict, err)
	}
	source, err := people.OpenSource(verdict.Record.String(), verdict.Body, keys)
	if err != nil || source.Record.Hash() != verdict.Record.Hash() {
		t.Fatalf("reopened source = %+v, %v", source, err)
	}
	ana := rights.Subject{Person: "ana@example.com", Colleague: true, Scope: rights.ScopePerson, Granted: []string{"KITE"}}
	if err := source.Rights.Check(ana); err != nil {
		t.Errorf("real packet's named private-project authority refused: %v", err)
	}
	ana.Granted = []string{"WREN"}
	if err := source.Rights.Check(ana); !errors.Is(err, rights.ErrRenew) {
		t.Errorf("real packet's preparing project admitted an unnamed person: %v", err)
	}
	question := example.Question
	question.Record = verdict.Record
	withoutBody := example.Answer
	withoutBody.List = nil
	current, err := keys.Judge(question, withoutBody, source.Record)
	if err != nil || current.Outcome != accesswire.Current || len(current.Body) != 0 {
		t.Fatalf("same-hash packet = %+v, %v", current, err)
	}
	unknown, err := keys.Judge(example.Question, example.Unknown, example.Question.Record)
	if err != nil || unknown.Outcome.RenewsContact() {
		t.Fatalf("signed unknown renewed contact: %+v, %v", unknown, err)
	}
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherKeys, err := accesswire.NewKeys(&other.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name   string
		record string
		body   []byte
		keys   accesswire.Keys
	}{
		{"missing record", "", verdict.Body, keys},
		{"malformed record", "not-a-record", verdict.Body, keys},
		{"unconfigured signer", verdict.Record.String(), verdict.Body, otherKeys},
		{"changed body", verdict.Record.String(), bytes.Replace(verdict.Body, []byte("ana@example.com"), []byte("eve@example.com"), 1), keys},
		{"missing body", verdict.Record.String(), nil, keys},
	} {
		t.Run(row.name, func(t *testing.T) {
			unreadable, err := people.OpenSource(row.record, row.body, row.keys)
			if !errors.Is(err, people.ErrSource) {
				t.Fatalf("unreadable stored source = %v, want ErrSource", err)
			}
			ana.Granted = []string{"KITE"}
			if err := unreadable.Rights.Check(ana); !errors.Is(err, rights.ErrNoList) {
				t.Errorf("unreadable source established authority: %v", err)
			}
		})
	}
}
