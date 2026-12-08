package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Java combines the three reviewed Java vendor discovery sources.
type Java struct{}

func (Java) Discover(ctx context.Context, platform Platform) ([]Discovery, error) {
	var out []Discovery
	for _, source := range []Discoverer{DefaultTemurin(), DefaultDragonwell(), DefaultBiSheng()} {
		found, err := source.Discover(ctx, platform)
		if err != nil {
			return out, err
		}
		out = append(out, found...)
	}
	return out, nil
}

// Temurin discovers supported Java LTS/current majors from Tsinghua's Adoptium
// mirror, then attaches upstream SHA-256 digests from the Adoptium API (the
// mirror serves identical release assets but strips checksum files).
type Temurin struct {
	BaseURL    string
	APIBaseURL string
	HTTPClient *http.Client
}

func DefaultTemurin() Temurin {
	return Temurin{BaseURL: "https://mirrors.tuna.tsinghua.edu.cn/Adoptium/", APIBaseURL: "https://api.adoptium.net/v3/assets/latest/"}
}

func (source Temurin) Discover(ctx context.Context, platform Platform) ([]Discovery, error) {
	if source.BaseURL == "" {
		source = DefaultTemurin()
	}
	osName := map[string]string{"darwin": "mac", "linux": "linux", "windows": "windows"}[platform.OS]
	if osName == "" {
		return nil, nil
	}
	fetch := newFetcher(source.HTTPClient, 4)
	re := regexp.MustCompile(`hotspot_([^/]+?)(?:\.tar\.gz|\.zip)$`)
	var out []Discovery
	for _, major := range []string{"8", "11", "17", "21", "25"} {
		base := fmt.Sprintf("%s%s/jdk/%s/%s/", source.BaseURL, major, platform.Arch, osName)
		body, err := fetch.get(ctx, base)
		if err != nil {
			var status *statusError
			if errors.As(err, &status) && status.status == http.StatusNotFound {
				continue
			}
			return nil, err
		}
		for _, link := range links(body) {
			lower := strings.ToLower(link)
			suffix := archiveSuffix(link)
			if !strings.Contains(lower, "openjdk") || !strings.Contains(lower, "-jdk_") || suffix == "" || !archiveFor(platform, suffix) {
				continue
			}
			match := re.FindStringSubmatch(link)
			if len(match) != 2 {
				continue
			}
			version := strings.Replace(match[1], "_", "+", 1)
			out = append(out, Discovery{Candidate: "java", Vendor: "temurin", Version: version, URL: resolve(base, link), ArchiveType: strings.TrimPrefix(suffix, "."), Platform: platform})
		}
	}
	if err := attachTemurinChecksums(ctx, fetch, source.APIBaseURL, platform, out); err != nil {
		return nil, err
	}
	SortDiscoveriesNewestFirst(out)
	return out, nil
}

// adoptiumAsset mirrors the subset of the Adoptium v3 assets API used here.
type adoptiumAsset struct {
	Binary struct {
		Package struct {
			Name     string `json:"name"`
			Checksum string `json:"checksum"`
		} `json:"package"`
	} `json:"binary"`
}

// attachTemurinChecksums maps each discovered file name to the checksum the
// Adoptium API publishes for the same release asset.
func attachTemurinChecksums(ctx context.Context, fetch *fetcher, apiBaseURL string, platform Platform, out []Discovery) error {
	if apiBaseURL == "" || len(out) == 0 {
		return nil
	}
	osName := map[string]string{"darwin": "mac", "linux": "linux", "windows": "windows"}[platform.OS]
	apiOS := map[string]string{"mac": "mac", "linux": "linux", "windows": "windows"}[osName]
	majors := map[string]bool{}
	for _, item := range out {
		majors[temurinMajor(item.Version)] = true
	}
	byName := map[string]string{}
	for major := range majors {
		query := fmt.Sprintf("%s%s/hotspot?os=%s&architecture=%s&image_type=jdk", apiBaseURL, major, apiOS, url.QueryEscape(platform.Arch))
		body, err := fetch.get(ctx, query)
		if err != nil {
			// Checksum enrichment is best-effort: a failed API call must not
			// lose discovered releases.
			continue
		}
		var assets []adoptiumAsset
		if err := json.Unmarshal(body, &assets); err != nil {
			continue
		}
		for _, asset := range assets {
			if asset.Binary.Package.Name != "" && len(asset.Binary.Package.Checksum) == 64 {
				byName[asset.Binary.Package.Name] = strings.ToLower(asset.Binary.Package.Checksum)
			}
		}
	}
	for index := range out {
		name := checksumFileName(out[index].URL)
		if digest := byName[name]; digest != "" {
			out[index].Checksum = &Checksum{Value: digest, Source: "upstream", SourceURL: apiBaseURL + temurinMajor(out[index].Version) + "/hotspot"}
		}
	}
	return nil
}

// temurinMajor returns the Java major of a discovered Temurin version string
// ("17.0.13+11" → "17", "8u452b09" → "8").
func temurinMajor(version string) string {
	for index, char := range version {
		if char < '0' || char > '9' {
			return version[:index]
		}
	}
	return version
}

// Dragonwell reads Alibaba's structured release metadata.
type Dragonwell struct {
	URL        string
	HTTPClient *http.Client
}

