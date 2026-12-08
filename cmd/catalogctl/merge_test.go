package main

import (
	"strings"
	"testing"

	"github.com/fishandsheep/jkv-catalog/internal/snapshot"
)

func testArtifact(id, url string, osName string) snapshot.Artifact {
	return snapshot.Artifact{
		ArtifactID:  id,
		ArchiveType: "zip",
		Platforms:   []snapshot.Platform{{OS: osName, Arch: "x64"}},
		URL:         url,
	}
}

func testRelease(version string, artifacts ...snapshot.Artifact) snapshot.Release {
	return snapshot.Release{Version: version, Selector: version, SupportTier: "core", Artifacts: artifacts}
}

func testCandidate(name, defaultVendor string, vendors ...snapshot.Vendor) snapshot.Candidate {
	return snapshot.Candidate{
		Name: name, DisplayName: name, Description: "test candidate",
		Homepage: "https://example.invalid/", DefaultVendor: defaultVendor, Vendors: vendors,
	}
}

func testVendor(name string, releases ...snapshot.Release) snapshot.Vendor {
	return snapshot.Vendor{Name: name, DisplayName: name, Releases: releases}
}

func baseMeta(sequence uint64) snapshot.Snapshot {
	return snapshot.Snapshot{
		SchemaVersion: 1, Sequence: sequence, PublishedAt: "2026-12-01T00:00:00Z",
		SourceCommit: "0123456789abcdef0123456789abcdef01234567", MinClientVersion: "0.0.1",
	}
}

func TestMergeSnapshotsRetainsReviewedReleases(t *testing.T) {
	existing := baseMeta(7)
	existing.Candidates = []snapshot.Candidate{testCandidate("maven", "apache",
		testVendor("apache", testRelease("3.9.10", testArtifact("maven-apache-3.9.10-linux-x64", "https://example.invalid/maven-3.9.10.tar.gz", "linux"))),
	)}
	generated := baseMeta(8)
	// The mirror dropped 3.9.10 from its listing, so generation only sees 3.9.16.
	generated.Candidates = []snapshot.Candidate{testCandidate("maven", "apache",
		testVendor("apache", testRelease("3.9.16", testArtifact("maven-apache-3.9.16-linux-x64", "https://example.invalid/maven-3.9.16.tar.gz", "linux"))),
	)}

	merged := mergeSnapshots(existing, generated)
	if merged.Sequence != 8 {
		t.Fatalf("sequence = %d, want generated metadata 8", merged.Sequence)
	}
	vendor := merged.Candidates[0].Vendors[0]
	if len(vendor.Releases) != 2 {
		t.Fatalf("releases = %d, want both 3.9.16 and retained 3.9.10", len(vendor.Releases))
	}
	if vendor.Releases[0].Version != "3.9.16" || vendor.Releases[1].Version != "3.9.10" {
		t.Fatalf("release order = [%s, %s], want numeric descending", vendor.Releases[0].Version, vendor.Releases[1].Version)
	}
	if _, err := snapshot.Encode(merged); err != nil {
		t.Fatalf("merged snapshot invalid: %v", err)
	}
}

func TestMergeSnapshotsGeneratedWinsOnConflict(t *testing.T) {
	existing := baseMeta(7)
	existing.Candidates = []snapshot.Candidate{testCandidate("maven", "apache",
		testVendor("apache", testRelease("3.9.16", testArtifact("maven-apache-3.9.16-linux-x64", "https://old.invalid/maven.tar.gz", "linux"))),
	)}
	generated := baseMeta(8)
	fresh := testRelease("3.9.16", testArtifact("maven-apache-3.9.16-linux-x64", "https://new.invalid/maven.tar.gz", "linux"))
	fresh.Artifacts[0].Checksum = &snapshot.Checksum{Algorithm: "sha256", Value: strings.Repeat("a", 64), Source: "upstream"}
	generated.Candidates = []snapshot.Candidate{testCandidate("maven", "apache", testVendor("apache", fresh))}

	merged := mergeSnapshots(existing, generated)
	release := merged.Candidates[0].Vendors[0].Releases[0]
	if release.Artifacts[0].URL != "https://new.invalid/maven.tar.gz" {
		t.Fatalf("URL = %s, want generated content to win", release.Artifacts[0].URL)
	}
	if release.Artifacts[0].Checksum == nil {
		t.Fatal("generated checksum lost")
	}
	if len(release.Artifacts) != 1 {
		t.Fatalf("artifacts = %d, want single non-duplicated artifact", len(release.Artifacts))
	}
}

