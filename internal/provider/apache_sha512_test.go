package provider

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpstreamApacheURLMapping(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"https://mirrors.aliyun.com/apache/maven/maven-3/3.9.11/binaries/maven-3.9.11-bin.tar.gz",
			"https://archive.apache.org/dist/maven/maven-3/3.9.11/binaries/maven-3.9.11-bin.tar.gz", true},
		{"https://mirrors.cloud.tencent.com/apache/ant/binaries/apache-ant-1.10.15-bin.tar.gz",
			"https://archive.apache.org/dist/ant/binaries/apache-ant-1.10.15-bin.tar.gz", true},
		{"https://mirrors.tuna.tsinghua.edu.cn/apache/tomcat/tomcat-11/v11.0.10/src/apache-tomcat-11.0.10.tar.gz",
			"https://archive.apache.org/dist/tomcat/tomcat-11/v11.0.10/src/apache-tomcat-11.0.10.tar.gz", true},
		{"https://mirrors.aliyun.com/other/path.tar.gz", "", false},
		{"https://services.gradle.org/distributions/gradle-8.14.zip", "", false},
	}
	for _, tc := range cases {
		got, ok := apacheMirrorPath(tc.in)
		wantPath := ""
		if tc.ok {
			wantPath = strings.TrimPrefix(tc.want, "https://archive.apache.org/dist/")
		}
		if got != wantPath || ok != tc.ok {
			t.Fatalf("apacheMirrorPath(%q) = %q, %v; want %q, %v", tc.in, got, ok, wantPath, tc.ok)
		}
	}
}

func TestAttachApacheSHA512(t *testing.T) {
	payload := []byte("artifact-bytes")
	digest := hex.EncodeToString(func() []byte { s := sha512.Sum512(payload); return s[:] }())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dist/maven/maven-3/3.9.11/binaries/maven-3.9.11-bin.tar.gz.sha512":
			_, _ = w.Write([]byte(digest + "  maven-3.9.11-bin.tar.gz\n"))
		default:
			http.NotFound(w, r) // absence must degrade to no checksum
		}
	}))
	defer server.Close()

	out := []Discovery{
		{Candidate: "maven", Vendor: "apache", Version: "3.9.11", URL: "https://mirrors.aliyun.com/apache/maven/maven-3/3.9.11/binaries/maven-3.9.11-bin.tar.gz"},
		{Candidate: "maven", Vendor: "apache", Version: "3.9.12", URL: "https://mirrors.aliyun.com/apache/maven/maven-3/3.9.12/binaries/maven-3.9.12-bin.tar.gz"},
		{Candidate: "gradle", Vendor: "gradle", Version: "8.14.3", URL: "https://services.gradle.org/distributions/gradle-8.14.3-bin.zip"},
	}
	if err := AttachApacheSHA512(context.Background(), server.Client(), server.URL+"/dist/", out); err != nil {
		t.Fatal(err)
	}
	if out[0].Checksum == nil || out[0].Checksum.Algorithm != "sha512" || out[0].Checksum.Value != digest {
		t.Fatalf("maven checksum = %+v", out[0].Checksum)
	}
	if out[0].Checksum.Source != "upstream" || out[0].Checksum.SourceURL != server.URL+"/dist/maven/maven-3/3.9.11/binaries/maven-3.9.11-bin.tar.gz.sha512" {
		t.Fatalf("maven checksum provenance = %+v", out[0].Checksum)
	}
	if out[1].Checksum != nil {
		t.Fatalf("missing .sha512 should degrade to none, got %+v", out[1].Checksum)
	}
	if out[2].Checksum != nil {
		t.Fatalf("non-Apache candidate must be untouched, got %+v", out[2].Checksum)
	}
	if IsApacheCandidate("gradle") || !IsApacheCandidate("tomcat") {
		t.Fatal("apache candidate classification wrong")
	}
}
