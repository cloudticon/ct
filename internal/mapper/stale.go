package mapper

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	stampPrefix = "ct-content-mapper-"
	stampSuffix = ".stamp"
)

// removeStaleStamps removes the stamps of mapper processes that no longer
// run (killed, or their editor crashed) from dir: files named
// ct-content-mapper-<pid>.stamp whose pid is not a live process. The
// current process's stamp and those of live processes stay. Where liveness
// cannot be checked (see processAlive), nothing is removed.
func removeStaleStamps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	self := os.Getpid()
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasPrefix(name, stampPrefix) || !strings.HasSuffix(name, stampSuffix) {
			continue
		}
		digits := strings.TrimSuffix(strings.TrimPrefix(name, stampPrefix), stampSuffix)
		pid, err := strconv.Atoi(digits)
		if err != nil || pid <= 0 || strconv.Itoa(pid) != digits || pid == self || processAlive(pid) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}
