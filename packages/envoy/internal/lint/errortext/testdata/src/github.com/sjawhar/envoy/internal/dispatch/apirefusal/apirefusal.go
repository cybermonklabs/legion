package apirefusal

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type Version int

const V1 Version = 1

func Write(http.ResponseWriter, *http.Request, Version, apicode.Code, string)        {}
func WriteAt(http.ResponseWriter, *http.Request, Version, apicode.Code, int, string) {}
func WriteBody(w http.ResponseWriter, r *http.Request, version Version, code apicode.Code, status int, build func(string) any) {
	_ = build(string(code))
}
func Render(version Version, code apicode.Code, message string) (int, []byte) {
	return 400, []byte(message)
}
