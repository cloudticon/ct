package cache

// SetCloneFunc swaps the git clone used by Resolve and returns a restore func.
func SetCloneFunc(fn func(ref *PackageRef, dir string) error) func() {
	old := cloneFn
	cloneFn = fn
	return func() { cloneFn = old }
}

// CloneFailureReason exposes the git output classifier to tests.
func CloneFailureReason(ref *PackageRef, dir, out string, err error) string {
	return cloneFailureReason(ref, dir, out, err)
}

// SetGitCommand swaps the git binary used by the real clone and returns a
// restore func.
func SetGitCommand(path string) func() {
	old := gitCommand
	gitCommand = path
	return func() { gitCommand = old }
}

// RealClone is the production clone function, for tests that fake git
// itself.
var RealClone = func(ref *PackageRef, dir string) error { return cloneFn(ref, dir) }
