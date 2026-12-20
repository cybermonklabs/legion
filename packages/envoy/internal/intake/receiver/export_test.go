package receiver

import "time"

// WriteTimeout is the write deadline s's public server arms when net/http has read a request's
// headers.
func WriteTimeout(s *Server) time.Duration { return s.public.WriteTimeout }

// SetWriteTimeout makes d the write deadline of s's public server. It is called before Open.
func SetWriteTimeout(s *Server, d time.Duration) { s.public.WriteTimeout = d }
