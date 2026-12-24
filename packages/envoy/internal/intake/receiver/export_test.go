package receiver

import "time"

func SetWriteTimeout(s *Server, d time.Duration) { s.public.WriteTimeout = d }
