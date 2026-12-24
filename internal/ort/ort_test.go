package ort

import "testing"

func TestValidateFloat32Input(t *testing.T) {
	if err := validateFloat32Input([]float32{1, 2, 3, 4, 5, 6}, []int64{1, 3, 2}); err != nil {
		t.Fatalf("valid input rejected: %v", err)
	}
	if err := validateFloat32Input([]float32{1, 2, 3}, []int64{1, 3, 2}); err == nil {
		t.Fatal("length mismatch must be rejected")
	}
	if err := validateFloat32Input(nil, []int64{1}); err == nil {
		t.Fatal("empty data must be rejected")
	}
	if err := validateFloat32Input([]float32{1}, []int64{1, -1}); err == nil {
		t.Fatal("negative dimension must be rejected")
	}
	if err := validateFloat32Input([]float32{1}, []int64{}); err == nil {
		t.Fatal("empty shape must be rejected")
	}
	if err := validateFloat32Input([]float32{1}, []int64{1, 1, 1, 1, 1, 1, 1, 1, 1}); err == nil {
		t.Fatal("rank > 8 must be rejected")
	}
}
