//go:build unix

package main

import "syscall"

// openNonBlock opens without blocking on a FIFO or device that took a
// file's place; the caller then refuses anything but a regular file.
const openNonBlock = syscall.O_NONBLOCK
