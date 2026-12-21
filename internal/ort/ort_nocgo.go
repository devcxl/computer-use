//go:build !cgo

package ort

import "fmt"

// Session is a compile-safe stub when built with CGO_ENABLED=0.
type Session struct{}

// Supported reports whether this binary was built with CGo ONNX Runtime support.
func Supported() bool {
	return false
}

// NewSession returns an explanatory error in CGO_ENABLED=0 builds.
func NewSession(modelPath string, wantCUDA bool, intraThreads int) (*Session, error) {
	return nil, fmt.Errorf("embedded ONNX Runtime requires a CGO-enabled build (rebuild with CGO_ENABLED=1)")
}

// UsingCUDA always returns false without CGo.
func (s *Session) UsingCUDA() bool { return false }

// RunFloat32 returns an error in CGO_ENABLED=0 builds.
func (s *Session) RunFloat32(inData []float32, inShape []int64) ([]float32, []int64, error) {
	return nil, nil, fmt.Errorf("embedded ONNX Runtime unavailable in CGO_ENABLED=0 build")
}

// Close is a no-op stub.
func (s *Session) Close() error { return nil }
