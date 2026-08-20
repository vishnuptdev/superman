//go:build !windows && !linux && !darwin

package main

// freeRAMGB has no implementation on this OS (BSD and others). ok is always
// false - callers must report that the RAM guard could not run rather than
// silently skipping it as if 0 GB were free or, worse, as if there were no
// memory constraint at all.
func freeRAMGB() (gb float64, ok bool) {
	return 0, false
}
