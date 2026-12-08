package main

import (
	"strings"
	"testing"

	"github.com/fishandsheep/jkv-catalog/internal/snapshot"
)

func TestRenderDiffSummarizesAddRemoveAndChecksums(t *testing.T) {
	oldSnapshot := baseMeta(7)
	oldSnapshot.Candidates = []snapshot.Candidate{testCandidate("maven", "apache",
		testVendor("apache",
			testRelease("3.9.10", testArtifact("old-a", "https://example.invalid/a.tar.gz", "linux")),
			testRelease("3.9.16", testArtifact("old-b", "https://example.invalid/b.tar.gz", "linux")),
		),
	)}
	newSnapshot := baseMeta(8)
	kept := testRelease("3.9.16", testArtifact("new-b", "https://example.invalid/b2.tar.gz", "linux"))
	kept.Artifacts[0].Checksum = &snapshot.Checksum{Algorithm: "sha256", Value: strings.Repeat("a", 64), Source: "upstream"}
	newSnapshot.Candidates = []snapshot.Candidate{testCandidate("maven", "apache",
		testVendor("apache",
			kept,
			testRelease("3.10.0", testArtifact("new-c", "https://example.invalid/c.tar.gz", "linux")),
		),
	)}

	report := renderDiff(oldSnapshot, newSnapshot)
	if !strings.Contains(report, "added 1, removed 1") {
		t.Fatalf("report missing counts: %s", report)
	}
	if !strings.Contains(report, "`maven` apache **3.10.0**") {
		t.Fatalf("report missing addition: %s", report)
	}
	if !strings.Contains(report, "`maven` apache **3.9.10**") {
		t.Fatalf("report missing removal: %s", report)
	}
	if !strings.Contains(report, "Checksum coverage: 0/2 → 1/2") {
		t.Fatalf("report missing checksum delta: %s", report)
	}
}

func TestRenderDiffNewestFirstInLists(t *testing.T) {
	oldSnapshot := baseMeta(7)
	newSnapshot := baseMeta(8)
	newSnapshot.Candidates = []snapshot.Candidate{testCandidate("springboot", "spring",
		testVendor("spring",
			testRelease("4.1.10", testArtifact("s-a", "https://example.invalid/a.zip", "linux")),
			testRelease("4.1.2", testArtifact("s-b", "https://example.invalid/b.zip", "linux")),
		),
	)}
	report := renderDiff(oldSnapshot, newSnapshot)
	first := strings.Index(report, "**4.1.10**")
	second := strings.Index(report, "**4.1.2**")
	if first == -1 || second == -1 || first > second {
		t.Fatalf("added releases not newest-first: %s", report)
	}
}
