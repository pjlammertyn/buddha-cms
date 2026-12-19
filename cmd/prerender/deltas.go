package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/klauspost/compress/zstd"
)

// dczSkippableMagic is the RFC 9842 §5 8-byte Zstandard skippable frame prefix
// (magic 0x184D2A5E + 32-byte payload length) preceding the 32-byte dictionary SHA-256.
var dczSkippableMagic = []byte{0x5e, 0x2a, 0x4d, 0x18, 0x20, 0x00, 0x00, 0x00}

const maxDeltasPerAsset = 5

var (
	hashedAssetRe = regexp.MustCompile(`^([A-Za-z0-9._-]+)-([0-9a-f]{8})\.(js|css)$`)
	dczSidecarRe  = regexp.MustCompile(`^([A-Za-z0-9._-]+)-([0-9a-f]{8})\.(js|css)\.dcz\.([0-9a-f]{8})$`)
)

// AssetDeltaEntry describes one prebuilt RFC 9842 dcz delta sidecar on disk.
type AssetDeltaEntry struct {
	Target       string `json:"target"`
	DictFile     string `json:"dict_file"`
	DictID       string `json:"dict_id"`
	DictSHA256SF string `json:"dict_sha256_sf"`
	DeltaFile    string `json:"delta_file"`
	TargetBytes  int    `json:"target_bytes"`
	BrotliBytes  int    `json:"brotli_bytes,omitempty"`
	DeltaBytes   int    `json:"delta_bytes"`
}

// AssetDeltaManifest lists all active precomputed RFC 9842 dcz deltas in static/assets/deltas.json.
type AssetDeltaManifest struct {
	Encoding string            `json:"encoding"`
	Deltas   []AssetDeltaEntry `json:"deltas"`
}

// encodeDCZ compresses targetBytes using dictBytes as a raw external Zstandard dictionary
// and prepends the RFC 9842 40-byte skippable frame header (8-byte magic + 32-byte dict SHA-256).
func encodeDCZ(targetBytes, dictBytes []byte) ([]byte, error) {
	dictHash := sha256.Sum256(dictBytes)
	enc, err := zstd.NewWriter(nil,
		zstd.WithEncoderLevel(zstd.SpeedBestCompression),
		zstd.WithEncoderDictRaw(0, dictBytes),
	)
	if err != nil {
		return nil, fmt.Errorf("init zstd raw-dict encoder: %w", err)
	}
	defer enc.Close()

	out := make([]byte, 0, len(dczSkippableMagic)+sha256.Size+len(targetBytes)/2)
	out = append(out, dczSkippableMagic...)
	out = append(out, dictHash[:]...)
	out = enc.EncodeAll(targetBytes, out)
	return out, nil
}

// decodeDCZ validates the RFC 9842 40-byte header against dictBytes and decompresses the Zstd stream.
func decodeDCZ(dczBytes, dictBytes []byte) ([]byte, error) {
	headerLen := len(dczSkippableMagic) + sha256.Size
	if len(dczBytes) < headerLen {
		return nil, fmt.Errorf("dcz payload too short (%d bytes)", len(dczBytes))
	}
	if !bytes.Equal(dczBytes[:len(dczSkippableMagic)], dczSkippableMagic) {
		return nil, fmt.Errorf("invalid dcz skippable frame magic")
	}
	expectedHash := sha256.Sum256(dictBytes)
	if !bytes.Equal(dczBytes[len(dczSkippableMagic):headerLen], expectedHash[:]) {
		return nil, fmt.Errorf("dcz dictionary sha256 mismatch")
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderDictRaw(0, dictBytes))
	if err != nil {
		return nil, fmt.Errorf("init zstd raw-dict decoder: %w", err)
	}
	defer dec.Close()
	return dec.DecodeAll(dczBytes[headerLen:], nil)
}

func collectActiveBaseAssets(frontendDir, activeCustomCSSURL string, extraActiveURLs ...string) (map[string]bool, error) {
	active := make(map[string]bool)
	if frontendDir != "" {
		names, err := collectActiveAssetNames(frontendDir)
		if err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("read vite manifest for deltas: %w", err)
		}
		for name := range names {
			if hashedAssetRe.MatchString(name) {
				active[name] = true
			}
		}
	}
	addURL := func(u string) {
		if u == "" {
			return
		}
		b := path.Base(u)
		if hashedAssetRe.MatchString(b) {
			active[b] = true
		}
	}
	addURL(activeCustomCSSURL)
	for _, u := range extraActiveURLs {
		addURL(u)
	}
	return active, nil
}

type assetCandidate struct {
	name    string
	hash    string
	modTime time.Time
}

