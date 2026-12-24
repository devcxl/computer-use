package ocr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	ModelDetFile   = "det.onnx"
	ModelRecFile   = "rec.onnx"
	ModelDictFile  = "dict.txt"
	ModelUIDetFile = "icon_detect.onnx"
)

const maxModelBytes = 256 << 20

type modelSource struct {
	URL    string
	SHA256 string
}

type modelArtifact struct {
	Name    string
	MinSize int64
	Sources []modelSource
}

var ppocrV4Artifacts = []modelArtifact{
	{
		Name:    ModelDetFile,
		MinSize: 1_000_000, // ~4.7 MB
		Sources: []modelSource{
			{URL: "https://www.modelscope.cn/models/RapidAI/RapidOCR/resolve/v3.4.0/onnx/PP-OCRv4/det/ch_PP-OCRv4_det_infer.onnx",
				SHA256: "d2a7720d45a54257208b1e13e36a8479894cb74155a5efe29462512d42f49da9"},
			{URL: "https://huggingface.co/SWHL/RapidOCR/resolve/main/PP-OCRv4/ch_PP-OCRv4_det_infer.onnx",
				SHA256: "d2a7720d45a54257208b1e13e36a8479894cb74155a5efe29462512d42f49da9"},
		},
	},
	{
		Name:    ModelRecFile,
		MinSize: 2_000_000, // ~10.8 MB
		Sources: []modelSource{
			{URL: "https://www.modelscope.cn/models/RapidAI/RapidOCR/resolve/v3.4.0/onnx/PP-OCRv4/rec/ch_PP-OCRv4_rec_infer.onnx",
				SHA256: "48fc40f24f6d2a207a2b1091d3437eb3cc3eb6b676dc3ef9c37384005483683b"},
			{URL: "https://huggingface.co/SWHL/RapidOCR/resolve/main/PP-OCRv4/ch_PP-OCRv4_rec_infer.onnx",
				SHA256: "48fc40f24f6d2a207a2b1091d3437eb3cc3eb6b676dc3ef9c37384005483683b"},
		},
	},
	{
		Name:    ModelDictFile,
		MinSize: 10_000, // ~25 KB (6623 chars)
		Sources: []modelSource{
			{URL: "https://www.modelscope.cn/models/RapidAI/RapidOCR/resolve/v3.4.0/paddle/PP-OCRv4/rec/ch_PP-OCRv4_rec_infer/ppocr_keys_v1.txt",
				SHA256: "28b2362ad4ab2dc38769aa72feb535e3a9ddb3fd2a7585a05920e6393b1dc7f7"},
			{URL: "https://www.modelscope.cn/models/RapidAI/RapidOCR/resolve/v2.0.7/paddle/PP-OCRv4/rec/ch_PP-OCRv4_rec_infer/ppocr_keys_v1.txt",
				SHA256: "28b2362ad4ab2dc38769aa72feb535e3a9ddb3fd2a7585a05920e6393b1dc7f7"},
		},
	},
}

var uiDetArtifact = modelArtifact{
	Name:    ModelUIDetFile,
	MinSize: 2_000_000, // OmniParser icon_detect YOLOv8 ONNX (~25-40 MB)
	Sources: []modelSource{
		{URL: "https://hf-mirror.com/onnx-community/OmniParser-icon_detect/resolve/main/onnx/model.onnx",
			SHA256: "199626646b896fc40be49f30185f8c03a7ad066c24cb9ab73c17d0c6f3521f2c"},
		{URL: "https://huggingface.co/onnx-community/OmniParser-icon_detect/resolve/main/onnx/model.onnx",
			SHA256: "199626646b896fc40be49f30185f8c03a7ad066c24cb9ab73c17d0c6f3521f2c"},
		{URL: "https://hf-mirror.com/onnx-community/OmniParser-v2.0_icon_detect/resolve/main/onnx/model.onnx",
			SHA256: "c0d3d261e3368a5e51fe0d632c5d62e4bd4da489ac4b95fbbee450eb640e36fe"},
		{URL: "https://huggingface.co/onnx-community/OmniParser-v2.0_icon_detect/resolve/main/onnx/model.onnx",
			SHA256: "c0d3d261e3368a5e51fe0d632c5d62e4bd4da489ac4b95fbbee450eb640e36fe"},
	},
}

type artifactCheckKey struct {
	path string
	size int64
	mod  int64
}

var artifactCheckCache sync.Map

func (a modelArtifact) matchesHash(sum string) bool {
	for _, src := range a.Sources {
		if src.SHA256 != "" && strings.EqualFold(src.SHA256, sum) {
			return true
		}
	}
	return false
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// artifactReady verifies size and SHA-256 of an existing model file, caching the
// result per (path, size, mtime) so repeated startup checks stay cheap.
func artifactReady(a modelArtifact, path string) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() || st.Size() < a.MinSize || st.Size() > maxModelBytes {
		return false
	}
	key := artifactCheckKey{path: path, size: st.Size(), mod: st.ModTime().UnixNano()}
	if v, ok := artifactCheckCache.Load(key); ok {
		return v.(bool)
	}
	sum, err := fileSHA256(path)
	ok := err == nil && a.matchesHash(sum)
	artifactCheckCache.Store(key, ok)
	return ok
}

