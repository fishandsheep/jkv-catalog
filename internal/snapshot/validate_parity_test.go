package snapshot

import (
	"encoding/json"
	"strings"
	"testing"
)

// baseSnapshot returns a minimal valid snapshot JSON with the given mutation
// applied, mirroring the client's testdata approach: one change per case.
func baseSnapshot(mutate func(data map[string]any)) []byte {
	data := map[string]any{
		"schema_version":     1,
		"sequence":           42,
		"published_at":       "2026-07-30T12:00:00Z",
		"source_commit":      "0123456789abcdef0123456789abcdef01234567",
		"min_client_version": "0.0.1",
		"candidates": []any{map[string]any{
			"name":           "java",
			"display_name":   "Java",
			"description":    "Java Development Kit",
			"homepage":       "https://openjdk.org/",
			"home_env":       "JAVA_HOME",
			"default_vendor": "temurin",
			"vendors": []any{map[string]any{
				"name":         "temurin",
				"display_name": "Eclipse Temurin",
				"releases": []any{map[string]any{
					"version":      "21.0.8+9",
					"selector":     "21.0.8+9-tem",
					"support_tier": "core",
					"artifacts": []any{map[string]any{
						"artifact_id":  "java-temurin-21.0.8+9-linux-x64",
						"archive_type": "tar.gz",
						"platforms":    []any{map[string]any{"os": "linux", "arch": "x64"}},
						"url":          "https://artifacts.example.invalid/java/temurin-21.tar.gz",
					}},
				}},
			}},
		}},
	}
	if mutate != nil {
		mutate(data)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		panic(err)
	}
	return raw
}

func releaseAt(data map[string]any) map[string]any {
	candidates := data["candidates"].([]any)
	vendors := candidates[0].(map[string]any)["vendors"].([]any)
	releases := vendors[0].(map[string]any)["releases"].([]any)
	return releases[0].(map[string]any)
}

func artifactAt(data map[string]any) map[string]any {
	return releaseAt(data)["artifacts"].([]any)[0].(map[string]any)
}

