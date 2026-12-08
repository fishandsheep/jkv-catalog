package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestParseChecksumHex(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF",
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  gradle-9.9.1-bin.zip",
		"hash=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n",
	} {
		got, err := parseChecksumHex([]byte(body))
		if err != nil || got != "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" {
			t.Errorf("parseChecksumHex(%q) = %q, %v", body, got, err)
		}
	}
	for _, body := range []string{"", "tooshort", repeatZ()} {
		if _, err := parseChecksumHex([]byte(body)); err == nil {
			t.Errorf("parseChecksumHex(%q) accepted garbage", body)
		}
	}
}

func repeatZ() string {
	out := make([]byte, 64)
	for index := range out {
		out[index] = 'z'
	}
	return string(out)
}

func TestFetcherGetRetriesTransientFailures(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&requests, 1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("hello"))
	}))
	defer server.Close()

	fetch := newFetcher(server.Client(), 1)
	body, err := fetch.get(context.Background(), server.URL)
	if err != nil || string(body) != "hello" {
		t.Fatalf("get = %q, %v (requests=%d)", body, err, requests)
	}
	if requests != 2 {
		t.Fatalf("requests = %d, want retry after 502", requests)
	}
}

func TestFetcherGetDoesNotRetry404(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&requests, 1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	fetch := newFetcher(server.Client(), 1)
	if _, err := fetch.get(context.Background(), server.URL); err == nil {
		t.Fatal("404 must be an error")
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want no retry on 404", requests)
	}
}

func TestFetcherExistsHeadToGetFallback(t *testing.T) {
	var gets int32
	mux := http.NewServeMux()
	mux.HandleFunc("/alive-head.zip", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		atomic.AddInt32(&gets, 1)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/alive-get-only.zip", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusPartialContent)
	})
	mux.HandleFunc("/dead.zip", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	fetch := newFetcher(server.Client(), 2)
	ctx := context.Background()
	for _, path := range []string{"/alive-head.zip", "/alive-get-only.zip"} {
		if alive, err := fetch.exists(ctx, server.URL+path); err != nil || !alive {
			t.Fatalf("exists(%s) = %v, %v", path, alive, err)
		}
	}
	if alive, err := fetch.exists(ctx, server.URL+"/dead.zip"); err != nil || alive {
		t.Fatalf("exists(dead) = %v, %v", alive, err)
	}
}

func TestAttachUpstreamChecksums(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/gradle-9.9.1-bin.zip.sha256", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"))
	})
	mux.HandleFunc("/gradle-9.9.0-bin.zip.sha256", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  gradle-9.9.0-bin.zip"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<a href="gradle-9.9.1-bin.zip">x</a><a href="gradle-9.9.0-bin.zip">y</a>`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	discoverer := FlatArchive{
		Candidate: "gradle", Vendor: "gradle",
		BaseURL: server.URL + "/", Pattern: `gradle-([0-9]+(?:\.[0-9]+){1,2})-bin`,
		ChecksumBaseURL: server.URL + "/", HTTP: server.Client(),
	}
	got, err := discoverer.Discover(context.Background(), Platform{OS: "linux", Arch: "x64"})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("discoveries = %d", len(got))
	}
	if got[0].Version != "9.9.1" || got[1].Version != "9.9.0" {
		t.Fatalf("order = %s, %s; want numeric descending", got[0].Version, got[1].Version)
	}
	for _, item := range got {
		if item.Checksum == nil || item.Checksum.Value != "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" {
			t.Fatalf("checksum = %#v", item.Checksum)
		}
		if item.Checksum.Source != "upstream" || item.Checksum.SourceURL == "" {
			t.Fatalf("checksum source metadata = %#v", item.Checksum)
		}
	}
}

func TestSortDiscoveriesNewestFirstNumeric(t *testing.T) {
	t.Parallel()
	out := []Discovery{
		{Version: "9.0.65", Platform: Platform{OS: "linux", Arch: "x64"}},
		{Version: "10.1.7", Platform: Platform{OS: "linux", Arch: "x64"}},
		{Version: "10.1.7", Platform: Platform{OS: "darwin", Arch: "x64"}},
	}
	SortDiscoveriesNewestFirst(out)
	want := []string{"10.1.7", "10.1.7", "9.0.65"}
	for index, version := range want {
		if out[index].Version != version {
			t.Fatalf("out[%d] = %s, want %s", index, out[index].Version, version)
		}
	}
}
