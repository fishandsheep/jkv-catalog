// Package provider discovers candidate metadata for maintainer review.
package provider

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/fishandsheep/jkv-catalog/internal/versions"
)

type Platform struct {
	OS   string
	Arch string
}

// Checksum records the digest of an artifact's exact bytes, with an honest
// account of where the value came from.
type Checksum struct {
	Value     string // 64 (sha256) or 128 (sha512) lowercase hex characters
	Source    string // "upstream", "mirror", or "catalog-computed"
	SourceURL string // where the value was fetched from, when applicable
	Algorithm string // "sha256" (default when empty) or "sha512"
}

type Discovery struct {
	Candidate   string
	Vendor      string
	Version     string
	URL         string
	ArchiveType string
	Platform    Platform
	Checksum    *Checksum
}

// FlatArchive discovers release files from a single HTML directory index.
// ChecksumBaseURL, when set, points at a distribution directory that mirrors
// the same file names and publishes `<name>.sha256` digests; discovered files
// gain their upstream SHA-256 from there (for example Gradle's official
// services.gradle.org/distributions).
type FlatArchive struct {
	Candidate       string
	Vendor          string
	BaseURL         string
	Pattern         string
	ChecksumBaseURL string
	HTTP            *http.Client
}

// DefaultFlatArchive returns reviewed discovery coordinates for simple indexes.
func DefaultFlatArchive(candidate string) (FlatArchive, bool) {
	for _, source := range []FlatArchive{
		{
			Candidate: "gradle", Vendor: "gradle",
			BaseURL:         "https://mirrors.cloud.tencent.com/gradle/",
			Pattern:         `gradle-([0-9]+(?:\.[0-9]+){1,2})-bin`,
			ChecksumBaseURL: "https://services.gradle.org/distributions/",
		},
		{Candidate: "ant", Vendor: "apache", BaseURL: "https://mirrors.aliyun.com/apache/ant/binaries/", Pattern: `apache-ant-([0-9][0-9A-Za-z.+-]*)-bin`},
		{Candidate: "jmeter", Vendor: "apache", BaseURL: "https://mirrors.aliyun.com/apache/jmeter/binaries/", Pattern: `apache-jmeter-([0-9][0-9A-Za-z.+-]*)`},
	} {
		if source.Candidate == candidate {
			return source, true
		}
	}
	return FlatArchive{}, false
}

var hrefRE = regexp.MustCompile(`(?i)href\s*=\s*["']?([^"' >]+)`)

func (source FlatArchive) Discover(ctx context.Context, platform Platform) ([]Discovery, error) {
	fetch := newFetcher(source.HTTP, 4)
	body, err := fetch.get(ctx, source.BaseURL)
	if err != nil {
		return nil, err
	}
	pattern, err := regexp.Compile(`^(` + source.Pattern + `)(\.tar\.gz|\.tgz|\.zip)$`)
	if err != nil {
		return nil, fmt.Errorf("compile pattern: %w", err)
	}
	base, _ := url.Parse(source.BaseURL)
	byVersion := map[string]Discovery{}
	for _, found := range hrefRE.FindAllSubmatch(body, -1) {
		name := html.UnescapeString(string(found[1]))
		match := pattern.FindStringSubmatch(name)
		if len(match) != 4 || !stable(match[2]) || !archiveFor(platform, match[3]) {
			continue
		}
		resolved, err := base.Parse(name)
		if err != nil {
			continue
		}
		archive := strings.TrimPrefix(match[3], ".")
		if previous, exists := byVersion[match[2]]; exists && previous.ArchiveType == "tar.gz" {
			continue
		}
		byVersion[match[2]] = Discovery{Candidate: source.Candidate, Vendor: source.Vendor, Version: match[2], URL: resolved.String(), ArchiveType: archive, Platform: platform}
	}
	out := make([]Discovery, 0, len(byVersion))
	for _, release := range byVersion {
		out = append(out, release)
	}
	if source.ChecksumBaseURL != "" {
		if err := attachDistributionChecksums(ctx, fetch, source.ChecksumBaseURL, out); err != nil {
			return nil, err
		}
	}
	SortDiscoveriesNewestFirst(out)
	return out, nil
}

// attachDistributionChecksums fills the SHA-256 for each artifact from
// `<ChecksumBaseURL><file name>.sha256`, deduplicated per file name. The base
// URL must name the artifact's upstream distribution host (today: Gradle's
// services.gradle.org) because the digest is labeled "upstream"; never point
// this at a mirror, which would mislabel the value's origin.
func attachDistributionChecksums(ctx context.Context, fetch *fetcher, checksumBaseURL string, out []Discovery) error {
	names := make([]string, 0, len(out))
	seen := map[string]bool{}
	for _, item := range out {
		name := checksumFileName(item.URL)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	digests, err := Parallel(ctx, 4, checksumJobs(fetch, checksumBaseURL, names))
	if err != nil {
		return err
	}
	byName := map[string]string{}
	for index, name := range names {
		byName[name] = digests[index]
	}
	for index := range out {
		name := checksumFileName(out[index].URL)
		if digest := byName[name]; digest != "" {
			out[index].Checksum = &Checksum{Value: digest, Source: "upstream", SourceURL: checksumBaseURL + name + ".sha256"}
		}
	}
	return nil
}

// checksumJobs builds one checksum-fetch job per file name.
func checksumJobs(fetch *fetcher, baseURL string, names []string) []func(context.Context) (string, error) {
	jobs := make([]func(context.Context) (string, error), 0, len(names))
	for _, name := range names {
		jobs = append(jobs, func(ctx context.Context) (string, error) {
			return FetchChecksum(ctx, fetch.client, baseURL+name+".sha256")
		})
	}
	return jobs
}

func checksumFileName(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	parts := strings.Split(parsed.Path, "/")
	return parts[len(parts)-1]
}

// SortDiscoveriesNewestFirst orders discoveries numerically, newest version
// first, with platform as a deterministic tie-breaker.
func SortDiscoveriesNewestFirst(out []Discovery) {
	sort.SliceStable(out, func(left, right int) bool {
		if order := versions.Compare(out[left].Version, out[right].Version); order != 0 {
			return order > 0
		}
		return discoveryPlatformKey(out[left].Platform) < discoveryPlatformKey(out[right].Platform)
	})
}

func discoveryPlatformKey(platform Platform) string { return platform.OS + "/" + platform.Arch }

func stable(version string) bool { return versions.Stable(version) }
func archiveFor(platform Platform, suffix string) bool {
	return platform.OS != "windows" || suffix == ".zip"
}