// DefaultModelDir returns ~/.cache/computer-use/ocr (respecting XDG_CACHE_HOME).
func DefaultModelDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		return filepath.Join(xdg, "computer-use", "ocr")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cache", "computer-use", "ocr")
	}
	return filepath.Join(".", ".cache", "computer-use", "ocr")
}

// ModelsReady reports whether det.onnx, rec.onnx, and dict.txt exist and are non-empty in dir.
func ModelsReady(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	for _, a := range ppocrV4Artifacts {
		if !artifactReady(a, filepath.Join(dir, a.Name)) {
			return false
		}
	}
	return true
}

// UIDetReady reports whether icon_detect.onnx exists and is valid in dir.
func UIDetReady(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	return artifactReady(uiDetArtifact, filepath.Join(dir, uiDetArtifact.Name))
}

// DownloadModels downloads PP-OCRv4 models and (by default) OmniParser icon_detect.onnx into dir.
func DownloadModels(ctx context.Context, dir string, force bool, progress io.Writer) error {
	return DownloadModelsWithOptions(ctx, dir, force, true, progress)
}

// DownloadModelsWithOptions downloads PP-OCRv4 models and optionally OmniParser icon_detect.onnx into dir.
func DownloadModelsWithOptions(ctx context.Context, dir string, force bool, includeUI bool, progress io.Writer) error {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultModelDir()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create model dir %q: %w", dir, err)
	}

	artifacts := make([]modelArtifact, 0, len(ppocrV4Artifacts)+1)
	artifacts = append(artifacts, ppocrV4Artifacts...)
	if includeUI {
		artifacts = append(artifacts, uiDetArtifact)
	}

	client := &http.Client{
		Timeout: 8 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			if req.URL.Scheme != "https" {
				return fmt.Errorf("refusing non-https redirect to %s", req.URL.Host)
			}
			return nil
		},
	}

	for _, a := range artifacts {
		dst := filepath.Join(dir, a.Name)
		if !force {
			if artifactReady(a, dst) {
				st, _ := os.Stat(dst)
				size := int64(0)
				if st != nil {
					size = st.Size()
				}
				if progress != nil {
					fmt.Fprintf(progress, "[skip] %s already exists (%s)\n", a.Name, formatBytes(size))
				}
				continue
			}
		}

		var lastErr error
		downloaded := false
		for _, src := range a.Sources {
			if progress != nil {
				fmt.Fprintf(progress, "[download] %s <- %s\n", a.Name, src.URL)
			}
			n, err := downloadFileAtomic(ctx, client, src.URL, dst, a.MinSize, src.SHA256)
			if err == nil {
				if progress != nil {
					fmt.Fprintf(progress, "[ok] %s (%s)\n", a.Name, formatBytes(n))
				}
				downloaded = true
				break
			}
			lastErr = err
			if progress != nil {
				fmt.Fprintf(progress, "[retry] %s failed: %v\n", a.Name, err)
			}
		}
		if !downloaded {
			return fmt.Errorf("failed to download %s from all mirrors: %w", a.Name, lastErr)
		}
	}
	return nil
}

func downloadFileAtomic(ctx context.Context, client *http.Client, url, dst string, minSize int64, wantSHA string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "computer-use/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	tmpFile, err := os.CreateTemp(filepath.Dir(dst), ".computer-use-dl-*")
	if err != nil {
		return 0, err
	}
	tmp := tmpFile.Name()
	defer os.Remove(tmp)

	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmpFile, h), io.LimitReader(resp.Body, maxModelBytes+1))
	if copyErr == nil && n > maxModelBytes {
		copyErr = fmt.Errorf("downloaded file exceeds maximum size (%d bytes)", maxModelBytes)
	}
	if copyErr == nil {
		copyErr = tmpFile.Sync()
	}
	closeErr := tmpFile.Close()
	if copyErr != nil {
		return 0, copyErr
	}
	if closeErr != nil {
		return 0, closeErr
	}
	if n < minSize {
		return 0, fmt.Errorf("downloaded file too small (%d bytes < %d bytes)", n, minSize)
	}
	gotSHA := hex.EncodeToString(h.Sum(nil))
	if wantSHA != "" && !strings.EqualFold(gotSHA, wantSHA) {
		return 0, fmt.Errorf("sha256 mismatch for %s: got %s, want %s", filepath.Base(dst), gotSHA, wantSHA)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return 0, err
	}
	return n, nil
}

func formatBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.2f MB", float64(n)/float64(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
