//go:build !race

package rbac

func isRaceDetector() bool { return false }
