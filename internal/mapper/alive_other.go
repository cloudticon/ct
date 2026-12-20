//go:build !unix

package mapper

// processAlive cannot check other processes here, so it reports every
// process alive and no stamp is removed.
func processAlive(int) bool { return true }
