package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fishandsheep/jkv-catalog/internal/provider"
	"github.com/fishandsheep/jkv-catalog/internal/snapshot"
)

type candidateMeta struct{ name, display, description, homepage, homeEnv, defaultVendor string }

var initialCandidates = []candidateMeta{
	{"java", "Java", "JDK distributions", "https://adoptium.net/", "JAVA_HOME", "temurin"},
	{"maven", "Apache Maven", "Build automation", "https://maven.apache.org/", "MAVEN_HOME", "apache"},
	{"gradle", "Gradle", "Build automation", "https://gradle.org/", "GRADLE_HOME", "gradle"},
	{"ant", "Apache Ant", "Build automation", "https://ant.apache.org/", "ANT_HOME", "apache"},
	{"groovy", "Apache Groovy", "Programming language", "https://groovy-lang.org/", "GROOVY_HOME", "apache"},
	{"jmeter", "Apache JMeter", "Load testing", "https://jmeter.apache.org/", "JMETER_HOME", "apache"},
	{"tomcat", "Apache Tomcat", "Servlet container", "https://tomcat.apache.org/", "CATALINA_HOME", "apache"},
	{"springboot", "Spring Boot CLI", "Spring Boot command line tool", "https://spring.io/projects/spring-boot", "SPRING_HOME", "spring"},
}

// minClientVersion is the oldest jkv release that understands every field the
// discovery pipeline can emit. It tracks the sha512 flip: v0.0.5 is the first
// release with end-to-end sha256|sha512 checksum support, and snapshots may
// carry sha512 entries from the moment this floor was raised.
const minClientVersion = "0.0.5"

// discoverFunc resolves a candidate name to its reviewed discovery adapter.
type discoverFunc func(candidate string) (provider.Discoverer, bool)

func assemble(ctx context.Context, sequence uint64, publishedAt, sourceCommit string, apacheSHA512 bool) ([]byte, error) {
	return assembleWith(ctx, provider.Default, sequence, publishedAt, sourceCommit, apacheSHA512)
}

