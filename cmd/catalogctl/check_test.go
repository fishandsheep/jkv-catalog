package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fishandsheep/jkv-catalog/internal/provider"
	"github.com/fishandsheep/jkv-catalog/internal/snapshot"
)

func TestCheckPrunesOnlyDefinitiveDeadURLs(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/alive.zip", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/dead.zip", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/forbidden.zip", func(w http.ResponseWriter, r *http.Request) {
		// A rate-limited or auth-walled host: never prune on this.
		w.WriteHeader(http.StatusForbidden)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	// Snapshot URLs must be HTTPS; probe the test server and relabel results.
	remap := map[string]string{
		server.URL + "/alive.zip":     "https://mirror.example.invalid/alive.zip",
		server.URL + "/dead.zip":      "https://mirror.example.invalid/dead.zip",
		server.URL + "/forbidden.zip": "https://mirror.example.invalid/forbidden.zip",
	}
	value := baseMeta(1)
	value.Candidates = []snapshot.Candidate{testCandidate("maven", "apache",
		testVendor("apache",
			testRelease("3.9.16", testArtifact("a-alive", remap[server.URL+"/alive.zip"], "linux")),
			testRelease("3.9.10", testArtifact("a-dead", remap[server.URL+"/dead.zip"], "linux")),
			testRelease("3.8.8", testArtifact("a-unknown", remap[server.URL+"/forbidden.zip"], "linux")),
		),
	)}

	urls := uniqueArtifactURLs(value)
	probes := make([]string, 0, len(urls))
	for _, u := range urls {
		probes = append(probes, keyByValue(remap, u))
	}
	checks := provider.Liveness{Concurrency: 3}.Check(t.Context(), probes)
	byURL := map[string]provider.URLCheck{}
	for index, check := range checks {
		check.URL = urls[index]
		byURL[check.URL] = check
	}

	if byURL[remap[server.URL+"/alive.zip"]].Status != provider.CheckAlive {
		t.Fatalf("alive URL = %#v", byURL[remap[server.URL+"/alive.zip"]])
	}
	if byURL[remap[server.URL+"/dead.zip"]].Status != provider.CheckDead {
		t.Fatalf("dead URL = %#v", byURL[remap[server.URL+"/dead.zip"]])
	}
	if byURL[remap[server.URL+"/forbidden.zip"]].Status != provider.CheckUnknown {
		t.Fatalf("forbidden URL = %#v", byURL[remap[server.URL+"/forbidden.zip"]])
	}

	pruned, removed := pruneDeadArtifacts(value, byURL)
	if len(removed) != 1 || removed[0].url != remap[server.URL+"/dead.zip"] {
		t.Fatalf("removed = %#v", removed)
	}
	vendor := pruned.Candidates[0].Vendors[0]
	if len(vendor.Releases) != 2 {
		t.Fatalf("releases after prune = %d, want dead release dropped, unknown kept", len(vendor.Releases))
	}
	for _, release := range vendor.Releases {
		if release.Version == "3.9.10" {
			t.Fatal("dead release survived prune")
		}
	}
	if _, err := snapshot.Encode(pruned); err != nil {
		t.Fatalf("pruned snapshot invalid: %v", err)
	}
}

func keyByValue(mapping map[string]string, value string) string {
	for key, candidate := range mapping {
		if candidate == value {
			return key
		}
	}
	return value
}

func TestCheckReportLines(t *testing.T) {
	value := baseMeta(1)
	value.Candidates = []snapshot.Candidate{testCandidate("maven", "apache",
		testVendor("apache", testRelease("3.9.16", testArtifact("a", "https://example.invalid/maven.tar.gz", "linux"))),
	)}
	byURL := map[string]provider.URLCheck{
		"https://example.invalid/maven.tar.gz": {URL: "https://example.invalid/maven.tar.gz", Status: provider.CheckAlive},
	}
	lines := checkReportLines(value, byURL)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "1 alive") || !strings.Contains(joined, "0 dead") {
		t.Fatalf("report = %s", joined)
	}
}
