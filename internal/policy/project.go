package policy

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

// DeriveProjectProfiles copies trusted templates without accepting resource
// settings from the project. Registration and approval are separate concerns.
// The identity must be the digest of a verified canonical project manifest.
func DeriveProjectProfiles(identity string, workspace, validator Profile, workspaceImage, validatorImage string) (Profile, Profile, error) {
	if !validHex(identity) || identity == strings.Repeat("0", 64) || workspace.WorkspaceTTLSeconds == 0 || validator.WorkspaceTTLSeconds != 0 || validator.FixedCommand == "" || workspace.Runtime != validator.Runtime || workspaceImage == validatorImage {
		return Profile{}, Profile{}, ErrDenied
	}
	if workspace.validate() != nil || validator.validate() != nil {
		return Profile{}, Profile{}, ErrDenied
	}
	// Hash the full manifest identity and both immutable image identities.
	// Registration must reject any collision rather than replace a profile.
	key := sha256.Sum256([]byte(identity + "\x00" + workspaceImage + "\x00" + validatorImage))
	workspace.ID = fmt.Sprintf("project-w-%x", key[:24])
	validator.ID = fmt.Sprintf("project-v-%x", key[:24])
	workspace.ImageDigest = workspaceImage
	validator.ImageDigest = validatorImage
	if workspace.validate() != nil || validator.validate() != nil || workspaceImage == "sha256:"+strings.Repeat("0", 64) || validatorImage == "sha256:"+strings.Repeat("0", 64) {
		return Profile{}, Profile{}, ErrDenied
	}
	return workspace, validator, nil
}
