//go:build !darwin || !cgo

package powersave

func headlessOnBattery() bool { return false }