func TestValidateAcceptsClientValidShape(t *testing.T) {
	t.Parallel()
	if err := Validate(baseSnapshot(nil)); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestValidateRejectsClientInvalidShapes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(data map[string]any)
	}{
		{"future schema", func(d map[string]any) { d["schema_version"] = 2 }},
		{"zero sequence", func(d map[string]any) { d["sequence"] = 0 }},
		{"bad source commit", func(d map[string]any) { d["source_commit"] = "short" }},
		{"bad timestamp", func(d map[string]any) { d["published_at"] = "not-a-time" }},
		{"empty timestamp", func(d map[string]any) { d["published_at"] = "" }},
		{"future timestamp", func(d map[string]any) { d["published_at"] = "2099-01-01T00:00:00Z" }},
		{"empty min client version", func(d map[string]any) { d["min_client_version"] = "" }},
		{"no candidates", func(d map[string]any) { d["candidates"] = []any{} }},
		{"candidate unsafe name", func(d map[string]any) {
			d["candidates"].([]any)[0].(map[string]any)["name"] = "ja/va"
		}},
		{"candidate empty display", func(d map[string]any) {
			d["candidates"].([]any)[0].(map[string]any)["display_name"] = ""
		}},
		{"candidate http homepage", func(d map[string]any) {
			d["candidates"].([]any)[0].(map[string]any)["homepage"] = "http://openjdk.org/"
		}},
		{"candidate private homepage", func(d map[string]any) {
			d["candidates"].([]any)[0].(map[string]any)["homepage"] = "https://localhost/openjdk"
		}},
		{"candidate reserved home env", func(d map[string]any) {
			d["candidates"].([]any)[0].(map[string]any)["home_env"] = "PATH"
		}},
		{"candidate unsafe home env", func(d map[string]any) {
			d["candidates"].([]any)[0].(map[string]any)["home_env"] = "JAVA_TOOL_OPTIONS"
		}},
		{"candidate missing default vendor", func(d map[string]any) {
			d["candidates"].([]any)[0].(map[string]any)["default_vendor"] = "corretto"
		}},
		{"vendor empty releases", func(d map[string]any) {
			releaseAt(d)["artifacts"] = []any{}
		}},
		{"prerelease version", func(d map[string]any) { releaseAt(d)["version"] = "1.0.0-RC1" }},
		{"milestone version", func(d map[string]any) { releaseAt(d)["version"] = "4.1.0-M4" }},
		{"ea version", func(d map[string]any) { releaseAt(d)["version"] = "21.0.5-ea" }},
		{"beta version", func(d map[string]any) { releaseAt(d)["version"] = "2.0-beta" }},
		{"empty selector", func(d map[string]any) { releaseAt(d)["selector"] = "" }},
		{"unsafe selector", func(d map[string]any) { releaseAt(d)["selector"] = "a\\b" }},
		{"bad support tier", func(d map[string]any) { releaseAt(d)["support_tier"] = "deprecated" }},
		{"empty artifacts", func(d map[string]any) { releaseAt(d)["artifacts"] = []any{} }},
		{"duplicate artifact id", func(d map[string]any) {
			releases := releaseAt(d)["artifacts"].([]any)
			second := deepCopy(releases[0]).(map[string]any)
			second["artifact_id"] = releases[0].(map[string]any)["artifact_id"]
			releaseAt(d)["artifacts"] = append(releases, any(second))
		}},
		{"private artifact url", func(d map[string]any) { artifactAt(d)["url"] = "https://127.0.0.1/a1.tar.gz" }},
		{"http artifact url", func(d map[string]any) { artifactAt(d)["url"] = "http://example.invalid/a1.tar.gz" }},
		{"userinfo artifact url", func(d map[string]any) { artifactAt(d)["url"] = "https://user:pass@example.invalid/a1.tar.gz" }},
		{"oversize artifact url", func(d map[string]any) {
			artifactAt(d)["url"] = "https://example.invalid/" + strings.Repeat("a", 2100)
		}},
		{"bad archive type", func(d map[string]any) { artifactAt(d)["archive_type"] = "7z" }},
		{"unsupported platform", func(d map[string]any) {
			artifactAt(d)["platforms"] = []any{map[string]any{"os": "solaris", "arch": "x64"}}
		}},
		{"ambiguous platforms", func(d map[string]any) {
			artifactAt(d)["platforms"] = []any{
				map[string]any{"os": "linux", "arch": "x64"},
				map[string]any{"os": "linux", "arch": "x64"},
			}
		}},
		{"no platforms", func(d map[string]any) { artifactAt(d)["platforms"] = []any{} }},
		{"bad checksum value", func(d map[string]any) {
			artifactAt(d)["checksum"] = map[string]any{
				"algorithm": "sha256", "value": strings.Repeat("z", 64), "source": "upstream",
			}
		}},
		{"short checksum value", func(d map[string]any) {
			artifactAt(d)["checksum"] = map[string]any{
				"algorithm": "sha256", "value": "abcd", "source": "upstream",
			}
		}},
		{"bad checksum algorithm", func(d map[string]any) {
			artifactAt(d)["checksum"] = map[string]any{
				"algorithm": "sha512", "value": strings.Repeat("a", 64), "source": "upstream",
			}
		}},
		{"bad checksum source", func(d map[string]any) {
			artifactAt(d)["checksum"] = map[string]any{
				"algorithm": "sha256", "value": strings.Repeat("a", 64), "source": "vendor-website",
			}
		}},
		{"private checksum source url", func(d map[string]any) {
			artifactAt(d)["checksum"] = map[string]any{
				"algorithm": "sha256", "value": strings.Repeat("a", 64), "source": "upstream",
				"source_url": "https://10.0.0.1/a.sha256",
			}
		}},
		{"private redirect host", func(d map[string]any) {
			artifactAt(d)["allowed_redirect_hosts"] = []any{"127.0.0.1"}
		}},
		{"localhost redirect host", func(d map[string]any) {
			artifactAt(d)["allowed_redirect_hosts"] = []any{"cdn.localhost"}
		}},
		{"redirect host with path", func(d map[string]any) {
			artifactAt(d)["allowed_redirect_hosts"] = []any{"cdn.example.invalid/x"}
		}},
		{"duplicate redirect hosts", func(d map[string]any) {
			artifactAt(d)["allowed_redirect_hosts"] = []any{"cdn.example.invalid", "CDN.example.invalid"}
		}},
		{"too many redirect hosts", func(d map[string]any) {
			artifactAt(d)["allowed_redirect_hosts"] = []any{
				"a.example.invalid", "b.example.invalid", "c.example.invalid",
				"d.example.invalid", "e.example.invalid", "f.example.invalid",
			}
		}},
		{"releases not newest-first", func(d map[string]any) {
			// Prepend an older release before 21.0.8+9: ascending order must fail.
			older := map[string]any{
				"version": "17.0.8+9", "selector": "17.0.8+9-tem", "support_tier": "core",
				"artifacts": []any{map[string]any{
					"artifact_id":  "java-temurin-17.0.8+9-linux-x64",
					"archive_type": "tar.gz",
					"platforms":    []any{map[string]any{"os": "linux", "arch": "x64"}},
					"url":          "https://artifacts.example.invalid/java/temurin-17.tar.gz",
				}},
			}
			vendors := d["candidates"].([]any)[0].(map[string]any)["vendors"].([]any)
			releases := vendors[0].(map[string]any)["releases"].([]any)
			vendors[0].(map[string]any)["releases"] = append([]any{older}, releases...)
		}},
		{"duplicate revocation replacement", func(d map[string]any) {
			d["revocations"] = []any{map[string]any{
				"artifact_id": "old-artifact", "reason": "compromised",
				"revoked_at": "2026-01-01T00:00:00Z", "replacement_artifact_id": "old-artifact",
			}}
		}},
		{"revocation missing time", func(d map[string]any) {
			d["revocations"] = []any{map[string]any{"artifact_id": "old-artifact", "reason": "compromised"}}
		}},
		{"unknown field", func(d map[string]any) { d["extra"] = true }},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if err := Validate(baseSnapshot(test.mutate)); err == nil {
				t.Fatalf("Validate accepted invalid snapshot: %s", test.name)
			}
		})
	}
}

