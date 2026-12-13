//go:build linux && (arm || 386 || mips || mipsle)

package helpers

import "syscall"

const oLargeFile = syscall.O_LARGEFILE
