package provider

import (
	"context"
	"net/http"
	"strings"
)

// UpstreamCentralBase maps the Aliyun Maven Central proxy to Maven Central's
// canonical repository, which publishes per-artifact checksum files
// (.sha256 for artifacts published after Central added them, .sha512/.sha1
// alongside).
const UpstreamCentralBase = "https://repo1.maven.org/maven2/"

// centralMirrorPath extracts the Maven Central repository path from an Aliyun
// proxy URL: /repository/central/<path> → <path>.
func centralMirrorPath(rawURL string) (string, bool) {
	const proxyPrefix = "https://maven.aliyun.com/repository/central/"
	if strings.HasPrefix(rawURL, proxyPrefix) {
		return strings.TrimPrefix(rawURL, proxyPrefix), true
	}
	return "", false
}

// upstreamTarget pairs a canonical artifact URL with the Discovery slot it
// feeds.
type upstreamTarget struct {
	canonical string
	index     int
}

// AttachUpstreamSHA256 fills sha256 upstream checksums from canonical hosts,
// best-effort: artifacts whose canonical host publishes no .sha256 keep
// whatever checksum they already have. Unlike the sha512 harvesting, this is
// ungated — every released client accepts sha256 — so groovy (Apache archive
// publishes .sha256 where it omits .sha512) and spring-boot-cli (Maven
// Central publishes .sha256 for newer artifacts) upgrade their integrity
// source as soon as this runs. apacheBase and centralBase are the canonical
// roots (normally UpstreamApacheBase / UpstreamCentralBase).
func AttachUpstreamSHA256(ctx context.Context, client *http.Client, apacheBase, centralBase string, out []Discovery) error {
	fetch := newFetcher(client, 4)
	var targets []upstreamTarget
	seen := map[string]bool{}
	for index, item := range out {
		var canonical string
		if path, ok := apacheMirrorPath(item.URL); ok {
			canonical = apacheBase + path
		} else if path, ok := centralMirrorPath(item.URL); ok {
			canonical = centralBase + path
		} else {
			continue
		}
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		targets = append(targets, upstreamTarget{canonical: canonical, index: index})
	}
	if len(targets) == 0 {
		return nil
	}
	jobs := make([]func(context.Context) (string, error), 0, len(targets))
	for _, job := range targets {
		jobs = append(jobs, func(ctx context.Context) (string, error) {
			return fetchUpstreamSHA256(ctx, fetch, job.canonical), nil
		})
	}
	digests, err := Parallel(ctx, 4, jobs)
	if err != nil {
		return err
	}
	for position, job := range targets {
		digest := digests[position]
		if digest == "" {
			continue
		}
		out[job.index].Checksum = &Checksum{
			Value:     digest,
			Source:    "upstream",
			SourceURL: job.canonical + ".sha256",
			Algorithm: "sha256",
		}
	}
	return nil
}

// fetchUpstreamSHA256 fetches `<canonical>.sha256` and returns its lowercase
// digest, or "" when the file is absent or malformed. Best-effort on purpose:
// upstream enrichment is additive and must not fail discovery.
func fetchUpstreamSHA256(ctx context.Context, fetch *fetcher, canonical string) string {
	body, err := fetch.get(ctx, canonical+".sha256")
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(body))
	if len(fields) == 0 || len(fields[0]) != 64 {
		return ""
	}
	return strings.ToLower(fields[0])
}
