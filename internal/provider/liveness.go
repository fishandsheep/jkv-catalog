package provider

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"time"
)

// CheckStatus is the outcome of probing one artifact URL. Unknown covers
// rate limits, auth walls, and transport errors: the producer must fail
// closed and keep such artifacts rather than prune on a guess.
type CheckStatus string

const (
	CheckAlive   CheckStatus = "alive"
	CheckDead    CheckStatus = "dead"
	CheckUnknown CheckStatus = "unknown"
)

// URLCheck is one URL's liveness result. RedirectHost is set when the final
// host after redirects differs from the requested host, so maintainers can
// review allowed_redirect_hosts deliberately.
type URLCheck struct {
	URL          string
	Status       CheckStatus
	Detail       string
	RedirectHost string
}

// Liveness probes download URLs with bounded concurrency and timeouts.
type Liveness struct {
	Client      *http.Client
	Concurrency int
	Timeout     time.Duration
}

// Check probes every URL and returns results in input order.
func (l Liveness) Check(ctx context.Context, urls []string) []URLCheck {
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	client := l.Client
	if client == nil {
		client = &http.Client{
			Timeout: timeout,
			CheckRedirect: func(_ *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return http.ErrUseLastResponse
				}
				return nil
			},
		}
	}
	fetch := &fetcher{client: client, retries: 1, sem: make(chan struct{}, maxInt(l.Concurrency, 4))}
	results, _ := Parallel(ctx, l.Concurrency, mapIndex(urls, func(u string) func(context.Context) (URLCheck, error) {
		return func(ctx context.Context) (URLCheck, error) {
			status, detail, redirect := fetch.checkURL(ctx, u, timeout)
			return URLCheck{URL: u, Status: status, Detail: detail, RedirectHost: redirect}, nil
		}
	}))
	return results
}

// checkURL probes with HEAD, then falls back to a ranged GET for servers that
// mishandle HEAD. Only 404/410 answers from the artifact host are definitive
// deaths; anything else stays Unknown.
func (f *fetcher) checkURL(ctx context.Context, rawURL string, timeout time.Duration) (CheckStatus, string, string) {
	f.acquire()
	defer f.release()
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return CheckUnknown, err.Error(), ""
	}
	request.Header.Set("User-Agent", userAgent)
	response, err := f.client.Do(request)
	if err != nil {
		return CheckUnknown, err.Error(), ""
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	switch {
	case response.StatusCode >= 200 && response.StatusCode < 300 || response.StatusCode == http.StatusPartialContent:
		return CheckAlive, response.Status, redirectHost(rawURL, response)
	case response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone:
		return f.rangedGet(ctx, rawURL)
	case response.StatusCode == http.StatusMethodNotAllowed,
		response.StatusCode == http.StatusForbidden,
		response.StatusCode == http.StatusUnauthorized:
		return f.rangedGet(ctx, rawURL)
	default:
		return CheckUnknown, response.Status, redirectHost(rawURL, response)
	}
}

func (f *fetcher) rangedGet(ctx context.Context, rawURL string) (CheckStatus, string, string) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return CheckUnknown, err.Error(), ""
	}
	request.Header.Set("User-Agent", userAgent)
	request.Header.Set("Range", "bytes=0-0")
	response, err := f.client.Do(request)
	if err != nil {
		return CheckUnknown, err.Error(), ""
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	switch {
	case response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone:
		return CheckDead, response.Status, ""
	case response.StatusCode >= 200 && response.StatusCode < 300 || response.StatusCode == http.StatusPartialContent:
		return CheckAlive, response.Status, redirectHost(rawURL, response)
	default:
		return CheckUnknown, response.Status, redirectHost(rawURL, response)
	}
}

func redirectHost(requested string, response *http.Response) string {
	if response.Request == nil || response.Request.URL == nil {
		return ""
	}
	final := response.Request.URL
	parsed, err := url.Parse(requested)
	if err != nil || final.Host == parsed.Host {
		return ""
	}
	return final.Host
}

func mapIndex(values []string, build func(string) func(context.Context) (URLCheck, error)) []func(context.Context) (URLCheck, error) {
	jobs := make([]func(context.Context) (URLCheck, error), 0, len(values))
	for _, value := range values {
		jobs = append(jobs, build(value))
	}
	return jobs
}
