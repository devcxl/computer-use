package main

import (
	"computer-use/internal/safety"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"os"
	"strings"

	"computer-use/internal/agent"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
	case "probe":
		err = cmdProbe(os.Args[2:])
	case "smoke":
		err = cmdSmoke(os.Args[2:])
	case "run":
		err = cmdRun(os.Args[2:])
	case "mcp":
		err = cmdMCP(os.Args[2:])
	case "ocr-init":
		err = cmdOCRInit(os.Args[2:])
	case "ocr-probe":
		err = cmdOCRProbe(os.Args[2:])
	case "ui-probe":
		err = cmdUIProbe(os.Args[2:])
	case "a11y-probe":
		err = cmdA11yProbe(os.Args[2:])
	case "-h", "--help", "help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n\n", os.Args[1])
		printUsage()
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, `computer-use - Lightweight X11 GUI automation runner (Go)

Usage:
  computer-use probe [flags]         M0 environment probe (monitor, window, cursor, screenshot, xsel)
  computer-use smoke [flags]         M1 end-to-end smoke test (terminal + ASCII/Chinese + verify + logs)
  computer-use run [flags] <task>    Run cloud VLM desktop automation loop
  computer-use mcp [flags]           Run stdio MCP server for external agents (auto-loads embedded OCR if initialized)
  computer-use ocr-init [flags]      Download embedded PP-OCRv4 + OmniParser icon_detect ONNX models
  computer-use ocr-probe [flags] <img> Test embedded OCR on an image file (CUDA/CPU mode, latency, text)
  computer-use ui-probe [flags] <img>  Test embedded OmniParser icon/control ONNX detector on an image
  computer-use a11y-probe [flags]    Inspect AT-SPI2 accessibility status and active window UI controls

Environment variables (for run):
  CU_BASE_URL       OpenAI-compatible API base URL (e.g. https://.../v1)
  CU_API_KEY        API key (never logged or saved)
  CU_MODEL          Model name (e.g. qwen-vl-max, gemini-2.5-pro)
  CU_COORD_SCALE    normalized_1 | grid_1000 | pixel (default: normalized_1)
  CU_IMAGE_FORMAT   jpeg | png (default: jpeg)
  CU_HOTKEY         Emergency stop hotkey (default: super+f12)`)
}

func imageToRGBA(src image.Image) *image.RGBA {
	if rgba, ok := src.(*image.RGBA); ok && rgba.Bounds().Min.X == 0 && rgba.Bounds().Min.Y == 0 {
		return rgba
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}

func buildSafetyConfig(hotkey string, autoDenyHigh bool) safety.SafetyConfig {
	cfg := safety.DefaultSafetyConfig()
	cfg.AutoDenyHigh = autoDenyHigh
	if strings.TrimSpace(hotkey) != "" {
		// Prevent the agent from self-triggering the emergency stop hotkey.
		cfg.BlockedCombos = append(cfg.BlockedCombos, hotkey)
	}
	return cfg
}

func withDisplayEnv(env []string, display string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "DISPLAY=") {
			out = append(out, kv)
		}
	}
	return append(out, "DISPLAY="+display)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// envHotkey returns CU_HOTKEY when the variable is set, even if it is empty
// (which disables the hotkey); otherwise it returns fallback.
func envHotkey(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(v)
	}
	return fallback
}

func printReport(r agent.RunReport) {
	b, _ := json.MarshalIndent(r, "", "  ")
	fmt.Println(string(b))
}
