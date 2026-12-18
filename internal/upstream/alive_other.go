//go:build !unix

package upstream

// processAlive can't be checked here: assume the owner is alive.
func processAlive(pid int) bool { return true }
