//go:build !race

package cbo

func isRaceDetector() bool { return false }
