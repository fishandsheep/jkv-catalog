package provider

import (
	"context"
	"net/http"
	"strings"
)

// UpstreamApacheBase maps China mirror roots to Apache's official archive,
// which publishes .sha512 files for every release (mirrors strip checksums).
const UpstreamApacheBase = "https://archive.apache.org/dist/"

// AttachApacheSHA512 fills a sha512 upstream checksum for every Apache
// distribution artifact by fetching `<upstreamBase><path>.sha512` after
// rewriting the mirror URL to Apache's archive layout. Values are labeled
// Source "upstream" — Apache's own digest is independent of the mirror,
// closing the gap a catalog-computed digest cannot cover (a mirror that was
// already compromised at compute time).
//
// upstreamBase is normally UpstreamApacheBase. Callers gate this behind an
// explicit opt-in: sha512 entries are rejected by jkv clients older than the
// release that introduced algorithm support, so the catalog must not publish
// them until min_client_version pacing allows the flip.
func AttachApacheSHA512(ctx context.Context, client *http.Client, upstreamBase string, out []Discovery) error {
	fetch := newFetcher(client, 4)
	byUpstream := make(map[string]string)
	jobs := make([]func(context.Context) (string, error), 0, len(out))
	targets := make([]string, 0, len(out))
	seen := map[string]bool{}
	for _, item := range out {
		mirrorPath, ok := apacheMirrorPath(item.URL)
		if !ok || seen[mirrorPath] {
			continue
		}
		seen[mirrorPath] = true
		targets = append(targets, upstreamBase+mirrorPath)
		jobs = append(jobs, func(ctx context.Context) (string, error) {
			body, err := fetch.get(ctx, upstreamBase+mirrorPath+".sha512")
			if err != nil {
				return "", nil // absence is normal for some paths; record empty
			}
			fields := strings.Fields(string(body))
			if len(fields) == 0 || len(fields[0]) != 128 {
				return "", nil
			}
			return fields[0], nil
		})
	}
	digests, err := Parallel(ctx, 4, jobs)
	if err != nil {
		return err
	}
	for index, upstream := range targets {
		byUpstream[upstream] = digests[index]
	}
	for index := range out {
		mirrorPath, ok := apacheMirrorPath(out[index].URL)
		if !ok {
			continue
		}
		if digest := byUpstream[upstreamBase+mirrorPath]; digest != "" {
			out[index].Checksum = &Checksum{
				Value:     digest,
				Source:    "upstream",
				SourceURL: upstreamBase + mirrorPath + ".sha512",
				Algorithm: "sha512",
			}
		}
	}
	return nil
}

// apacheMirrorPath extracts the Apache distribution path from a supported
// China mirror URL: /apache/<project>/<rest> → <project>/<rest>.
func apacheMirrorPath(rawURL string) (string, bool) {
	for _, prefix := range []string{
		"https://mirrors.aliyun.com/apache/",
		"https://mirrors.cloud.tencent.com/apache/",
		"https://mirrors.tuna.tsinghua.edu.cn/apache/",
	} {
		if strings.HasPrefix(rawURL, prefix) {
			return strings.TrimPrefix(rawURL, prefix), true
		}
	}
	return "", false
}

// apacheCandidates are the distribution candidates served from Apache's
// release system; other candidates (Gradle, Java, Spring Boot CLI) have their
// own upstream checksum story.
var apacheCandidates = map[string]bool{
	"maven": true, "ant": true, "groovy": true, "jmeter": true, "tomcat": true,
}

// IsApacheCandidate reports whether a candidate's artifacts come from Apache
// distribution paths eligible for upstream sha512 harvesting.
func IsApacheCandidate(candidate string) bool { return apacheCandidates[candidate] }
