package main

import (
	"bytes"
	"computer-use/internal/ocr"
	"computer-use/internal/ort"
	"computer-use/internal/uidet"
	"computer-use/internal/x11"
	"context"
	"flag"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"time"
)

func cmdUIProbe(args []string) error {
	fs := flag.NewFlagSet("ui-probe", flag.ExitOnError)
	dir := fs.String("dir", envOr("CU_OCR_MODEL_DIR", ocr.DefaultModelDir()), "ONNX model directory")
	useCUDA := fs.Bool("cuda", true, "try CUDA GPU acceleration first")
	conf := fs.Float64("conf", 0.25, "confidence threshold [0..1]")
	outPath := fs.String("out", "", "optional path to write PNG with numbered Set-of-Mark boxes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: computer-use ui-probe [flags] <image-path>")
	}
	imgPath := fs.Arg(0)

	if !ort.Supported() {
		return fmt.Errorf("this binary was built without CGO; rebuild with CGO_ENABLED=1 to use embedded ONNX models")
	}
	if !ocr.UIDetReady(*dir) {
		return fmt.Errorf("icon_detect.onnx not found in %q; run 'computer-use ocr-init' first", *dir)
	}

	f, err := os.Open(imgPath)
	if err != nil {
		return fmt.Errorf("open image: %w", err)
	}
	defer f.Close()
	src, _, err := image.Decode(f)
	if err != nil {
		return fmt.Errorf("decode image %q: %w", imgPath, err)
	}
	rgba := imageToRGBA(src)

	tLoad := time.Now()
	cfg := uidet.DefaultConfig()
	cfg.ModelPath = filepath.Join(*dir, ocr.ModelUIDetFile)
	cfg.UseCUDA = *useCUDA
	cfg.ConfThresh = float32(*conf)
	cfg.DisableCache = true
	det, err := uidet.NewONNXDetector(cfg)
	if err != nil {
		return err
	}
	defer det.Close()
	loadMs := time.Since(tLoad).Milliseconds()

	res, err := det.Detect(context.Background(), rgba)
	if err != nil {
		return err
	}

	backend := "CPU"
	if det.UsingCUDA() {
		backend = "CUDA"
	}
	fmt.Printf("Image   : %s (%dx%d)\n", imgPath, rgba.Bounds().Dx(), rgba.Bounds().Dy())
	fmt.Printf("Backend : %s (load=%dms, infer=%dms, detections=%d)\n", backend, loadMs, res.ElapsedMs, len(res.Detections))
	marks := make([]x11.OverlayBadge, 0, len(res.Detections))
	for i, d := range res.Detections {
		fmt.Printf("[%02d] kind=%-7s score=%.3f box=(%d,%d %dx%d)\n",
			i+1, d.Kind, d.Score, d.Box.Min.X, d.Box.Min.Y, d.Box.Dx(), d.Box.Dy())
		marks = append(marks, x11.OverlayBadge{ID: i + 1, Kind: d.Kind, Box: d.Box})
	}
	if *outPath != "" {
		annotated := x11.DrawTargets(rgba, marks)
		var buf bytes.Buffer
		if err := png.Encode(&buf, annotated); err != nil {
			return fmt.Errorf("encode annotated png: %w", err)
		}
		if dir := filepath.Dir(*outPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return fmt.Errorf("create output directory: %w", err)
			}
		}
		if err := os.WriteFile(*outPath, buf.Bytes(), 0o600); err != nil {
			return fmt.Errorf("write annotated png: %w", err)
		}
		fmt.Printf("Marked  : %s\n", *outPath)
	}
	return nil
}
