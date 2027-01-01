package redirects

import "net/http"

func Refused(client *http.Client) *http.Client {
	refusing := *client
	refusing.CheckRedirect = nil
	return &refusing
}