func assembleWith(ctx context.Context, discover discoverFunc, sequence uint64, publishedAt, sourceCommit string, apacheSHA512 bool) ([]byte, error) {
	value := snapshot.Snapshot{SchemaVersion: 1, Sequence: sequence, PublishedAt: publishedAt, SourceCommit: sourceCommit, MinClientVersion: minClientVersion}
	platforms := []provider.Platform{{OS: "linux", Arch: "x64"}, {OS: "linux", Arch: "aarch64"}, {OS: "darwin", Arch: "x64"}, {OS: "darwin", Arch: "aarch64"}, {OS: "windows", Arch: "x64"}, {OS: "windows", Arch: "aarch64"}}
	for _, meta := range initialCandidates {
		source, ok := discover(meta.name)
		if !ok {
			return nil, fmt.Errorf("provider missing for %s", meta.name)
		}
		grouped := map[string]map[string][]provider.Discovery{}
		jobs := make([]func(context.Context) ([]provider.Discovery, error), 0, len(platforms))
		for _, platform := range platforms {
			jobs = append(jobs, func(ctx context.Context) ([]provider.Discovery, error) {
				return source.Discover(ctx, platform)
			})
		}
		perPlatform, err := provider.Parallel(ctx, len(platforms), jobs)
		if err != nil {
			return nil, fmt.Errorf("discover %s: %w", meta.name, err)
		}
		// Ungated: upstream sha256 works with every released client and
		// upgrades groovy/spring-boot-cli artifacts that mirror hosts cannot
		// self-verify.
		client := &http.Client{Timeout: 120 * time.Second}
		for _, found := range perPlatform {
			if err := provider.AttachUpstreamSHA256(ctx, client, provider.UpstreamApacheBase, provider.UpstreamCentralBase, found); err != nil {
				return nil, fmt.Errorf("upstream sha256 for %s: %w", meta.name, err)
			}
		}
		if apacheSHA512 && provider.IsApacheCandidate(meta.name) {
			// Opt-in: sha512 entries are rejected by jkv clients older than
			// the release that introduced checksum algorithms, so this stays
			// off until min_client_version pacing allows the flip.
			for _, found := range perPlatform {
				if err := provider.AttachApacheSHA512(ctx, client, provider.UpstreamApacheBase, found); err != nil {
					return nil, fmt.Errorf("apache sha512 for %s: %w", meta.name, err)
				}
			}
		}
		for _, found := range perPlatform {
			for _, item := range found {
				if grouped[item.Vendor] == nil {
					grouped[item.Vendor] = map[string][]provider.Discovery{}
				}
				grouped[item.Vendor][item.Version] = append(grouped[item.Vendor][item.Version], item)
			}
		}
		candidate := snapshot.Candidate{Name: meta.name, DisplayName: meta.display, Description: meta.description, Homepage: meta.homepage, HomeEnv: meta.homeEnv, DefaultVendor: meta.defaultVendor}
		for _, vendorName := range vendorOrder(meta.defaultVendor, grouped) {
			vendor := snapshot.Vendor{Name: vendorName, DisplayName: vendorDisplay(vendorName)}
			versionsList := make([]string, 0, len(grouped[vendorName]))
			for version := range grouped[vendorName] {
				versionsList = append(versionsList, version)
			}
			// The client treats releases[0] as "latest", so order is UX:
			// numeric descending, never string order.
			provider.SortVersionsNewestFirst(versionsList)
			for _, version := range versionsList {
				artifacts := grouped[vendorName][version]
				release := snapshot.Release{Version: version, Selector: selector(meta.name, vendorName, version), SupportTier: tier(meta.name, vendorName)}
				for _, item := range artifacts {
					artifact := snapshot.Artifact{ArtifactID: artifactID(item), ArchiveType: item.ArchiveType, Platforms: []snapshot.Platform{{OS: item.Platform.OS, Arch: item.Platform.Arch}}, URL: item.URL}
					if item.Checksum != nil {
						algorithm := item.Checksum.Algorithm
						if algorithm == "" {
							algorithm = "sha256"
						}
						artifact.Checksum = &snapshot.Checksum{Algorithm: algorithm, Value: item.Checksum.Value, Source: item.Checksum.Source, SourceURL: item.Checksum.SourceURL}
					}
					release.Artifacts = append(release.Artifacts, artifact)
				}
				vendor.Releases = append(vendor.Releases, release)
			}
			candidate.Vendors = append(candidate.Vendors, vendor)
		}
		value.Candidates = append(value.Candidates, candidate)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return snapshot.Build(raw)
}

// vendorOrder places the default vendor first — clients resolve
// `install <candidate>` against the first release of the first vendor — then
// the remaining vendors alphabetically for deterministic output.
func vendorOrder(defaultVendor string, grouped map[string]map[string][]provider.Discovery) []string {
	others := make([]string, 0, len(grouped))
	for name := range grouped {
		if name != defaultVendor {
			others = append(others, name)
		}
	}
	sort.Strings(others)
	if _, ok := grouped[defaultVendor]; ok {
		return append([]string{defaultVendor}, others...)
	}
	return others
}
func tier(candidate, vendor string) string {
	if candidate == "maven" || candidate == "gradle" || (candidate == "java" && vendor == "temurin") {
		return "core"
	}
	return "beta"
}
func selector(candidate, vendor, version string) string {
	if candidate == "java" {
		return version + "-" + vendor
	}
	return version
}
func vendorDisplay(vendor string) string {
	if value := map[string]string{"temurin": "Eclipse Temurin", "dragonwell": "Alibaba Dragonwell", "bisheng": "Huawei BiSheng", "apache": "Apache", "gradle": "Gradle", "spring": "Spring"}[vendor]; value != "" {
		return value
	}
	return vendor
}
func artifactID(item provider.Discovery) string {
	value := strings.NewReplacer("+", "-", "/", "-", " ", "-", "_", "-").Replace(item.Version)
	return item.Candidate + "-" + item.Vendor + "-" + value + "-" + item.Platform.OS + "-" + item.Platform.Arch
}

func runAssemble(args []string, stdout, stderr io.Writer) int {
	// args[0] is the subcommand name; --apache-sha512 may appear anywhere,
	// the rest must be the four positionals.
	apacheSHA512 := false
	positional := make([]string, 0, 4)
	for _, arg := range args[1:] {
		if arg == "--apache-sha512" {
			apacheSHA512 = true
			continue
		}
		positional = append(positional, arg)
	}
	if len(positional) != 4 {
		fmt.Fprintln(stderr, "usage: catalogctl assemble [--apache-sha512] <sequence> <published-at> <source-commit> <output>")
		return 2
	}
	sequence, err := strconv.ParseUint(positional[0], 10, 64)
	if err != nil || sequence == 0 {
		fmt.Fprintln(stderr, "assemble: sequence must be positive")
		return 2
	}
	out, err := assemble(context.Background(), sequence, positional[1], positional[2], apacheSHA512)
	if err != nil {
		fmt.Fprintf(stderr, "assemble: %v\n", err)
		return 1
	}
	if err := os.WriteFile(positional[3], out, 0o644); err != nil {
		fmt.Fprintf(stderr, "write %s: %v\n", positional[3], err)
		return 1
	}
	fmt.Fprintf(stdout, "assembled %s\n", positional[3])
	return 0
}
