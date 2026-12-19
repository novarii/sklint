//go:build !unix

package main

// openNonBlock: no such flag here; the Stat before opening is the check.
const openNonBlock = 0
