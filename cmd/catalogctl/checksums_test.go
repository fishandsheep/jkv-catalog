package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fishandsheep/jkv-catalog/internal/snapshot"
)

func TestComputeAndApplyChecksums(t *testing.T) {
	payload := strings.Repeat("jkv-catalog-bytes", 2048)
	want := sha256.Sum256([]byte(payload))
	mux := http.NewServeMux()
	mux.HandleFunc("/small.zip", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(payload))
	})
	mux.HandleFunc("/large.zip", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat(payload, 8)))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	value := baseMeta(1)
	value.Candidates = []snapshot.Candidate{testCandidate("maven", "apache",
		testVendor("apache",
			testRelease("3.9.16",
				testArtifact("a-small", "https://mirror.example.invalid/small.zip", "linux"),
				testArtifact("a-large", "https://mirror.example.invalid/large.zip", "darwin"),
			),
		),
	)}
	urls := missingChecksumURLs(value)
	if len(urls) != 2 {
		t.Fatalf("missing checksum URLs = %v", urls)
	}
	remap := map[string]string{
		"https://mirror.example.invalid/small.zip": server.URL + "/small.zip",
		"https://mirror.example.invalid/large.zip": server.URL + "/large.zip",
	}
	probes := make([]string, 0, len(urls))
	for _, u := range urls {
		probes = append(probes, remap[u])
	}
	digests, stats := computeChecksums(t.Context(), server.Client(), probes, 2, int64(len(payload))+8, 1<<30)
	if stats.computed != 1 || stats.skipped != 1 {
		t.Fatalf("stats = %#v, want one computed, one skipped as too large", stats)
	}
	byProbe := map[string]string{}
	for _, probe := range probes {
		if digest, ok := digests[probe]; ok {
			byProbe[keyByValue(remap, probe)] = digest
		}
	}
	applyComputedChecksums(&value, byProbe)

	release := value.Candidates[0].Vendors[0].Releases[0]
	var small, large *snapshot.Artifact
	for index := range release.Artifacts {
		switch release.Artifacts[index].ArtifactID {
		case "a-small":
			small = &release.Artifacts[index]
		case "a-large":
			large = &release.Artifacts[index]
		}
	}
	if small == nil || small.Checksum == nil || small.Checksum.Value != hex.EncodeToString(want[:]) {
		t.Fatalf("small artifact checksum = %#v", small)
	}
	if small.Checksum.Source != "catalog-computed" || small.Checksum.Algorithm != "sha256" {
		t.Fatalf("small checksum metadata = %#v", small.Checksum)
	}
	if large == nil || large.Checksum != nil {
		t.Fatalf("large artifact should stay checksum-free: %#v", large)
	}
	if _, err := snapshot.Encode(value); err != nil {
		t.Fatalf("encoded snapshot invalid: %v", err)
	}
}

func TestComputeChecksumsStopsAtBudget(t *testing.T) {
	payload := strings.Repeat("x", 4096)
	mux := http.NewServeMux()
	mux.HandleFunc("/one.zip", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(payload)) })
	mux.HandleFunc("/two.zip", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(payload)) })
	server := httptest.NewServer(mux)
	defer server.Close()

	// Budget of exactly one download: whichever job runs first computes, the
	// other is skipped.
	digests, stats := computeChecksums(t.Context(), server.Client(), []string{server.URL + "/one.zip", server.URL + "/two.zip"}, 1, 1<<20, int64(len(payload)))
	if stats.computed != 1 || stats.skipped != 1 {
		t.Fatalf("stats = %#v, want one computed, one budget-skipped", stats)
	}
	if stats.bytes != int64(len(payload)) {
		t.Fatalf("bytes = %d, want %d", stats.bytes, len(payload))
	}
	if len(digests) != 1 {
		t.Fatalf("digests = %#v", digests)
	}
}

func TestMissingChecksumURLsDeduplicates(t *testing.T) {
	value := baseMeta(1)
	same := testArtifact("a", "https://example.invalid/same.zip", "linux")
	other := testArtifact("b", "https://example.invalid/same.zip", "windows")
	value.Candidates = []snapshot.Candidate{testCandidate("maven", "apache",
		testVendor("apache", testRelease("1.0.0", same, other)),
	)}
	urls := missingChecksumURLs(value)
	if len(urls) != 1 || urls[0] != "https://example.invalid/same.zip" {
		t.Fatalf("urls = %v", urls)
	}
}
