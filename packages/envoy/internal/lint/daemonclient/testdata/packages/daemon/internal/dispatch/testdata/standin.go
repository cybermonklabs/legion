package testdata

import "net/http"

func Send(client *http.Client, request *http.Request) error {
	_, err := client.Do(request)
	return err
}
