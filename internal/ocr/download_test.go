package ocr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDownloadFileAtomicVerifiesHash(t *testing.T) {
	content := []byte("model-bytes-for-test")
	sum := sha256.Sum256(content)
	hexSum := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(content)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dst := filepath.Join(dir, "model.onnx")
	if _, err := downloadFileAtomic(context.Background(), srv.Client(), srv.URL, dst, 4, hexSum); err != nil {
		t.Fatalf("valid download failed: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != string(content) {
		t.Fatalf("downloaded content mismatch: %q err=%v", got, err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, ".computer-use-dl-*")); len(matches) != 0 {
		t.Fatalf("temp files left behind: %v", matches)
	}

	badDst := filepath.Join(dir, "bad.onnx")
	_, err = downloadFileAtomic(context.Background(), srv.Client(), srv.URL, badDst, 4, strings.Repeat("0", 64))
	if err == nil {
		t.Fatal("expected sha256 mismatch error")
	}
	if _, statErr := os.Stat(badDst); !os.IsNotExist(statErr) {
		t.Fatalf("mismatched download must not be installed, stat err=%v", statErr)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, ".computer-use-dl-*")); len(matches) != 0 {
		t.Fatalf("temp files left behind after failure: %v", matches)
	}

	tooSmallDst := filepath.Join(dir, "small.onnx")
	if _, err := downloadFileAtomic(context.Background(), srv.Client(), srv.URL, tooSmallDst, 1000, hexSum); err == nil {
		t.Fatal("expected too-small error")
	}
}

func TestArtifactReadyChecksHash(t *testing.T) {
	content := []byte("artifact")
	sum := sha256.Sum256(content)
	a := modelArtifact{
		Name:    "x.onnx",
		MinSize: 1,
		Sources: []modelSource{{URL: "https://example.invalid/x", SHA256: hex.EncodeToString(sum[:])}},
	}
	dir := t.TempDir()
	path := filepath.Join(dir, a.Name)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if !artifactReady(a, path) {
		t.Fatal("expected artifact with matching hash to be ready")
	}
	if err := os.WriteFile(path, []byte("tampered!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if artifactReady(a, path) {
		t.Fatal("tampered artifact must not be ready")
	}
}
