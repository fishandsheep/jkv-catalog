package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const userAgent = "jkv-catalog/0.4 (+https://github.com/fishandsheep/jkv-catalog)"

var checksumHexRE = regexp.MustCompile(`(?i)\b[0-9a-f]{64}\b`)

// fetcher is the shared HTTP layer for discovery sources: bounded timeouts,
// retry with backoff for transient failures, and hard response caps. It is
// dependency-free on purpose; this repo's supply chain is this repository.
type fetcher struct {
	client  *http.Client
	retries int
	sem     chan struct{}
}

func newFetcher(client *http.Client, concurrency int) *fetcher {
	if client == nil {
		client = &http.Client{Timeout: 45 * time.Second}
	}
	if concurrency <= 0 {
		concurrency = 6
	}
	return &fetcher{client: client, retries: 2, sem: make(chan struct{}, concurrency)}
}

// get fetches a body of at most 16 MiB, retrying transient failures.
func (f *fetcher) get(ctx context.Context, rawURL string) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt <= f.retries; attempt++ {
		if attempt > 0 {
			if err := sleep(ctx, time.Duration(attempt)*time.Second); err != nil {
				return nil, err
			}
		}
		f.acquire()
		body, err := f.getOnce(ctx, rawURL)
		f.release()
		if err == nil {
			return body, nil
		}
		lastErr = err
		if !transient(err) {
			return nil, err
		}
	}
	return nil, lastErr
}

// exists reports liveness for a download URL. HEAD is tried first; mirrors
// that reject or mishandle HEAD fall back to a one-byte ranged GET. Definitive
// misses are (false, nil); ambiguity returns an error so callers fail closed.
func (f *fetcher) exists(ctx context.Context, rawURL string) (bool, error) {
	if ok, err := f.probe(ctx, rawURL, http.MethodHead); err == nil && ok {
		return true, nil
	}
	return f.probe(ctx, rawURL, http.MethodGet)
}

func (f *fetcher) probe(ctx context.Context, rawURL, method string) (bool, error) {
	f.acquire()
	defer f.release()
	request, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return false, err
	}
	request.Header.Set("User-Agent", userAgent)
	if method == http.MethodGet {
		request.Header.Set("Range", "bytes=0-0")
	}
	response, err := f.client.Do(request)
	if err != nil {
		return false, fmt.Errorf("probe %s: %w", rawURL, err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	switch {
	case response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone:
		return false, nil
	case response.StatusCode >= 200 && response.StatusCode < 300,
		response.StatusCode == http.StatusPartialContent:
		return true, nil
	case response.StatusCode == http.StatusTooManyRequests,
		response.StatusCode >= 500:
		return false, fmt.Errorf("probe %s: HTTP %s", rawURL, response.Status)
	default:
		// 403 and friends: the URL exists but access is refused; treat as
		// inconclusive rather than dead.
		return false, fmt.Errorf("probe %s: HTTP %s", rawURL, response.Status)
	}
}

func (f *fetcher) getOnce(ctx context.Context, rawURL string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", userAgent)
	response, err := f.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", rawURL, err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &statusError{status: response.StatusCode, url: rawURL}
	}
	return io.ReadAll(io.LimitReader(response.Body, 16<<20))
}

func (f *fetcher) acquire() { f.sem <- struct{}{} }
func (f *fetcher) release() { <-f.sem }

func sleep(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// statusError carries an HTTP status so retry policy can classify it without
// fragile string matching. Error() keeps "HTTP <status>" (which callers match
// on, for example Temurin's 404-continue) plus the URL for debuggability.
type statusError struct {
	status int
	url    string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("get %s: HTTP %d", e.url, e.status)
}

// transient reports whether an error may succeed on retry: transport failures,
// request timeouts (408), rate limits (429), and server errors are transient;
// all other client errors are definitive answers.
func transient(err error) bool {
	var status *statusError
	if errors.As(err, &status) {
		switch status.status {
		case http.StatusRequestTimeout, http.StatusTooManyRequests:
			return true
		}
		return status.status >= 500
	}
	return true
}

// parseChecksumHex extracts the first 64-hex digest from a checksum file body
// (handles bare hashes and "<hash>  <filename>" formats) and lowercases it.
func parseChecksumHex(body []byte) (string, error) {
	match := checksumHexRE.FindString(string(body))
	if match == "" {
		return "", errors.New("no 64-character hex digest found in checksum body")
	}
	return strings.ToLower(match), nil
}

// FetchChecksum downloads a checksum file and returns its lowercase digest.
func FetchChecksum(ctx context.Context, client *http.Client, url string) (string, error) {
	body, err := newFetcher(client, 2).get(ctx, url)
	if err != nil {
		return "", err
	}
	return parseChecksumHex(body)
}

// Parallel runs jobs with bounded concurrency, returning the first error.
func Parallel[T any](ctx context.Context, concurrency int, jobs []func(context.Context) (T, error)) ([]T, error) {
	out := make([]T, len(jobs))
	errs := make([]error, len(jobs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxInt(concurrency, 1))
	for index, job := range jobs {
		wg.Add(1)
		go func(index int, job func(context.Context) (T, error)) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				errs[index] = ctx.Err()
				return
			}
			out[index], errs[index] = job(ctx)
		}(index, job)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
