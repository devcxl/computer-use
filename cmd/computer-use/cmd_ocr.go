package main

import (
	"computer-use/internal/ocr"
	"context"
	"flag"
	"fmt"
	"image"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func cmdOCRInit(args []string) error {
	fs := flag.NewFlagSet("ocr-init", flag.ExitOnError)
	dir := fs.String("dir", envOr("CU_OCR_MODEL_DIR", ocr.DefaultModelDir()), "target directory for PP-OCRv4 and OmniParser ONNX models")
	force := fs.Bool("force", false, "re-download models even if already present")
	skipUI := fs.Bool("skip-ui", false, "skip downloading OmniParser icon_detect.onnx")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()

	fmt.Printf("Model directory: %s\n", *dir)
	if err := ocr.DownloadModelsWithOptions(ctx, *dir, *force, !*skipUI, os.Stdout); err != nil {
		return err
	}
	fmt.Println("Embedded ONNX models are ready. 'computer-use mcp' will auto-enable OCR and UI icon detection on next start.")
	return nil
}

func cmdOCRProbe(args []string) error {
	fs := flag.NewFlagSet("ocr-probe", flag.ExitOnError)
	dir := fs.String("dir", envOr("CU_OCR_MODEL_DIR", ocr.DefaultModelDir()), "PP-OCRv4 model directory")
	useCUDA := fs.Bool("cuda", true, "try CUDA GPU acceleration first")
	minScore := fs.Float64("min-score", ocr.DefaultPPOCRConfig().MinScore, "minimum OCR confidence [0..1]")
	limitSide := fs.Int("limit-side", 1280, "max side length for detection resize")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: computer-use ocr-probe [flags] <image-path>")
	}
	imgPath := fs.Arg(0)

	if !ocr.EmbeddedSupported() {
		return fmt.Errorf("this binary was built without CGO; rebuild with CGO_ENABLED=1 to use embedded OCR")
	}
	if !ocr.ModelsReady(*dir) {
		return fmt.Errorf("OCR models not found in %q; run 'computer-use ocr-init' first", *dir)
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
	cfg := ocr.DefaultPPOCRConfig()
	cfg.ModelDir = *dir
	cfg.UseCUDA = *useCUDA
	cfg.MinScore = *minScore
	// 0 means native resolution on the CLI; -1 is the internal sentinel that
	// disables both the max-side cap and the small-image upscale.
	cfg.DetLimitSide = *limitSide
	if cfg.DetLimitSide == 0 {
		cfg.DetLimitSide = -1
	}
	cfg.DisableCache = true
	eng, err := ocr.NewPPOCREngine(cfg)
	if err != nil {
		return err
	}
	defer eng.Close()
	loadMs := time.Since(tLoad).Milliseconds()

	res, err := eng.Recognize(context.Background(), rgba)
	if err != nil {
		return err
	}

	backend := "CPU"
	if eng.UsingCUDA() {
		backend = "CUDA"
	}
	fmt.Printf("Image   : %s (%dx%d)\n", imgPath, rgba.Bounds().Dx(), rgba.Bounds().Dy())
	fmt.Printf("Backend : %s (load=%dms, infer=%dms, items=%d)\n", backend, loadMs, res.ElapsedMs, len(res.Items))
	for i, it := range res.Items {
		fmt.Printf("[%02d] score=%.3f box=(%d,%d %dx%d) text=%q\n",
			i+1, it.Score, it.Box.X, it.Box.Y, it.Box.Width, it.Box.Height, it.Text)
	}
	return nil
}