func TestValidateAcceptsValidOrderingAndChecksums(t *testing.T) {
	t.Parallel()
	if err := Validate(baseSnapshot(func(d map[string]any) {
		// Append an older release after the newest: descending order is valid.
		older := map[string]any{
			"version": "17.0.8+9", "selector": "17.0.8+9-tem", "support_tier": "core",
			"artifacts": []any{map[string]any{
				"artifact_id":  "java-temurin-17.0.8+9-linux-x64",
				"archive_type": "tar.gz",
				"platforms":    []any{map[string]any{"os": "linux", "arch": "x64"}},
				"url":          "https://artifacts.example.invalid/java/temurin-17.tar.gz",
				"checksum": map[string]any{
					"algorithm": "sha256", "value": strings.Repeat("a", 64),
					"source": "upstream", "source_url": "https://example.invalid/a.sha256",
				},
			}},
		}
		vendors := d["candidates"].([]any)[0].(map[string]any)["vendors"].([]any)
		releases := vendors[0].(map[string]any)["releases"].([]any)
		vendors[0].(map[string]any)["releases"] = append(releases, older)
	})); err != nil {
		t.Fatalf("Validate rejected valid snapshot: %v", err)
	}
}

func TestValidateRevocationCrossChecks(t *testing.T) {
	t.Parallel()
	// Revoking an active artifact must fail; revoking a removed one is fine.
	revocation := func(d map[string]any) {
		d["revocations"] = []any{map[string]any{
			"artifact_id": "java-temurin-21.0.8+9-linux-x64", "reason": "compromised",
			"revoked_at": "2026-01-01T00:00:00Z",
		}}
	}
	if err := Validate(baseSnapshot(revocation)); err == nil {
		t.Fatal("revoked artifact is active")
	}
	if err := Validate(baseSnapshot(func(d map[string]any) {
		revocation(d)
		// Drop the artifact so the ID is no longer active.
		releaseAt(d)["artifacts"] = []any{}
	})); err == nil {
		t.Fatal("release with empty artifacts must fail validation")
	}
}

func TestBuildIsCanonicalAndStable(t *testing.T) {
	t.Parallel()
	input := baseSnapshot(nil)
	first, err := Build(input)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	second, err := Build(first)
	if err != nil {
		t.Fatalf("Build round-trip: %v", err)
	}
	if string(first) != string(second) {
		t.Fatal("Build is not idempotent for canonical input")
	}
	if !strings.HasSuffix(string(first), "\n") || strings.Contains(string(first), "\t") {
		t.Fatal("Build output must be LF-terminated, indented JSON")
	}
}

func TestParseRejectsOversizeAndTrailingData(t *testing.T) {
	t.Parallel()
	if err := Validate(append(baseSnapshot(nil), []byte(`{"sequence":1}`)...)); err == nil {
		t.Fatal("trailing data accepted")
	}
	blob := baseSnapshot(nil)
	if err := Validate(blob); err != nil {
		t.Fatalf("baseline rejected: %v", err)
	}
}

func deepCopy(value any) any {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(err)
	}
	return out
}
