package packages

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"github.com/cloudticon/ct/pkg/cache"
)

type GitClient interface {
	Clone(url, ref, destDir string) (sha string, err error)
	FetchSHA(url, ref string) (sha string, err error)
}

type gitCLI struct{}

func NewGitClient() GitClient {
	return gitCLI{}
}

func (gitCLI) Clone(url, ref, destDir string) (string, error) {
	args := []string{"clone", "--depth", "1"}
	if ref != "" {
		args = append(args, "--branch", ref)
	}
	args = append(args, url, destDir)

	if out, err := gitCommand(args...).CombinedOutput(); err != nil {
		return "", fmt.Errorf("git clone %s: %s", redactURLs(url), failureReason(url, ref, destDir, string(out), err))
	}

	sha, err := revParseHEAD(destDir)
	if err != nil {
		return "", fmt.Errorf("git clone %s: cannot read the commit of HEAD (is the repository empty?): %w", redactURLs(url), err)
	}
	return sha, nil
}

func (gitCLI) FetchSHA(url, ref string) (string, error) {
	lsRef := ref
	if lsRef == "" {
		lsRef = "HEAD"
	}

	fail := func(reason string) error {
		return fmt.Errorf("git ls-remote %s %s: %s", redactURLs(url), lsRef, reason)
	}

	out, err := gitCommand("ls-remote", url, lsRef).CombinedOutput()
	if err != nil {
		return "", fail(failureReason(url, ref, "", string(out), err))
	}

	lines := strings.TrimSpace(string(out))
	if lines == "" {
		return "", fail(cache.VersionNotFoundReason(ref))
	}
	fields := strings.Fields(strings.SplitN(lines, "\n", 2)[0])
	if len(fields) == 0 {
		return "", fail("unexpected ls-remote output")
	}
	return fields[0], nil
}

func revParseHEAD(repoDir string) (string, error) {
	out, err := gitCommand("-C", repoDir, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func gitCommand(args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	// Fail instead of waiting for a credential prompt, as pkg/cache does.
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	return cmd
}

// failureReason is the one-line cause of a failed git run against url. dir is
// the destination of a clone, "" when git wrote to none.
func failureReason(url, ref, dir, out string, err error) string {
	// Named here: the classifier would call the directory "the cache".
	if dir != "" {
		out = strings.ReplaceAll(out, dir, "the destination directory")
	}
	return cache.GitFailureReason(urlHost(redactURLs(url)), ref, "", redactURLs(out), err)
}

// userinfoRe matches everything up to the last @ before the first slash: a
// password may hold quotes or @, and an @ in the path is not userinfo.
var userinfoRe = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*)://([^\s/]*)@`)

// redactURLs removes passwords and tokens from the URLs in s. An http user
// name may itself be a token, so it goes too; an ssh user name stays.
func redactURLs(s string) string {
	return userinfoRe.ReplaceAllStringFunc(s, func(match string) string {
		m := userinfoRe.FindStringSubmatch(match)
		scheme, userinfo := m[1], m[2]
		if strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https") {
			return scheme + "://"
		}
		user, _, _ := strings.Cut(userinfo, ":")
		return scheme + "://" + user + "@"
	})
}

// urlHost is the host of a git URL, scheme://[user@]host/path or
// [user@]host:path; "" for a local path.
func urlHost(url string) string {
	host := ""
	if _, rest, ok := strings.Cut(url, "://"); ok {
		host, _, _ = strings.Cut(rest, "/")
	} else if before, _, ok := strings.Cut(url, ":"); ok && !strings.Contains(before, "/") {
		host = before
	}
	return host[strings.LastIndex(host, "@")+1:]
}
