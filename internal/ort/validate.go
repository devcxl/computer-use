package ort

import "fmt"

// validateFloat32Input checks that a shape and data slice agree before they are
// handed to the C bridge, which trusts the shape to compute buffer bounds.
func validateFloat32Input(inData []float32, inShape []int64) error {
	if len(inData) == 0 || len(inShape) == 0 {
		return fmt.Errorf("empty input tensor")
	}
	if len(inShape) > 8 {
		return fmt.Errorf("input tensor rank exceeds 8")
	}
	total := int64(1)
	for _, d := range inShape {
		if d <= 0 {
			return fmt.Errorf("invalid input tensor dimension %d", d)
		}
		if total > (int64(1)<<62)/d {
			return fmt.Errorf("input tensor shape overflow")
		}
		total *= d
	}
	if total != int64(len(inData)) {
		return fmt.Errorf("input tensor shape product %d does not match data length %d", total, len(inData))
	}
	return nil
}
