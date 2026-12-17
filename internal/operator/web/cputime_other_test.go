//go:build !unix

package web

import "time"

var processStart = time.Now()

// cpuTime falls back to wall-clock time where there is no getrusage.
func cpuTime() time.Duration { return time.Since(processStart) }
