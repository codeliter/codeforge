//go:build !darwin

package src

import (
	"os"
	"syscall"
	"time"
)

// changeTime is when a file was last written, renamed or given another time: unlike its modification time, a command
// cannot set it back.
func changeTime(info os.FileInfo) time.Time {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Ctim.Sec, st.Ctim.Nsec)
	}
	return info.ModTime()
}
