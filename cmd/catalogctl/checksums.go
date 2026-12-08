package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fishandsheep/jkv-catalog/internal/snapshot"
)

const catalogctlUserAgent = "jkv-catalog/0.4 (+https://github.com/fishandsheep/jkv-catalog)"

// runChecksums downloads artifacts that lack a SHA-256, computes the digest,
// and records it with the honest source "catalog-computed": the value pins the
// exact bytes the mirror served at assembly time. Upstream-published digests
// are attached by providers instead and keep their own source labels.
func runChecksums(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("checksums", flag.ContinueOnError)
	flags.SetOutput(stderr)
	output := flags.String("o", "", "write the updated snapshot here")
	maxFileBytes := flags.Int64("max-file-bytes", 128<<20, "skip artifacts larger than this")
	maxTotalBytes := flags.Int64("max-total-bytes", 4<<30, "stop computing after this many bytes")
	concurrency := flags.Int("concurrency", 4, "parallel downloads")
	timeoutSeconds := flags.Int("timeout-seconds", 300, "per-artifact download timeout")
	// args[0] is the subcommand name; parse the rest.
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 1 || *output == "" {
		fmt.Fprintln(stderr, "usage: catalogctl checksums <snapshot.json> -o <out.json> [--max-file-bytes N] [--max-total-bytes N] [--concurrency N]")
		return 2
	}
	input, err := os.ReadFile(flags.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "read %s: %v\n", flags.Arg(0), err)
		return 1
	}
	value, err := snapshot.Parse(input)
	if err != nil {
		fmt.Fprintf(stderr, "checksums: %v\n", err)
		return 1
	}

	urls := missingChecksumURLs(value)
	client := &http.Client{Timeout: time.Duration(*timeoutSeconds) * time.Second}
	digests, stats := computeChecksums(context.Background(), client, urls, *concurrency, *maxFileBytes, *maxTotalBytes)
	applyComputedChecksums(&value, digests)
	// Surface failures so CI logs name the exact URLs that need attention.
	for _, rawURL := range urls {
		if digests[rawURL] == "" {
			fmt.Fprintf(stdout, "checksums: no digest for %s\n", rawURL)
		}
	}

	raw, err := snapshot.Encode(value)
	if err != nil {
		fmt.Fprintf(stderr, "encode: %v\n", err)
		return 1
	}
	if err := os.WriteFile(*output, raw, 0o644); err != nil {
		fmt.Fprintf(stderr, "write %s: %v\n", *output, err)
		return 1
	}
	fmt.Fprintf(stdout, "checksums: computed %d, skipped %d, failed %d, downloaded %d bytes\n",
		stats.computed, stats.skipped, stats.failed, stats.bytes)
	return 0
}

// missingChecksumURLs returns the sorted unique artifact URLs that have no
// checksum yet.
func missingChecksumURLs(value snapshot.Snapshot) []string {
	seen := map[string]bool{}
	var out []string
	for _, candidate := range value.Candidates {
		for _, vendor := range candidate.Vendors {
			for _, release := range vendor.Releases {
				for _, artifact := range release.Artifacts {
					if artifact.Checksum != nil || seen[artifact.URL] {
						continue
					}
					seen[artifact.URL] = true
					out = append(out, artifact.URL)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

type checksumStats struct {
	computed, skipped, failed, bytes int64
}

// computeChecksums streams each URL through SHA-256 under a per-file and total
// byte budget, in parallel with a bounded semaphore.
func computeChecksums(ctx context.Context, client *http.Client, urls []string, concurrency int, maxFileBytes, maxTotalBytes int64) (map[string]string, checksumStats) {
	digests := map[string]string{}
	var mu sync.Mutex
	var stats checksumStats
	var spent int64
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxInt(concurrency, 1))
	for _, rawURL := range urls {
		wg.Add(1)
		go func(rawURL string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			// Re-check the budget after acquiring the slot so queued jobs see
			// completed downloads' spend.
			if atomic.LoadInt64(&spent) >= maxTotalBytes {
				mu.Lock()
				stats.skipped++
				mu.Unlock()
				return
			}
			digest, size, err := hashDownload(ctx, client, rawURL, maxFileBytes)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == errTooLarge:
				stats.skipped++
			case err != nil:
				stats.failed++
			default:
				atomic.AddInt64(&spent, size)
				stats.bytes += size
				stats.computed++
				digests[rawURL] = digest
			}
		}(rawURL)
	}
	wg.Wait()
	return digests, stats
}

var errTooLarge = fmt.Errorf("artifact exceeds size limit")

// hashDownload computes the SHA-256 of the response body, aborting once the
// body exceeds maxBytes (the artifact is skipped, not trusted partially).
func hashDownload(ctx context.Context, client *http.Client, rawURL string, maxBytes int64) (string, int64, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", 0, err
	}
	request.Header.Set("User-Agent", catalogctlUserAgent)
	response, err := client.Do(request)
	if err != nil {
		return "", 0, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", 0, fmt.Errorf("HTTP %s", response.Status)
	}
	hasher := sha256.New()
	size, err := io.Copy(hasher, io.LimitReader(response.Body, maxBytes+1))
	if err != nil {
		return "", 0, err
	}
	if size > maxBytes {
		return "", 0, errTooLarge
	}
	return hex.EncodeToString(hasher.Sum(nil)), size, nil
}

// applyComputedChecksums writes digests into every artifact for their URL.
func applyComputedChecksums(value *snapshot.Snapshot, digests map[string]string) {
	for candidateIndex := range value.Candidates {
		for vendorIndex := range value.Candidates[candidateIndex].Vendors {
			releases := &value.Candidates[candidateIndex].Vendors[vendorIndex].Releases
			for releaseIndex := range *releases {
				artifacts := &(*releases)[releaseIndex].Artifacts
				for artifactIndex := range *artifacts {
					artifact := &(*artifacts)[artifactIndex]
					if artifact.Checksum != nil {
						continue
					}
					digest, ok := digests[artifact.URL]
					if !ok {
						continue
					}
					artifact.Checksum = &snapshot.Checksum{Algorithm: "sha256", Value: digest, Source: "catalog-computed"}
				}
			}
		}
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
