// Package snapshot builds and validates immutable Catalog v1 payloads.
//
// The validation rules mirror the jkv client's catalog parser
// (fishandsheep/jkv internal/catalog/v1.go). The producer must be at least as
// strict as the client: a snapshot we publish that the client rejects would
// fail every installed jkv at once. Where the producer is stricter than the
// client (unknown JSON fields, future timestamps, release ordering), that is
// intentional input hygiene for the data repository.
package snapshot

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/fishandsheep/jkv-catalog/internal/versions"
)

// Limits mirror the client's parser so the producer never publishes a payload
// the client refuses by size or count.
const (
	maxURLBytes         = 2_048
	maxIdentifierBytes  = 128
	maxDescriptionBytes = 2_048
	maxRedirectHosts    = 5
	maxCandidates       = 500
	maxReleases         = 50_000
	maxArtifacts        = 100_000
	maxSnapshotBytes    = 8 << 20
)

// publishedAtSkew tolerates clock drift and timezone confusion in generated
// timestamps while still catching year-level typos.
const publishedAtSkew = 24 * time.Hour

var (
	gitSHA       = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	identifierRE = regexp.MustCompile(`^[^/\\[:cntrl:]]+$`)
	homeEnvRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*_HOME$`)
)

var platformsV1 = map[string]bool{
	"linux/x64":       true,
	"linux/aarch64":   true,
	"darwin/x64":      true,
	"darwin/aarch64":  true,
	"windows/x64":     true,
	"windows/aarch64": true,
}

var reservedHomeEnvs = map[string]bool{"HOME": true, "PATH": true, "JAVA_TOOL_OPTIONS": true}

// Snapshot is Catalog v1's signed payload. Field order is deliberately stable.
type Snapshot struct {
	SchemaVersion    int          `json:"schema_version"`
	Sequence         uint64       `json:"sequence"`
	PublishedAt      string       `json:"published_at"`
	SourceCommit     string       `json:"source_commit"`
	MinClientVersion string       `json:"min_client_version"`
	Candidates       []Candidate  `json:"candidates"`
	Revocations      []Revocation `json:"revocations,omitempty"`
}

type Candidate struct {
	Name          string   `json:"name"`
	DisplayName   string   `json:"display_name"`
	Description   string   `json:"description"`
	Homepage      string   `json:"homepage"`
	HomeEnv       string   `json:"home_env,omitempty"`
	DefaultVendor string   `json:"default_vendor"`
	Vendors       []Vendor `json:"vendors"`
}

type Vendor struct {
	Name        string    `json:"name"`
	DisplayName string    `json:"display_name"`
	Releases    []Release `json:"releases"`
}
type Release struct {
	Version     string     `json:"version"`
	Selector    string     `json:"selector"`
	SupportTier string     `json:"support_tier"`
	Artifacts   []Artifact `json:"artifacts"`
}
type Artifact struct {
	ArtifactID           string     `json:"artifact_id"`
	ArchiveType          string     `json:"archive_type"`
	Platforms            []Platform `json:"platforms"`
	URL                  string     `json:"url"`
	AllowedRedirectHosts []string   `json:"allowed_redirect_hosts,omitempty"`
	Checksum             *Checksum  `json:"checksum,omitempty"`
}
type Platform struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}
type Checksum struct {
	Algorithm string `json:"algorithm"`
	Value     string `json:"value"`
	Source    string `json:"source"`
	SourceURL string `json:"source_url,omitempty"`
}
type Revocation struct {
	ArtifactID            string `json:"artifact_id"`
	Reason                string `json:"reason"`
	Message               string `json:"message,omitempty"`
	RevokedAt             string `json:"revoked_at"`
	ReplacementArtifactID string `json:"replacement_artifact_id,omitempty"`
}

// Build validates declarative data then emits canonical, LF-terminated JSON.
func Build(data []byte) ([]byte, error) {
	value, err := Parse(data)
	if err != nil {
		return nil, err
	}
	return Encode(value)
}

// Encode validates an in-memory snapshot and emits canonical JSON.
func Encode(value Snapshot) ([]byte, error) {
	if err := validate(value, true); err != nil {
		return nil, err
	}
	out, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode snapshot: %w", err)
	}
	return append(out, '\n'), nil
}

// Parse decodes raw snapshot bytes and verifies every protocol constraint.
func Parse(data []byte) (Snapshot, error) {
	return parse(data, true)
}

// ParseLenient decodes raw snapshot bytes and verifies every protocol
// constraint except release ordering. It exists for reading historical data
// written before newest-first ordering was enforced; merge re-sorts releases
// before encoding. Everything else stays strict.
func ParseLenient(data []byte) (Snapshot, error) {
	return parse(data, false)
}

func parse(data []byte, enforceOrder bool) (Snapshot, error) {
	if len(data) > maxSnapshotBytes {
		return Snapshot{}, fmt.Errorf("snapshot exceeds %d bytes", maxSnapshotBytes)
	}
	var value Snapshot
	if err := decode(data, &value); err != nil {
		return Snapshot{}, err
	}
	if err := validate(value, enforceOrder); err != nil {
		return Snapshot{}, err
	}
	return value, nil
}

// Validate accepts raw snapshot bytes and verifies protocol constraints.
func Validate(data []byte) error {
	_, err := Parse(data)
	return err
}

func decode(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid snapshot JSON: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return errors.New("invalid snapshot JSON: trailing data")
	}
	return nil
}

func validate(value Snapshot, enforceOrder bool) error {
	if value.SchemaVersion != 1 {
		return fmt.Errorf("unsupported schema version %d", value.SchemaVersion)
	}
	if value.Sequence == 0 {
		return errors.New("sequence must be positive")
	}
	if err := validatePublishedAt(value.PublishedAt); err != nil {
		return err
	}
	if !gitSHA.MatchString(value.SourceCommit) {
		return errors.New("source_commit must be a 40-character Git SHA")
	}
	if err := validateText("min_client_version", value.MinClientVersion, maxIdentifierBytes, true); err != nil {
		return err
	}
	if len(value.Candidates) == 0 {
		return errors.New("candidates is required")
	}
	if len(value.Candidates) > maxCandidates {
		return fmt.Errorf("candidate count exceeds %d", maxCandidates)
	}
	candidates, selectors, artifacts, revoked := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	releases, checked := 0, 0
	for _, candidate := range value.Candidates {
		if err := validateCandidate(candidate); err != nil {
			return fmt.Errorf("candidate %q: %w", candidate.Name, err)
		}
		if candidates[candidate.Name] {
			return fmt.Errorf("duplicate candidate %q", candidate.Name)
		}
		candidates[candidate.Name] = true
		vendors, hasDefault, defaultRelease := map[string]bool{}, false, false
		for _, vendor := range candidate.Vendors {
			if vendors[vendor.Name] {
				return fmt.Errorf("candidate %q has duplicate vendor %q", candidate.Name, vendor.Name)
			}
			vendors[vendor.Name] = true
			if vendor.Name == candidate.DefaultVendor {
				hasDefault = true
			}
			previous := ""
			versionsSeen := map[string]bool{}
			for _, release := range vendor.Releases {
				releases++
				if releases > maxReleases {
					return fmt.Errorf("release count exceeds %d", maxReleases)
				}
				if err := validateRelease(release); err != nil {
					return fmt.Errorf("candidate %q vendor %q release: %w", candidate.Name, vendor.Name, err)
				}
				if versionsSeen[release.Version] {
					return fmt.Errorf("candidate %q vendor %q has duplicate release version %q", candidate.Name, vendor.Name, release.Version)
				}
				versionsSeen[release.Version] = true
				if enforceOrder && previous != "" && versions.Compare(release.Version, previous) > 0 {
					return fmt.Errorf("candidate %q vendor %q releases are not newest-first: %q follows %q", candidate.Name, vendor.Name, release.Version, previous)
				}
				previous = release.Version
				selectorKey := candidate.Name + "\x00" + release.Selector
				if selectors[selectorKey] {
					return fmt.Errorf("duplicate release selector %q", release.Selector)
				}
				selectors[selectorKey] = true
				if vendor.Name == candidate.DefaultVendor {
					defaultRelease = true
				}
				platforms := map[string]bool{}
				for _, artifact := range release.Artifacts {
					checked++
					if checked > maxArtifacts {
						return fmt.Errorf("artifact count exceeds %d", maxArtifacts)
					}
					if artifacts[artifact.ArtifactID] {
						return fmt.Errorf("duplicate artifact ID %q", artifact.ArtifactID)
					}
					if err := validateArtifact(artifact); err != nil {
						return fmt.Errorf("artifact %q: %w", artifact.ArtifactID, err)
					}
					artifacts[artifact.ArtifactID] = true
					for _, platform := range artifact.Platforms {
						key := platform.OS + "/" + platform.Arch
						if platforms[key] {
							return fmt.Errorf("release %q has multiple artifacts for %s", release.Selector, key)
						}
						platforms[key] = true
					}
				}
			}
		}
		if !hasDefault || !defaultRelease {
			return fmt.Errorf("candidate %q default vendor has no release", candidate.Name)
		}
	}
	for _, item := range value.Revocations {
		if err := validateRevocation(item); err != nil {
			return fmt.Errorf("revocation %q: %w", item.ArtifactID, err)
		}
		if revoked[item.ArtifactID] {
			return fmt.Errorf("duplicate revocation %q", item.ArtifactID)
		}
		revoked[item.ArtifactID] = true
		if artifacts[item.ArtifactID] {
			return fmt.Errorf("revoked artifact %q is active", item.ArtifactID)
		}
	}
	for _, item := range value.Revocations {
		if item.ReplacementArtifactID != "" && revoked[item.ReplacementArtifactID] {
			return fmt.Errorf("replacement artifact %q is also revoked", item.ReplacementArtifactID)
		}
	}
	return nil
}

func validateCandidate(candidate Candidate) error {
	if err := validateSegment("candidate name", candidate.Name); err != nil {
		return err
	}
	if err := validateText("display_name", candidate.DisplayName, maxDescriptionBytes, true); err != nil {
		return err
	}
	if err := validateText("description", candidate.Description, maxDescriptionBytes, true); err != nil {
		return err
	}
	if err := validateHTTPSURL("homepage", candidate.Homepage); err != nil {
		return err
	}
	if candidate.HomeEnv != "" {
		if !homeEnvRE.MatchString(candidate.HomeEnv) {
			return fmt.Errorf("home_env %q is not a safe *_HOME name", candidate.HomeEnv)
		}
		if reservedHomeEnvs[candidate.HomeEnv] {
			return fmt.Errorf("home_env %q is reserved", candidate.HomeEnv)
		}
	}
	if err := validateSegment("default_vendor", candidate.DefaultVendor); err != nil {
		return err
	}
	if len(candidate.Vendors) == 0 {
		return errors.New("must contain at least one vendor")
	}
	return nil
}

func validateVendor(vendor Vendor) error {
	if err := validateSegment("vendor name", vendor.Name); err != nil {
		return err
	}
	if err := validateText("vendor display_name", vendor.DisplayName, maxDescriptionBytes, true); err != nil {
		return err
	}
	if len(vendor.Releases) == 0 {
		return errors.New("vendor must contain at least one release")
	}
	return nil
}

func validateRelease(release Release) error {
	if err := validateSegment("version", release.Version); err != nil {
		return err
	}
	if !versions.Stable(release.Version) {
		return fmt.Errorf("version %q is not a stable release", release.Version)
	}
	if err := validateSegment("selector", release.Selector); err != nil {
		return err
	}
	if release.SupportTier != "core" && release.SupportTier != "beta" {
		return fmt.Errorf("unsupported support tier %q", release.SupportTier)
	}
	if len(release.Artifacts) == 0 {
		return errors.New("must contain at least one artifact")
	}
	return nil
}

func validateArtifact(artifact Artifact) error {
	// The client validates artifact_id as text only (its own fixtures contain
	// "/" separators), so the producer must too. Generated IDs never use them.
	if err := validateText("artifact_id", artifact.ArtifactID, maxIdentifierBytes, true); err != nil {
		return err
	}
	if artifact.ArchiveType != "zip" && artifact.ArchiveType != "tar.gz" && artifact.ArchiveType != "tgz" {
		return fmt.Errorf("unsupported archive type %q", artifact.ArchiveType)
	}
	if err := validateHTTPSURL("url", artifact.URL); err != nil {
		return err
	}
	if len(artifact.Platforms) == 0 {
		return errors.New("must declare at least one platform")
	}
	for index, platform := range artifact.Platforms {
		key := platform.OS + "/" + platform.Arch
		if !platformsV1[key] {
			return fmt.Errorf("platform %d %q is not supported by v1", index, key)
		}
	}
	if len(artifact.AllowedRedirectHosts) > maxRedirectHosts {
		return fmt.Errorf("allowed redirect hosts exceeds %d", maxRedirectHosts)
	}
	seenHosts := map[string]bool{}
	for _, host := range artifact.AllowedRedirectHosts {
		if err := validateRedirectHost(host); err != nil {
			return err
		}
		normalized := strings.ToLower(host)
		if seenHosts[normalized] {
			return fmt.Errorf("duplicate redirect host %q", host)
		}
		seenHosts[normalized] = true
	}
	if artifact.Checksum == nil {
		return nil
	}
	switch artifact.Checksum.Algorithm {
	case "sha256":
		if len(artifact.Checksum.Value) != sha256.Size*2 {
			return fmt.Errorf("checksum value must be %d hexadecimal characters", sha256.Size*2)
		}
	case "sha512":
		if len(artifact.Checksum.Value) != sha512.Size*2 {
			return fmt.Errorf("checksum value must be %d hexadecimal characters", sha512.Size*2)
		}
	default:
		return fmt.Errorf("unsupported checksum algorithm %q", artifact.Checksum.Algorithm)
	}
	if _, err := hex.DecodeString(artifact.Checksum.Value); err != nil {
		return fmt.Errorf("checksum value is not hexadecimal: %w", err)
	}
	switch artifact.Checksum.Source {
	case "upstream", "mirror", "catalog-computed":
	default:
		return fmt.Errorf("unsupported checksum source %q", artifact.Checksum.Source)
	}
	if artifact.Checksum.SourceURL != "" {
		if err := validateHTTPSURL("checksum source_url", artifact.Checksum.SourceURL); err != nil {
			return err
		}
	}
	return nil
}

func validateRevocation(item Revocation) error {
	if err := validateText("revocation artifact_id", item.ArtifactID, maxIdentifierBytes, true); err != nil {
		return err
	}
	if err := validateText("revocation reason", item.Reason, maxDescriptionBytes, true); err != nil {
		return err
	}
	if err := validateText("revocation message", item.Message, maxDescriptionBytes, false); err != nil {
		return err
	}
	if _, err := time.Parse(time.RFC3339, item.RevokedAt); item.RevokedAt == "" || err != nil {
		return errors.New("revoked_at must be RFC3339")
	}
	if item.ReplacementArtifactID == "" {
		return nil
	}
	if err := validateText("replacement_artifact_id", item.ReplacementArtifactID, maxIdentifierBytes, true); err != nil {
		return err
	}
	if item.ReplacementArtifactID == item.ArtifactID {
		return errors.New("replacement artifact cannot equal revoked artifact")
	}
	return nil
}

func validatePublishedAt(value string) error {
	parsed, err := time.Parse(time.RFC3339, value)
	if value == "" || err != nil {
		return errors.New("published_at must be RFC3339")
	}
	if time.Until(parsed) > publishedAtSkew {
		return errors.New("published_at must not be in the future")
	}
	return nil
}

func validateSegment(label, value string) error {
	if err := validateText(label, value, maxIdentifierBytes, true); err != nil {
		return err
	}
	if !identifierRE.MatchString(value) || strings.TrimSpace(value) != value {
		return fmt.Errorf("%s contains unsafe characters", label)
	}
	return nil
}

func validateText(label, value string, maxBytes int, required bool) error {
	if value == "" {
		if required {
			return fmt.Errorf("%s is required", label)
		}
		return nil
	}
	if len(value) > maxBytes {
		return fmt.Errorf("%s exceeds %d bytes", label, maxBytes)
	}
	if !utf8.ValidString(value) {
		return fmt.Errorf("%s is not valid UTF-8", label)
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return fmt.Errorf("%s contains a control character", label)
		}
	}
	return nil
}

func validateHTTPSURL(label, raw string) error {
	if len(raw) > maxURLBytes {
		return fmt.Errorf("%s exceeds %d bytes", label, maxURLBytes)
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.Hostname() == "" || parsed.User != nil {
		return fmt.Errorf("%s must be an HTTPS URL without credentials", label)
	}
	if isPrivateHost(parsed.Hostname()) {
		return fmt.Errorf("%s must not target a private or local host", label)
	}
	return nil
}

func validateRedirectHost(host string) error {
	if len(host) > maxIdentifierBytes || host == "" || strings.TrimSpace(host) != host || strings.ContainsAny(host, `/\\@?#`) {
		return fmt.Errorf("redirect host %q is invalid", host)
	}
	parsed, err := url.Parse("https://" + host)
	if err != nil || parsed.Host != host || parsed.Hostname() == "" || isPrivateHost(parsed.Hostname()) {
		return fmt.Errorf("redirect host %q is invalid", host)
	}
	return nil
}

func isPrivateHost(host string) bool {
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") || strings.HasSuffix(lower, ".local") {
		return true
	}
	ip := net.ParseIP(lower)
	return ip != nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast())
}