func DefaultDragonwell() Dragonwell {
	return Dragonwell{URL: "https://dragonwell-jdk.io/releases.json"}
}
func (source Dragonwell) Discover(ctx context.Context, platform Platform) ([]Discovery, error) {
	if source.URL == "" {
		source = DefaultDragonwell()
	}
	if platform.OS == "darwin" || (platform.OS == "windows" && platform.Arch != "x64") {
		return nil, nil
	}
	body, err := newFetcher(source.HTTPClient, 2).get(ctx, source.URL)
	if err != nil {
		return nil, err
	}
	var data map[string]map[string]map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, err
	}
	standard := data["oss"]["standard"]
	var out []Discovery
	for _, major := range []string{"8", "11", "17", "21", "25"} {
		version, _ := standard["version"+major].(string)
		key := "xurl" + major
		if platform.OS == "windows" {
			key = "wurl" + major
		} else if platform.Arch == "aarch64" {
			key = "aurl" + major
		}
		raw, _ := standard[key].(string)
		if version != "" && version != "0" && raw != "" {
			out = append(out, Discovery{Candidate: "java", Vendor: "dragonwell", Version: version, URL: raw, ArchiveType: strings.TrimPrefix(archiveSuffix(raw), "."), Platform: platform})
		}
	}
	SortDiscoveriesNewestFirst(out)
	return out, nil
}

// BiSheng discovers Linux archives from Huawei Cloud's directory index, which
// publishes a `.sha256` digest beside every archive.
type BiSheng struct {
	BaseURL    string
	HTTPClient *http.Client
}

func DefaultBiSheng() BiSheng {
	return BiSheng{BaseURL: "https://mirrors.huaweicloud.com/kunpeng/archive/compiler/bisheng_jdk/"}
}
func (source BiSheng) Discover(ctx context.Context, platform Platform) ([]Discovery, error) {
	if source.BaseURL == "" {
		source = DefaultBiSheng()
	}
	if platform.OS != "linux" {
		return nil, nil
	}
	fetch := newFetcher(source.HTTPClient, 4)
	body, err := fetch.get(ctx, source.BaseURL)
	if err != nil {
		return nil, err
	}
	re := regexp.MustCompile(`^bisheng-jdk-?((8u[0-9]+|((?:11|17|21|25))\.[0-9.]+)(?:-b[0-9]+)?)-linux-(x64|aarch64)\.tar\.gz$`)
	checksumURLs := map[string]string{}
	for _, link := range links(body) {
		if strings.HasSuffix(link, ".sha256") {
			checksumURLs[strings.TrimSuffix(link, ".sha256")] = resolve(source.BaseURL, link)
		}
	}
	latestByMajor := map[string]string{}
	for _, link := range links(body) {
		match := re.FindStringSubmatch(link)
		if len(match) != 5 || strings.Contains(link, "debug") || strings.Contains(link, "fusion") {
			continue
		}
		major := match[3]
		if major == "" {
			major = "8"
		}
		if current := latestByMajor[major]; current == "" || CompareNumericVersions(match[1], current) > 0 {
			latestByMajor[major] = match[1]
		}
	}
	var out []Discovery
	for _, link := range links(body) {
		match := re.FindStringSubmatch(link)
		if len(match) != 5 || match[4] != platform.Arch || strings.Contains(link, "debug") || strings.Contains(link, "fusion") {
			continue
		}
		major := match[3]
		if major == "" {
			major = "8"
		}
		if latestByMajor[major] != match[1] {
			continue
		}
		out = append(out, Discovery{Candidate: "java", Vendor: "bisheng", Version: match[1], URL: resolve(source.BaseURL, link), ArchiveType: "tar.gz", Platform: platform})
	}
	if err := attachMirrorChecksums(ctx, fetch, checksumURLs, out); err != nil {
		return nil, err
	}
	SortDiscoveriesNewestFirst(out)
	return out, nil
}

// attachMirrorChecksums fills digests from same-host `.sha256` files. A failed
// fetch is an error: the listing promised the digest, so its absence is a
// source inconsistency worth failing the run for.
func attachMirrorChecksums(ctx context.Context, fetch *fetcher, checksumURLs map[string]string, out []Discovery) error {
	names := make([]string, 0, len(out))
	seen := map[string]bool{}
	for _, item := range out {
		name := checksumFileName(item.URL)
		if checksumURLs[name] == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil
	}
	digests, err := Parallel(ctx, 4, mirrorChecksumJobs(fetch.client, checksumURLs, names))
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
			out[index].Checksum = &Checksum{Value: digest, Source: "mirror", SourceURL: checksumURLs[name]}
		}
	}
	return nil
}

func mirrorChecksumJobs(client *http.Client, urls map[string]string, names []string) []func(context.Context) (string, error) {
	jobs := make([]func(context.Context) (string, error), 0, len(names))
	for _, name := range names {
		jobs = append(jobs, func(ctx context.Context) (string, error) {
			return FetchChecksum(ctx, client, urls[name])
		})
	}
	return jobs
}

func archiveSuffix(raw string) string {
	lower := strings.ToLower(raw)
	if strings.HasSuffix(lower, ".tar.gz") {
		return ".tar.gz"
	}
	if strings.HasSuffix(lower, ".tgz") {
		return ".tgz"
	}
	if strings.HasSuffix(lower, ".zip") {
		return ".zip"
	}
	return ""
}