// generateAssetDeltas builds RFC 9842 .dcz.<dictHash8> delta sidecars in staticOut/assets/
// for every active hashed JS/CSS file against retained prior versions of the same asset family
// (capped at maxDeltasPerAsset most recent versions, and skipped if not smaller than Brotli/raw).
func generateAssetDeltas(frontendDir, staticOut, activeCustomCSSURL string, extraActiveURLs ...string) (AssetDeltaManifest, int, error) {
	manifest := AssetDeltaManifest{
		Encoding: "dcz",
		Deltas:   []AssetDeltaEntry{},
	}
	assetsDir := filepath.Join(staticOut, "assets")
	entries, err := os.ReadDir(assetsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return manifest, 0, nil
		}
		return manifest, 0, fmt.Errorf("read assets dir for deltas: %w", err)
	}

	activeBase, err := collectActiveBaseAssets(frontendDir, activeCustomCSSURL, extraActiveURLs...)
	if err != nil {
		return manifest, 0, err
	}

	byFamily := make(map[string][]assetCandidate)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		m := hashedAssetRe.FindStringSubmatch(name)
		if len(m) != 4 {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		familyKey := m[1] + "." + m[3]
		byFamily[familyKey] = append(byFamily[familyKey], assetCandidate{
			name:    name,
			hash:    m[2],
			modTime: info.ModTime(),
		})
	}

	activeTargets := make([]string, 0, len(activeBase))
	for name := range activeBase {
		activeTargets = append(activeTargets, name)
	}
	sort.Strings(activeTargets)

	generated := 0
	for _, targetName := range activeTargets {
		m := hashedAssetRe.FindStringSubmatch(targetName)
		if len(m) != 4 {
			continue
		}
		targetPath := filepath.Join(assetsDir, targetName)
		targetInfo, statErr := os.Stat(targetPath)
		if statErr != nil || targetInfo.IsDir() {
			continue
		}

		familyKey := m[1] + "." + m[3]
		candidates := byFamily[familyKey]
		var priors []assetCandidate
		for _, c := range candidates {
			if c.name != targetName {
				priors = append(priors, c)
			}
		}
		if len(priors) == 0 {
			continue
		}
		sort.Slice(priors, func(i, j int) bool {
			if !priors[i].modTime.Equal(priors[j].modTime) {
				return priors[i].modTime.After(priors[j].modTime)
			}
			return priors[i].name < priors[j].name
		})
		if len(priors) > maxDeltasPerAsset {
			priors = priors[:maxDeltasPerAsset]
		}

		brLen := 0
		if brInfo, brErr := os.Stat(targetPath + ".br"); brErr == nil {
			brLen = int(brInfo.Size())
		}
		targetLen := int(targetInfo.Size())
		baselineLen := targetLen
		if brLen > 0 && brLen < baselineLen {
			baselineLen = brLen
		}

		var targetBytes []byte
		for _, dict := range priors {
			deltaName := targetName + ".dcz." + dict.hash
			deltaPath := filepath.Join(assetsDir, deltaName)

			if existing, readErr := os.ReadFile(deltaPath); readErr == nil &&
				len(existing) >= len(dczSkippableMagic)+sha256.Size &&
				bytes.Equal(existing[:len(dczSkippableMagic)], dczSkippableMagic) {
				sf := ":" + base64.StdEncoding.EncodeToString(existing[len(dczSkippableMagic):len(dczSkippableMagic)+sha256.Size]) + ":"
				manifest.Deltas = append(manifest.Deltas, AssetDeltaEntry{
					Target:       targetName,
					DictFile:     dict.name,
					DictID:       dict.hash,
					DictSHA256SF: sf,
					DeltaFile:    deltaName,
					TargetBytes:  targetLen,
					BrotliBytes:  brLen,
					DeltaBytes:   len(existing),
				})
				continue
			}

			if targetBytes == nil {
				var err error
				targetBytes, err = os.ReadFile(targetPath)
				if err != nil {
					break
				}
			}
			dictBytes, err := os.ReadFile(filepath.Join(assetsDir, dict.name))
			if err != nil {
				continue
			}
			dczBytes, err := encodeDCZ(targetBytes, dictBytes)
			if err != nil {
				return manifest, generated, err
			}
			if len(dczBytes) >= baselineLen {
				continue
			}
			if err := os.WriteFile(deltaPath, dczBytes, 0o644); err != nil {
				return manifest, generated, err
			}
			generated++
			sf := ":" + base64.StdEncoding.EncodeToString(dczBytes[len(dczSkippableMagic):len(dczSkippableMagic)+sha256.Size]) + ":"
			manifest.Deltas = append(manifest.Deltas, AssetDeltaEntry{
				Target:       targetName,
				DictFile:     dict.name,
				DictID:       dict.hash,
				DictSHA256SF: sf,
				DeltaFile:    deltaName,
				TargetBytes:  targetLen,
				BrotliBytes:  brLen,
				DeltaBytes:   len(dczBytes),
			})
		}
	}

	sort.Slice(manifest.Deltas, func(i, j int) bool {
		if manifest.Deltas[i].Target != manifest.Deltas[j].Target {
			return manifest.Deltas[i].Target < manifest.Deltas[j].Target
		}
		return manifest.Deltas[i].DeltaFile < manifest.Deltas[j].DeltaFile
	})

	rawManifest, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return manifest, generated, err
	}
	rawManifest = append(rawManifest, '\n')
	if _, err := writeFileIfChanged(filepath.Join(assetsDir, "deltas.json"), rawManifest); err != nil {
		return manifest, generated, fmt.Errorf("write deltas.json: %w", err)
	}
	return manifest, generated, nil
}
