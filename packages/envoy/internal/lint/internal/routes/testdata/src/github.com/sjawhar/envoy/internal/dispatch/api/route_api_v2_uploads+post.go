package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row POST "/uploads" (*api.server).uploadV2 multipart body=bodyUpload request=api.uploadInput in route_api_v2_uploads+post.go | POST /api/v1/uploads keyed, POST /api/v2/uploads keyed v2bound\E$`
	return routeRow{
		Method:  http.MethodPost,
		Pattern: "/uploads",
		Caller:  callerRule{Kind: callerPerson},
		Sight:   sightPath,
		Handler: s.uploadV2,
		Body:    requestBody{Kind: bodyUpload, Type: uploadInput{}},
		Shape:   routeShape{Status: http.StatusCreated, Request: quiesceInput{}},
	}
})
