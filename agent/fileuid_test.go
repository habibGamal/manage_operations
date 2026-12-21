package main

import (
	"os"
	"strconv"
	"syscall"
)

func fileGid(st os.FileInfo) string { return strconv.Itoa(int(st.Sys().(*syscall.Stat_t).Gid)) }
