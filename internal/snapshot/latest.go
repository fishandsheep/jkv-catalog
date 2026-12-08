package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
)

var releaseTagRE = regexp.MustCompile(`^catalog-v1-[0-9]{6}$`)

// Latest binds an immutable Snapshot asset to its monotonically increasing tag.
type Latest struct {
	SchemaVersion  int    `json:"schema_version"`
	Sequence       uint64 `json:"sequence"`
	SnapshotSHA256 string `json:"snapshot_sha256"`
	ReleaseTag     string `json:"release_tag"`
	SnapshotAsset  string `json:"snapshot_asset"`
}

// BuildLatest emits canonical latest pointer bytes after validating Snapshot.
func BuildLatest(snapshotBytes []byte, asset string) ([]byte, error) {
	value, err := Parse(snapshotBytes)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(snapshotBytes)
	latest := Latest{
		SchemaVersion:  1,
		Sequence:       value.Sequence,
		SnapshotSHA256: hex.EncodeToString(hash[:]),
		ReleaseTag:     fmt.Sprintf("catalog-v1-%06d", value.Sequence),
		SnapshotAsset:  asset,
	}
	if err := ValidateLatest(latest); err != nil {
		return nil, err
	}
	out, err := json.MarshalIndent(latest, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// ValidateLatest checks the pointer against the client's latest contract:
// sequence fits the six-digit release tag, the tag sequence matches, and the
// asset is a plain JSON filename.
func ValidateLatest(latest Latest) error {
	if latest.SchemaVersion != 1 {
		return fmt.Errorf("unsupported schema version %d", latest.SchemaVersion)
	}
	if latest.Sequence == 0 || latest.Sequence > 999999 {
		return errors.New("sequence must fit six-digit release tag")
	}
	if len(latest.SnapshotSHA256) != sha256.Size*2 {
		return errors.New("snapshot_sha256 must be 64 hexadecimal characters")
	}
	if _, err := hex.DecodeString(latest.SnapshotSHA256); err != nil {
		return fmt.Errorf("snapshot_sha256 is not hexadecimal: %w", err)
	}
	if !releaseTagRE.MatchString(latest.ReleaseTag) {
		return errors.New("release_tag must match catalog-v1-NNNNNN")
	}
	tagSequence, _ := strconv.ParseUint(latest.ReleaseTag[len("catalog-v1-"):], 10, 64)
	if tagSequence != latest.Sequence {
		return fmt.Errorf("release_tag sequence %d does not match sequence %d", tagSequence, latest.Sequence)
	}
	if err := validateText("snapshot_asset", latest.SnapshotAsset, maxIdentifierBytes, true); err != nil {
		return err
	}
	if containsAny(latest.SnapshotAsset, `/\\`) || !regexp.MustCompile(`\.json$`).MatchString(latest.SnapshotAsset) {
		return errors.New("snapshot_asset must be a JSON filename without a path")
	}
	return nil
}

func containsAny(value, chars string) bool {
	for _, r := range value {
		for _, c := range chars {
			if r == c {
				return true
			}
		}
	}
	return false
}
