package main

import (
	"os"
	"runtime"
)

// OpenRead and OpenFile open files inside a root. On 32-bit Linux, os.Root opens files without O_LARGEFILE, unlike os.Open, so anything
// over 2 GB fails with "value too large for defined data type". Every open inside the
// root goes through these two, which add the flag where it exists.
func OpenRead(r *os.Root, name string) (*os.File, error) {
	return r.OpenFile(name, os.O_RDONLY|oLargeFile, 0)
}

func OpenFile(r *os.Root, name string, flag int, perm os.FileMode) (*os.File, error) {
	return r.OpenFile(name, flag|oLargeFile, perm)
}

// oLargeFile is Linux's O_LARGEFILE on the 32-bit processors that need it (syscall only names it when built for one),
// and nothing elsewhere.
var oLargeFile = map[string]int{"linux/arm": 0x20000, "linux/386": 0x8000, "linux/mips": 0x2000, "linux/mipsle": 0x2000}[runtime.GOOS+"/"+runtime.GOARCH]
