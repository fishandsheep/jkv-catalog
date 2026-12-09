package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	testSHA256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testSHA512 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func TestAttachUpstreamSHA256GroovyAndSpringBoot(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/dist/groovy/6.0.0/distribution/apache-groovy-binary-6.0.0.zip.sha256", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(testSHA256 + "  apache-groovy-binary-6.0.0.zip\n"))
	})
	// Central publishes bare hashes; older artifacts simply lack the file.
	mux.HandleFunc("/maven2/org/springframework/boot/spring-boot-cli/4.2.0/spring-boot-cli-4.2.0-bin.zip.sha256", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.ToUpper(testSHA256)))
	})
	mux.HandleFunc("/dist/maven/maven-3/3.9.16/binaries/apache-maven-3.9.16-bin.tar.gz.sha256", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	// Point the canonical bases at the test server.
	out := []Discovery{
		{Candidate: "groovy", Vendor: "apache", Version: "6.0.0", URL: "https://mirrors.aliyun.com/apache/groovy/6.0.0/distribution/apache-groovy-binary-6.0.0.zip", ArchiveType: "zip"},
		{Candidate: "springboot", Vendor: "spring", Version: "4.2.0", URL: "https://maven.aliyun.com/repository/central/org/springframework/boot/spring-boot-cli/4.2.0/spring-boot-cli-4.2.0-bin.zip", ArchiveType: "zip"},
		{Candidate: "maven", Vendor: "apache", Version: "3.9.16", URL: "https://mirrors.aliyun.com/apache/maven/maven-3/3.9.16/binaries/apache-maven-3.9.16-bin.tar.gz", ArchiveType: "tar.gz"},
		{Candidate: "java", Vendor: "temurin", Version: "21.0.8+9", URL: "https://mirrors.tuna.tsinghua.edu.cn/Adoptium/21/jdk/x64/linux/x.tar.gz", ArchiveType: "tar.gz"},
	}

	if err := AttachUpstreamSHA256(context.Background(), server.Client(), server.URL+"/dist/", server.URL+"/maven2/", out); err != nil {
		t.Fatalf("AttachUpstreamSHA256: %v", err)
	}
	if out[0].Checksum == nil || out[0].Checksum.Value != testSHA256 || out[0].Checksum.Algorithm != "sha256" {
		t.Fatalf("groovy checksum = %#v", out[0].Checksum)
	}
	if out[0].Checksum.Source != "upstream" || !strings.HasSuffix(out[0].Checksum.SourceURL, ".sha256") {
		t.Fatalf("groovy checksum metadata = %#v", out[0].Checksum)
	}
	if out[1].Checksum == nil || out[1].Checksum.Value != testSHA256 {
		t.Fatalf("springboot checksum = %#v (uppercase digest must normalize)", out[1].Checksum)
	}
	// Maven has no .sha256 on the archive; java is not a canonical candidate.
	if out[2].Checksum != nil || out[3].Checksum != nil {
		t.Fatalf("unexpected checksums: %#v / %#v", out[2].Checksum, out[3].Checksum)
	}
}

func TestAttachUpstreamSHA256BestEffort(t *testing.T) {
	// Every fetch fails; enrichment must not error.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	out := []Discovery{
		{Candidate: "groovy", Vendor: "apache", Version: "6.0.0", URL: "https://mirrors.aliyun.com/apache/groovy/6.0.0/distribution/apache-groovy-binary-6.0.0.zip", ArchiveType: "zip"},
	}
	if err := AttachUpstreamSHA256(context.Background(), server.Client(), server.URL+"/dist/", "https://repo1.maven.org/maven2/", out); err != nil {
		t.Fatalf("best-effort attach must not fail: %v", err)
	}
	if out[0].Checksum != nil {
		t.Fatalf("checksum = %#v, want nil after failed fetch", out[0].Checksum)
	}
}

func TestCentralMirrorPath(t *testing.T) {
	t.Parallel()
	if path, ok := centralMirrorPath("https://maven.aliyun.com/repository/central/org/x/1.0/x-1.0.zip"); !ok || path != "org/x/1.0/x-1.0.zip" {
		t.Fatalf("centralMirrorPath = %q, %v", path, ok)
	}
	if _, ok := centralMirrorPath("https://mirrors.aliyun.com/apache/groovy/6.0.0/"); ok {
		t.Fatal("apache mirror URL must not match central mapping")
	}
}
