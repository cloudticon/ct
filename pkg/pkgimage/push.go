package pkgimage

import (
	"fmt"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

// Push uploads img to repo under every tag, with the credentials of the
// default keychain (docker config), and returns the image digest.
func Push(img v1.Image, repo string, tags []string) (string, error) {
	if len(tags) == 0 {
		return "", fmt.Errorf("at least one tag is required")
	}
	for _, tag := range tags {
		ref, err := name.NewTag(repo + ":" + tag)
		if err != nil {
			return "", fmt.Errorf("invalid image reference %s:%s: %w", repo, tag, err)
		}
		if err := remote.Write(ref, img, remote.WithAuthFromKeychain(authn.DefaultKeychain)); err != nil {
			return "", fmt.Errorf("pushing %s: %w", ref, err)
		}
	}
	d, err := img.Digest()
	if err != nil {
		return "", err
	}
	return d.String(), nil
}

// WriteTarball saves img as a docker-loadable tarball tagged ref.
func WriteTarball(img v1.Image, ref string, path string) error {
	tag, err := name.NewTag(ref)
	if err != nil {
		return fmt.Errorf("invalid image reference %s: %w", ref, err)
	}
	return tarball.WriteToFile(path, tag, img)
}
