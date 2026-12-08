package provider

import (
	"context"
	"encoding/xml"
	"net/http"
	"regexp"
	"strings"
)

// Groovy discovers binary ZIP distributions from Aliyun's version tree.
type Groovy struct {
	RootURL    string
	HTTPClient *http.Client
}

func DefaultGroovy() Groovy { return Groovy{RootURL: "https://mirrors.aliyun.com/apache/groovy/"} }
func (source Groovy) Discover(ctx context.Context, platform Platform) ([]Discovery, error) {
	if source.RootURL == "" {
		source = DefaultGroovy()
	}
	fetch := newFetcher(source.HTTPClient, 4)
	root, err := fetch.get(ctx, source.RootURL)
	if err != nil {
		return nil, err
	}
	versionRE := regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)+/$`)
	var dirs []string
	for _, dir := range links(root) {
		version := strings.TrimSuffix(dir, "/")
		if versionRE.MatchString(dir) && stable(version) {
			dirs = append(dirs, dir)
		}
	}
	SortVersionsNewestFirst(dirs)
	var out []Discovery
	for _, dir := range dirs {
		base := resolve(source.RootURL, dir+"distribution/")
		body, err := fetch.get(ctx, base)
		if err != nil {
			return nil, err
		}
		name := "apache-groovy-binary-" + strings.TrimSuffix(dir, "/") + ".zip"
		if strings.Contains(string(body), name) {
			out = append(out, Discovery{Candidate: "groovy", Vendor: "apache", Version: strings.TrimSuffix(dir, "/"), URL: resolve(base, name), ArchiveType: "zip", Platform: platform})
		}
	}
	return out, nil
}

// Tomcat discovers supported major-version binary archives from Aliyun.
type Tomcat struct {
	RootURL    string
	HTTPClient *http.Client
}

func DefaultTomcat() Tomcat { return Tomcat{RootURL: "https://mirrors.aliyun.com/apache/tomcat/"} }
func (source Tomcat) Discover(ctx context.Context, platform Platform) ([]Discovery, error) {
	if source.RootURL == "" {
		source = DefaultTomcat()
	}
	fetch := newFetcher(source.HTTPClient, 4)
	root, err := fetch.get(ctx, source.RootURL)
	if err != nil {
		return nil, err
	}
	branchRE := regexp.MustCompile(`^tomcat-(9|10|11)/$`)
	versionRE := regexp.MustCompile(`^v[0-9]+(?:\.[0-9]+)+/$`)
	var out []Discovery
	for _, branch := range links(root) {
		if !branchRE.MatchString(branch) {
			continue
		}
		branchURL := resolve(source.RootURL, branch)
		body, err := fetch.get(ctx, branchURL)
		if err != nil {
			return nil, err
		}
		for _, dir := range links(body) {
			if !versionRE.MatchString(dir) {
				continue
			}
			version := strings.Trim(strings.TrimSuffix(dir, "/"), "v")
			base := resolve(branchURL, dir+"bin/")
			b, err := fetch.get(ctx, base)
			if err != nil {
				return nil, err
			}
			if item, ok := selectArchive("tomcat", "apache", version, base, b, `apache-tomcat-([0-9]+(?:\.[0-9]+)+)`, platform); ok {
				out = append(out, item)
			}
		}
	}
	SortDiscoveriesNewestFirst(out)
	return out, nil
}

// SpringBoot discovers CLI binary ZIPs from Maven metadata, keeping only
// versions whose artifact is actually downloadable from the mirror.
type SpringBoot struct {
	RootURL    string
	HTTPClient *http.Client
}

func DefaultSpringBoot() SpringBoot {
	return SpringBoot{RootURL: "https://maven.aliyun.com/repository/central/org/springframework/boot/spring-boot-cli/"}
}
func (source SpringBoot) Discover(ctx context.Context, platform Platform) ([]Discovery, error) {
	if source.RootURL == "" {
		source = DefaultSpringBoot()
	}
	fetch := newFetcher(source.HTTPClient, 6)
	body, err := fetch.get(ctx, source.RootURL+"maven-metadata.xml")
	if err != nil {
		return nil, err
	}
	var metadata struct {
		Versions []string `xml:"versioning>versions>version"`
	}
	if err := xml.Unmarshal(body, &metadata); err != nil {
		return nil, err
	}
	branchRE := regexp.MustCompile(`^([0-9]+\.[0-9]+)\.`)
	latestByBranch := map[string]string{}
	for _, version := range metadata.Versions {
		match := branchRE.FindStringSubmatch(version)
		if len(match) != 2 || !stable(version) {
			continue
		}
		if current := latestByBranch[match[1]]; current == "" || CompareNumericVersions(version, current) > 0 {
			latestByBranch[match[1]] = version
		}
	}
	versionsList := make([]string, 0, len(latestByBranch))
	for _, version := range latestByBranch {
		versionsList = append(versionsList, version)
	}
	SortVersionsNewestFirst(versionsList)
	var out []Discovery
	for _, version := range versionsList {
		name := "spring-boot-cli-" + version + "-bin.zip"
		url := source.RootURL + version + "/" + name
		// The metadata lists every version ever published, including ones the
		// mirror no longer stores. Verify liveness so the catalog only offers
		// installable artifacts.
		alive, err := fetch.exists(ctx, url)
		if err != nil {
			return nil, err
		}
		if !alive {
			continue
		}
		out = append(out, Discovery{Candidate: "springboot", Vendor: "spring", Version: version, URL: url, ArchiveType: "zip", Platform: platform})
	}
	return out, nil
}
