package snapshot

import (
	"bytes"
	"crypto/sha512"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildProducesDeterministicValidatedSnapshot(t *testing.T) {
	t.Parallel()

	input := []byte(`{
  "schema_version": 1,
  "sequence": 1,
  "published_at": "2026-07-30T00:00:00Z",
  "source_commit": "0123456789012345678901234567890123456789",
  "min_client_version": "0.0.1",
  "candidates": [{
    "name": "maven",
    "display_name": "Apache Maven",
    "description": "Build automation",
    "homepage": "https://maven.apache.org/",
    "default_vendor": "apache",
    "vendors": [{
      "name": "apache",
      "display_name": "Apache",
      "releases": [{
        "version": "3.9.11",
        "selector": "3.9.11",
        "support_tier": "core",
        "artifacts": [{
          "artifact_id": "maven-3.9.11-linux-x64",
          "platforms": [{"os":"linux","arch":"x64"}],
          "archive_type": "tar.gz",
          "url": "https://example.com/maven-3.9.11.tar.gz"
        }]
      }]
    }]
  }]
}`)

	first, err := Build(input)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	second, err := Build(input)
	if err != nil {
		t.Fatalf("Build second: %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("Build output differs for same input")
	}
	if err := Validate(first); err != nil {
		t.Fatalf("Validate output: %v", err)
	}
}

func TestBuildLatestBindsSnapshotHashAndSequence(t *testing.T) {
	t.Parallel()
	snapshot := []byte(`{"schema_version":1,"sequence":42,"published_at":"2026-07-30T00:00:00Z","source_commit":"0123456789012345678901234567890123456789","min_client_version":"0.0.1","candidates":[{"name":"maven","display_name":"Maven","description":"Build tool","homepage":"https://maven.apache.org/","default_vendor":"apache","vendors":[{"name":"apache","display_name":"Apache","releases":[{"version":"3.9.11","selector":"3.9.11","support_tier":"core","artifacts":[{"artifact_id":"maven-x64","archive_type":"zip","platforms":[{"os":"linux","arch":"x64"}],"url":"https://example.com/maven.zip"}]}]}]}]}`)
	latestBytes, err := BuildLatest(snapshot, "catalog-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var latest Latest
	if err := json.Unmarshal(latestBytes, &latest); err != nil {
		t.Fatal(err)
	}
	if latest.Sequence != 42 || latest.ReleaseTag != "catalog-v1-000042" || latest.SnapshotSHA256 == "" {
		t.Fatalf("latest = %#v", latest)
	}
}

func TestValidateRejectsMilestoneRelease(t *testing.T) {
	data := []byte(`{"schema_version":1,"sequence":1,"published_at":"2026-07-30T00:00:00Z","source_commit":"0123456789012345678901234567890123456789","min_client_version":"0.0.1","candidates":[{"name":"springboot","display_name":"Spring Boot","description":"CLI","homepage":"https://spring.io/","default_vendor":"spring","vendors":[{"name":"spring","display_name":"Spring","releases":[{"version":"4.1.0-M4","selector":"4.1.0-M4","support_tier":"beta","artifacts":[{"artifact_id":"springboot-m4","archive_type":"zip","platforms":[{"os":"linux","arch":"x64"}],"url":"https://example.test/spring.zip"}]}]}]}]}`)
	if err := Validate(data); err == nil {
		t.Fatal("milestone release accepted")
	}
}

func TestValidateAcceptsSHA512Checksum(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "fixtures", "minimal-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var snapshot Snapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatal(err)
	}
	for i := range snapshot.Candidates {
		for vi := range snapshot.Candidates[i].Vendors {
			for ri := range snapshot.Candidates[i].Vendors[vi].Releases {
				for ai := range snapshot.Candidates[i].Vendors[vi].Releases[ri].Artifacts {
					snapshot.Candidates[i].Vendors[vi].Releases[ri].Artifacts[ai].Checksum = &Checksum{
						Algorithm: "sha512",
						Value:     strings.Repeat("b", sha512.Size*2),
						Source:    "upstream",
					}
				}
			}
		}
	}
	normalized, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(normalized); err != nil {
		t.Fatalf("sha512 checksum rejected: %v", err)
	}
	bad := strings.Repeat("b", sha512.Size*2-1)
	for i := range snapshot.Candidates {
		for vi := range snapshot.Candidates[i].Vendors {
			for ri := range snapshot.Candidates[i].Vendors[vi].Releases {
				for ai := range snapshot.Candidates[i].Vendors[vi].Releases[ri].Artifacts {
					snapshot.Candidates[i].Vendors[vi].Releases[ri].Artifacts[ai].Checksum.Value = bad
				}
			}
		}
	}
	normalized, err = json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(normalized); err == nil {
		t.Fatal("short sha512 checksum accepted")
	}
}
