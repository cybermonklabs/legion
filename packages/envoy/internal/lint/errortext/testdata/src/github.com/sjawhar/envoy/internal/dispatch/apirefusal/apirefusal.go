package apirefusal

import "net/http"

func Write(http.ResponseWriter, *http.Request, int, string, string)        {}
func WriteAt(http.ResponseWriter, *http.Request, int, string, int, string) {}
func WriteBody(w http.ResponseWriter, r *http.Request, version int, code string, status int, build func(string) any) {
	_ = build(code)
}
func Render(version int, code, message string) (int, []byte) { return 400, []byte(message) }
