package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

const (
	sealedTries       = 6
	sealedTryLimit    = 2 * time.Minute
	sealedTokenMargin = 225 * time.Second
)

type sealedServices struct {
	storage, secrets, metadata string
	rangeBytes                 int64
	pause                      time.Duration
}

var sealedGoogle = sealedServices{
	storage:    "https://storage.googleapis.com",
	secrets:    "https://secretmanager.googleapis.com",
	metadata:   "http://metadata.google.internal",
	rangeBytes: 8 << 20,
	pause:      time.Second,
}

type sealedClient struct {
	sealedServices
	http *http.Client

	mu      sync.Mutex
	token   string
	renewAt time.Time
}

type sealedObject struct {
	name             string
	size, generation int64
	keySHA256        string
}

type sealedAnswer struct {
	what   string
	status int
}

func (e sealedAnswer) Error() string {
	return fmt.Sprintf("%s: the answer is %d %s", e.what, e.status, http.StatusText(e.status))
}

func newSealedClient(services sealedServices) *sealedClient {
	oneConnectionEach := new(http.Protocols)
	oneConnectionEach.SetHTTP1(true)
	return &sealedClient{sealedServices: services, http: &http.Client{
		Transport:     &http.Transport{Protocols: oneConnectionEach, MaxIdleConnsPerHost: 64, IdleConnTimeout: time.Minute},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *sealedClient) tries(ctx context.Context, try func(context.Context) error) error {
	pause := c.pause
	for n := 1; ; n++ {
		limited, cancel := context.WithTimeout(ctx, sealedTryLimit)
		err := try(limited)
		cancel()
		var answer sealedAnswer
		refused := errors.As(err, &answer) && answer.status < http.StatusInternalServerError
		switch {
		case err == nil:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case refused:
			return err
		case n == sealedTries:
			return fmt.Errorf("%w (try %d of %d)", err, n, sealedTries)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
		pause *= 2
	}
}

func (c *sealedClient) get(ctx context.Context, what, address string, header http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", what, err)
	}
	req.Header = header
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", what, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_ = resp.Body.Close()
		return nil, sealedAnswer{what: what, status: resp.StatusCode}
	}
	return resp, nil
}

func (c *sealedClient) send(ctx context.Context, what, address string, header http.Header) (*http.Response, error) {
	token, err := c.bearer(ctx, "")
	if err != nil {
		return nil, err
	}
	header.Set("Authorization", "Bearer "+token)
	resp, err := c.get(ctx, what, address, header)
	var answer sealedAnswer
	if !errors.As(err, &answer) || answer.status != http.StatusUnauthorized {
		return resp, err
	}
	if token, err = c.bearer(ctx, token); err != nil {
		return nil, err
	}
	header.Set("Authorization", "Bearer "+token)
	return c.get(ctx, what, address, header)
}

func (c *sealedClient) bearer(ctx context.Context, refused string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && c.token != refused && time.Now().Before(c.renewAt) {
		return c.token, nil
	}
	const what = "ask the metadata server for an access token"
	resp, err := c.get(ctx, what, c.metadata+"/computeMetadata/v1/instance/service-accounts/default/token", http.Header{"Metadata-Flavor": {"Google"}})
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil || answer.AccessToken == "" {
		return "", errors.New(what + ": the answer holds none")
	}
	c.token = answer.AccessToken
	c.renewAt = time.Now().Add(time.Duration(answer.ExpiresIn)*time.Second - sealedTokenMargin)
	return c.token, nil
}

func (c *sealedClient) ask(ctx context.Context, what, address string, answer any) error {
	var body []byte
	if err := c.tries(ctx, func(ctx context.Context) error {
		resp, err := c.send(ctx, what, address, http.Header{})
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if body, err = io.ReadAll(resp.Body); err != nil {
			return fmt.Errorf("%s: %v", what, err)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := json.Unmarshal(body, answer); err != nil {
		return errors.New(what + ": the answer does not decode")
	}
	return nil
}

func (c *sealedClient) secret(ctx context.Context, version string) ([]byte, error) {
	var answer struct {
		Payload struct {
			Data []byte `json:"data"`
		} `json:"payload"`
	}
	err := c.ask(ctx, "read "+version, c.secrets+"/v1/"+version+":access", &answer)
	return answer.Payload.Data, err
}

func (c *sealedClient) list(ctx context.Context, bucket, prefix string) ([]sealedObject, error) {
	var objects []sealedObject
	query := url.Values{"prefix": {prefix}, "fields": {"nextPageToken,items(name,size,generation,customerEncryption)"}}
	for {
		var page struct {
			NextPageToken string `json:"nextPageToken"`
			Items         []struct {
				Name               string `json:"name"`
				Size               int64  `json:"size,string"`
				Generation         int64  `json:"generation,string"`
				CustomerEncryption struct {
					KeySHA256 string `json:"keySha256"`
				} `json:"customerEncryption"`
			} `json:"items"`
		}
		if err := c.ask(ctx, "list gs://"+bucket+"/"+prefix, c.storage+"/storage/v1/b/"+url.PathEscape(bucket)+"/o?"+query.Encode(), &page); err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			objects = append(objects, sealedObject{name: item.Name, size: item.Size, generation: item.Generation, keySHA256: item.CustomerEncryption.KeySHA256})
		}
		if page.NextPageToken == "" {
			return objects, nil
		}
		query.Set("pageToken", page.NextPageToken)
	}
}

type sealedBucket struct {
	client *sealedClient
	name   string
	key    sealedKey
}

func (b *sealedBucket) fill(ctx context.Context, object sealedObject, from int64, into []byte) error {
	have := 0
	return b.client.tries(ctx, func(ctx context.Context) error {
		n, err := b.fetch(ctx, object, from+int64(have), into[have:])
		have += n
		return err
	})
}

func (b *sealedBucket) fetch(ctx context.Context, object sealedObject, from int64, into []byte) (int, error) {
	what := "read gs://" + b.name + "/" + object.name
	last := from + int64(len(into)) - 1
	header := b.key.header()
	header.Set("Range", fmt.Sprintf("bytes=%d-%d", from, last))
	resp, err := b.client.send(ctx, what, b.client.storage+"/storage/v1/b/"+url.PathEscape(b.name)+"/o/"+url.PathEscape(object.name)+
		"?alt=media&ifGenerationMatch="+strconv.FormatInt(object.generation, 10), header)
	if err != nil {
		return 0, b.explain(object, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if got, want := resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-%d/%d", from, last, object.size); resp.StatusCode != http.StatusPartialContent || got != want {
		return 0, fmt.Errorf("%s: the answer is %d with the range %q, not 206 with %q", what, resp.StatusCode, got, want)
	}
	n, err := io.ReadFull(resp.Body, into)
	if err != nil {
		return n, fmt.Errorf("%s: the transfer broke at byte %d: %v", what, from+int64(n), err)
	}
	return n, nil
}

func (b *sealedBucket) explain(object sealedObject, err error) error {
	var answer sealedAnswer
	if !errors.As(err, &answer) {
		return err
	}
	switch {
	case answer.status == http.StatusPreconditionFailed:
		return fmt.Errorf("%w: its generation is no longer %d, so it is not the object that the restore checked", err, object.generation)
	case answer.status == http.StatusNotFound:
		return fmt.Errorf("%w: the bucket listed it at the restore's start", err)
	case answer.status == http.StatusBadRequest && object.keySHA256 == "":
		return fmt.Errorf("%w: the bucket lists no customer's key for it, so who may read the bucket can read it without one", err)
	case answer.status == http.StatusBadRequest && object.keySHA256 != b.key.sha256:
		return fmt.Errorf("%w: it is sealed with another key than the one given", err)
	}
	return err
}

type sealedRange struct {
	bytes []byte
	err   error
}

type sealedReader struct {
	ctx     context.Context
	cancel  context.CancelFunc
	ranges  chan chan sealedRange
	current []byte
	broken  error
}

func (b *sealedBucket) open(ctx context.Context, object sealedObject, from, to int64, ahead int) *sealedReader {
	ctx, cancel := context.WithCancel(ctx)
	r := &sealedReader{ctx: ctx, cancel: cancel, ranges: make(chan chan sealedRange, ahead)}
	go func() {
		defer close(r.ranges)
		for at := from; at < to; at += b.client.rangeBytes {
			next := make(chan sealedRange, 1)
			select {
			case r.ranges <- next:
			case <-ctx.Done():
				return
			}
			go func() {
				into := make([]byte, min(b.client.rangeBytes, to-at))
				if err := b.fill(ctx, object, at, into); err != nil {
					next <- sealedRange{err: err}
					return
				}
				next <- sealedRange{bytes: into}
			}()
		}
	}()
	return r
}

func (r *sealedReader) Read(p []byte) (int, error) {
	for len(r.current) == 0 {
		if r.broken != nil {
			return 0, r.broken
		}
		next, more := <-r.ranges
		if !more {
			if r.broken = r.ctx.Err(); r.broken != nil {
				return 0, r.broken
			}
			return 0, io.EOF
		}
		got := <-next
		r.current, r.broken = got.bytes, got.err
	}
	n := copy(p, r.current)
	r.current = r.current[n:]
	return n, nil
}

func (r *sealedReader) Close() error {
	r.cancel()
	return nil
}

func (r *sealedReader) cause(err error) error {
	if r.broken != nil {
		return r.broken
	}
	return err
}
