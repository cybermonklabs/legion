package api

import (
	"encoding/json"
	"net/http"
)

// handleEncoded hands the writer json.Marshal's error of a value the request gives, an origin the
// census cannot read: its site stop holds the refusal, and the origin's pin and its kind's reason
// hold the origin.
func (s *server) handleEncoded(w http.ResponseWriter, r *http.Request) {
	var body any = r.Header.Get("Body")
	if _, err := json.Marshal(body); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeEncoded(input string) (*ruleAtCall, error) { return nil, nil }

// handleDecoded hands the writer json.Unmarshal's error, an origin of a kind no reason is written
// for, whose pin is not written either: the kind and the pin are each a fault.
func (s *server) handleDecoded(w http.ResponseWriter, r *http.Request) {
	var body any
	if err := json.Unmarshal([]byte(r.Header.Get("Body")), &body); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeDecoded(input string) (*ruleAtCall, error) { return nil, nil }
