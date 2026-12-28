package api

import "net/http"

type statusFirst struct{}

func (s *statusFirst) WriteJSON(status int, body any) {}

func refuseStatusFirst(s *statusFirst, body any) {
	s.WriteJSON(500, body)                 // want "a write of the error status 500 outside apirefusal"
	(*statusFirst).WriteJSON(s, 500, body) // want "a write of the error status 500 outside apirefusal"
	s.WriteJSON(http.StatusOK, body)
	(*statusFirst).WriteJSON(s, http.StatusOK, body)
}
