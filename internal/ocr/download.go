package ocr

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	ModelDetFile   = "det.onnx"
	ModelRecFile   = "rec.onnx"
	ModelDictFile  = "dict.txt"
	ModelUIDetFile = "icon_detect.onnx"
)

type modelArtifact struct {
	Name    string
	MinSize int64
	URLs    []string
}

var ppocrV4Artifacts = []modelArtifact{
	{
		Name:    ModelDetFile,
		MinSize: 1_000_000, // ~4.7 MB
		URLs: []string{
			"https://www.modelscope.cn/models/RapidAI/RapidOCR/resolve/v3.4.0/onnx/PP-OCRv4/det/ch_PP-OCRv4_det_infer.onnx",
			"https://huggingface.co/SWHL/RapidOCR/resolve/main/PP-OCRv4/ch_PP-OCRv4_det_infer.onnx",
		},
	},
	{
		Name:    ModelRecFile,
		MinSize: 2_000_000, // ~10.8 MB
		URLs: []string{
			"https://www.modelscope.cn/models/RapidAI/RapidOCR/resolve/v3.4.0/onnx/PP-OCRv4/rec/ch_PP-OCRv4_rec_infer.onnx",
			"https://huggingface.co/SWHL/RapidOCR/resolve/main/PP-OCRv4/ch_PP-OCRv4_rec_infer.onnx",
		},
	},
	{
		Name:    ModelDictFile,
		MinSize: 10_000, // ~25 KB (6623 chars)
		URLs: []string{
			"https://www.modelscope.cn/models/RapidAI/RapidOCR/resolve/v3.4.0/paddle/PP-OCRv4/rec/ch_PP-OCRv4_rec_infer/ppocr_keys_v1.txt",
			"https://www.modelscope.cn/models/RapidAI/RapidOCR/resolve/v2.0.7/paddle/PP-OCRv4/rec/ch_PP-OCRv4_rec_infer/ppocr_keys_v1.txt",
			"https://raw.githubusercontent.com/PaddlePaddle/PaddleOCR/main/ppocr/utils/ppocr_keys_v1.txt",
		},
	},
}

var uiDetArtifact = modelArtifact{
	Name:    ModelUIDetFile,
	MinSize: 2_000_000, // OmniParser icon_detect YOLOv8 ONNX (~25-40 MB)
	URLs: []string{
		"https://hf-mirror.com/onnx-community/OmniParser-icon_detect/resolve/main/onnx/model.onnx",
		"https://huggingface.co/onnx-community/OmniParser-icon_detect/resolve/main/onnx/model.onnx",
		"https://hf-mirror.com/onnx-community/OmniParser-v2.0_icon_detect/resolve/main/onnx/model.onnx",
		"https://huggingface.co/onnx-community/OmniParser-v2.0_icon_detect/resolve/main/onnx/model.onnx",
	},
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
		st, err := os.Stat(filepath.Join(dir, a.Name))
		if err != nil || st.IsDir() || st.Size() < a.MinSize {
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
	st, err := os.Stat(filepath.Join(dir, uiDetArtifact.Name))
	return err == nil && !st.IsDir() && st.Size() >= uiDetArtifact.MinSize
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

	client := &http.Client{Timeout: 8 * time.Minute}

	for _, a := range artifacts {
		dst := filepath.Join(dir, a.Name)
		if !force {
			if st, err := os.Stat(dst); err == nil && !st.IsDir() && st.Size() >= a.MinSize {
				if progress != nil {
					fmt.Fprintf(progress, "[skip] %s already exists (%s)\n", a.Name, formatBytes(st.Size()))
				}
				continue
			}
		}

		var lastErr error
		downloaded := false
		for _, url := range a.URLs {
			if progress != nil {
				fmt.Fprintf(progress, "[download] %s <- %s\n", a.Name, url)
			}
			n, err := downloadFileAtomic(ctx, client, url, dst, a.MinSize)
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

func downloadFileAtomic(ctx context.Context, client *http.Client, url, dst string, minSize int64) (int64, error) {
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

	tmp := dst + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}

	n, copyErr := io.Copy(f, resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return 0, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return 0, closeErr
	}
	if n < minSize {
		_ = os.Remove(tmp)
		return 0, fmt.Errorf("downloaded file too small (%d bytes < %d bytes)", n, minSize)
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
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
