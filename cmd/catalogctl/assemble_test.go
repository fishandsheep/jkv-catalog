package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/fishandsheep/jkv-catalog/internal/provider"
	"github.com/fishandsheep/jkv-catalog/internal/snapshot"
)

type stubDiscoverer struct{ candidate string }

func (stub stubDiscoverer) Discover(_ context.Context, platform provider.Platform) ([]provider.Discovery, error) {
	return []provider.Discovery{{
		Candidate: stub.candidate, Vendor: defaultVendorOf(stub.candidate), Version: "1.2.3",
		URL: "https://example.com/" + stub.candidate + ".tar.gz", ArchiveType: "tar.gz", Platform: platform,
	}}, nil
}

func defaultVendorOf(candidate string) string {
	for _, meta := range initialCandidates {
		if meta.name == candidate {
			return meta.defaultVendor
		}
	}
	return ""
}

func TestAssembleWithKeepsCandidateHomeEnv(t *testing.T) {
	discover := func(candidate string) (provider.Discoverer, bool) { return stubDiscoverer{candidate: candidate}, true }
	out, err := assembleWith(context.Background(), discover, 1, "2026-12-09T00:00:00Z", "0123456789012345678901234567890123456789", false)
	if err != nil {
		t.Fatalf("assembleWith: %v", err)
	}
	var value snapshot.Snapshot
	if err := json.Unmarshal(out, &value); err != nil {
		t.Fatalf("decode assembled snapshot: %v", err)
	}
	want := map[string]string{
		"java": "JAVA_HOME", "maven": "MAVEN_HOME", "gradle": "GRADLE_HOME", "ant": "ANT_HOME",
		"groovy": "GROOVY_HOME", "jmeter": "JMETER_HOME", "tomcat": "CATALINA_HOME", "springboot": "SPRING_HOME",
	}
	if len(value.Candidates) != len(want) {
		t.Fatalf("assembled %d candidates, want %d", len(value.Candidates), len(want))
	}
	for _, candidate := range value.Candidates {
		if candidate.HomeEnv != want[candidate.Name] {
			t.Fatalf("candidate %q home_env = %q, want %q", candidate.Name, candidate.HomeEnv, want[candidate.Name])
		}
	}
}
