package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/uploads", Handler: s.uploadV2, Body: requestBody{Kind: bodyUpload, Type: uploadInput{}}}
})