func TestMergeSnapshotsUnionsRevocations(t *testing.T) {
	existing := baseMeta(7)
	existing.Revocations = []snapshot.Revocation{{ArtifactID: "a", Reason: "compromised", RevokedAt: "2026-01-01T00:00:00Z"}}
	generated := baseMeta(8)
	generated.Revocations = []snapshot.Revocation{{ArtifactID: "b", Reason: "broken", RevokedAt: "2026-02-01T00:00:00Z"}}

	merged := mergeSnapshots(existing, generated)
	if len(merged.Revocations) != 2 || merged.Revocations[0].ArtifactID != "a" || merged.Revocations[1].ArtifactID != "b" {
		t.Fatalf("revocations = %#v", merged.Revocations)
	}
}

func TestMergeSnapshotsKeepsVendorDiscoveryLost(t *testing.T) {
	existing := baseMeta(7)
	existing.Candidates = []snapshot.Candidate{testCandidate("java", "temurin",
		testVendor("temurin", testRelease("21.0.8+9", testArtifact("java-temurin-21.0.8+9-linux-x64", "https://example.invalid/jdk21.tar.gz", "linux"))),
		testVendor("dragonwell", testRelease("21.0.9.0.9+3", testArtifact("java-dragonwell-21-linux-x64", "https://example.invalid/dragonwell21.tar.gz", "linux"))),
	)}
	generated := baseMeta(8)
	// Discovery only produced temurin (e.g. dragonwell metadata outage kept the
	// run alive but returned nothing).
	generated.Candidates = []snapshot.Candidate{testCandidate("java", "temurin",
		testVendor("temurin", testRelease("25.0.1+8", testArtifact("java-temurin-25.0.1+8-linux-x64", "https://example.invalid/jdk25.tar.gz", "linux"))),
	)}

	merged := mergeSnapshots(existing, generated)
	names := []string{merged.Candidates[0].Vendors[0].Name, merged.Candidates[0].Vendors[1].Name}
	if names[0] != "temurin" || names[1] != "dragonwell" {
		t.Fatalf("vendor order = %v, want default vendor first", names)
	}
	if len(merged.Candidates[0].Vendors[1].Releases) != 1 {
		t.Fatal("retained dragonwell vendor lost its release")
	}
}

func TestMergeVendorOrderDefaultFirstThenAlpha(t *testing.T) {
	vendors := []snapshot.Vendor{
		testVendor("zulu", testRelease("1.0.0", testArtifact("z-1", "https://example.invalid/z1.zip", "linux"))),
		testVendor("bisheng", testRelease("1.0.0", testArtifact("b-1", "https://example.invalid/b1.zip", "linux"))),
		testVendor("temurin", testRelease("1.0.0", testArtifact("t-1", "https://example.invalid/t1.zip", "linux"))),
		testVendor("corretto", testRelease("1.0.0", testArtifact("c-1", "https://example.invalid/c1.zip", "linux"))),
	}
	sortVendors("temurin", vendors)
	if vendors[0].Name != "temurin" {
		t.Fatalf("first vendor = %s, want default temurin", vendors[0].Name)
	}
	if vendors[1].Name != "bisheng" || vendors[2].Name != "corretto" || vendors[3].Name != "zulu" {
		t.Fatalf("vendor order = %s %s %s %s", vendors[0].Name, vendors[1].Name, vendors[2].Name, vendors[3].Name)
	}
}
