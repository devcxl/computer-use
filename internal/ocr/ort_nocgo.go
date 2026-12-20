//go:build !cgo

package ocr

import "fmt"

type ortSession struct{}

const embeddedOCRSupported = false

func newORTSession(modelPath string, wantCUDA bool, intraThreads int) (*ortSession, error) {
	return nil, fmt.Errorf("embedded ONNX OCR requires a CGO-enabled build (rebuild with CGO_ENABLED=1) or use -ocr-url")
}

func (s *ortSession) UsingCUDA() bool { return false }

func (s *ortSession) RunFloat32(inData []float32, inShape []int64) ([]float32, []int64, error) {
	return nil, nil, fmt.Errorf("embedded ONNX OCR unavailable in CGO_ENABLED=0 build")
}

func (s *ortSession) Close() error { return nil }
